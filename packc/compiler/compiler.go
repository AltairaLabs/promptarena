// Package compiler provides a reusable compilation pipeline for PromptKit packs.
// It extracts the core compilation logic from the packc CLI so it can be used
// programmatically by other tools and libraries.
package compiler

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"

	"github.com/AltairaLabs/PromptKit/runtime/v2/prompt"
)

// CompileResult contains the output of a successful compilation.
type CompileResult struct {
	// Pack is the compiled prompt pack.
	Pack *prompt.Pack
	// JSON is the pack serialized as indented JSON.
	JSON []byte
	// Warnings contains non-fatal warnings from the compilation process.
	Warnings []string
}

// Option configures the compilation behavior.
type Option func(*compileOptions)

type compileOptions struct {
	packID               string
	packVersion          string
	compilerVersion      string
	skipSchemaValidation bool
}

// WithPackID sets the pack identifier. If not provided, a default is derived
// from the config file's parent directory name.
func WithPackID(id string) Option {
	return func(o *compileOptions) {
		o.packID = id
	}
}

// WithPackVersion sets the compiled pack's version, the PromptPack field that
// tracks the pack as a whole. It must be a semantic version (an optional "v"
// prefix is allowed). If not provided, the pack keeps PromptKit's default,
// v1.0.0, for an arena config, or the prompt's spec.version for a single prompt.
func WithPackVersion(v string) Option {
	return func(o *compileOptions) {
		o.packVersion = v
	}
}

// WithCompilerVersion sets the compiler version string embedded in the pack.
// If not provided, defaults to "compiler-dev".
func WithCompilerVersion(v string) Option {
	return func(o *compileOptions) {
		o.compilerVersion = v
	}
}

// WithSkipSchemaValidation disables JSON schema validation of the compiled pack.
func WithSkipSchemaValidation() Option {
	return func(o *compileOptions) {
		o.skipSchemaValidation = true
	}
}

// Compile loads an arena config file and compiles all prompts into a single pack.
// It is Check plus the compiled output: the same media, skill, workflow,
// composition, agent, pack-structure and schema validation (schema unless
// skipped), failing on any error Check reports. Errors are returned rather than
// printed or causing os.Exit.
func Compile(configFile string, opts ...Option) (*CompileResult, error) {
	r := Check(configFile, opts...)
	if err := r.Err(); err != nil {
		return nil, err
	}
	return &CompileResult{
		Pack:     r.Pack,
		JSON:     r.JSON,
		Warnings: r.WarningMessages(),
	}, nil
}

// applyOptions applies functional options and returns the resolved configuration.
func applyOptions(opts []Option) compileOptions {
	options := compileOptions{
		compilerVersion: "compiler-dev",
	}
	for _, opt := range opts {
		opt(&options)
	}
	return options
}

// resolvePackID derives the pack ID from the config file path if not explicitly
// set, and validates an explicit one.
func resolvePackID(options *compileOptions, configFile string) error {
	if options.packID != "" {
		return validatePackID(options.packID)
	}
	absPath, err := filepath.Abs(configFile)
	if err != nil {
		return fmt.Errorf("resolving config path: %w", err)
	}
	options.packID = SanitizePackID(filepath.Base(filepath.Dir(absPath)))
	return nil
}

// compilePack performs the core compilation: builds registry, parses config sections,
// and runs the pack compiler.
func compilePack(cfg *arenaconfig.Config, configFile string, options compileOptions) (*prompt.Pack, []string, error) {
	memRepo, err := buildMemoryRepo(cfg)
	if err != nil {
		return nil, nil, err
	}

	registry := prompt.NewRegistryWithRepository(memRepo)
	if registry == nil {
		return nil, nil, fmt.Errorf("no prompt configs found in arena config")
	}

	configDir := filepath.Dir(configFile)
	warnings := collectMediaWarnings(cfg, configDir)

	fragmentWarnings, err := memRepo.LoadFragments(registry)
	if err != nil {
		return nil, nil, fmt.Errorf("compilation failed: %w", err)
	}
	warnings = append(warnings, prefixed("fragments", fragmentWarnings)...)

	compileOpts, err := buildCompileOptions(cfg, configDir)
	if err != nil {
		return nil, nil, err
	}

	parsedTools, err := parseToolsFromConfig(cfg)
	if err != nil {
		return nil, nil, err
	}

	compiler := prompt.NewPackCompiler(registry)
	pack, err := compiler.CompileFromRegistryWithOptions(
		options.packID, options.compilerVersion,
		parsedTools, parsePackEvalsFromConfig(cfg),
		compileOpts...,
	)
	if err != nil {
		return nil, nil, fmt.Errorf("compilation failed: %w", err)
	}

	if options.packVersion != "" {
		pack.Version = options.packVersion
	}

	// CompileFromRegistryWithOptions leaves pack.Metadata unset — it has no
	// CompileOption for it — so the block has to be settled here.
	warnings = append(warnings, resolvePackMetadata(cfg, pack)...)

	// Nor does it set requires: the slots come from the kit's provider wiring.
	if err := resolvePackRequires(cfg, pack); err != nil {
		return nil, nil, err
	}

	return pack, warnings, nil
}

// prefixed returns each message as "label: message".
func prefixed(label string, msgs []string) []string {
	out := make([]string, 0, len(msgs))
	for _, m := range msgs {
		out = append(out, label+": "+m)
	}
	return out
}

// specMetadata is one prompt config's spec.metadata, kept with the name it was
// declared under so the choice between several can be reported.
type specMetadata struct {
	prompt string
	meta   *prompt.Metadata
}

// resolvePackMetadata settles the compiled pack's metadata block, returning
// warnings for anything it had to choose between.
//
// The arena config's pack_metadata block is the pack-level authoring route and
// wins outright. A prompt config's own spec.metadata is prompt-level, but it is
// schema-legal and PromptKit's single-config compile path carries it, so
// dropping it here would leave the same field working through the SDK and
// vanishing through packc (#135).
//
// So it is promoted when nothing else set the block — but never silently, and
// never arbitrarily: promoting one prompt's metadata to the whole pack is a
// guess, so the compiler says which prompt it took it from and what it passed
// over.
func resolvePackMetadata(cfg *arenaconfig.Config, pack *prompt.Pack) []string {
	declared := make([]specMetadata, 0, len(cfg.LoadedPromptConfigs))
	for name, promptData := range cfg.LoadedPromptConfigs {
		promptConfig, ok := promptData.Config.(*prompt.Config)
		if !ok || promptConfig == nil || promptConfig.Spec.Metadata == nil {
			continue
		}
		declared = append(declared, specMetadata{prompt: name, meta: promptConfig.Spec.Metadata})
	}
	// LoadedPromptConfigs is a map, so without this the same config could
	// compile to a different pack on every run.
	sort.Slice(declared, func(i, j int) bool { return declared[i].prompt < declared[j].prompt })

	names := make([]string, 0, len(declared))
	for _, d := range declared {
		names = append(names, d.prompt)
	}

	if cfg.PackMetadata != nil {
		pack.Metadata = cfg.PackMetadata
		if len(declared) > 0 {
			return []string{fmt.Sprintf(
				"metadata: pack_metadata was used; spec.metadata on %s was ignored",
				strings.Join(names, ", "))}
		}
		return nil
	}

	if len(declared) == 0 {
		return nil
	}

	pack.Metadata = declared[0].meta
	warnings := []string{fmt.Sprintf(
		"metadata: no pack_metadata block, so the pack's metadata was taken from prompt %q; "+
			"author pack_metadata in the arena config to set it explicitly",
		declared[0].prompt)}
	if len(declared) > 1 {
		warnings = append(warnings, fmt.Sprintf(
			"metadata: %s each declare spec.metadata; only %q was used",
			strings.Join(names, ", "), declared[0].prompt))
	}
	return warnings
}

// buildCompileOptions parses workflow and agents from config into compile options.
func buildCompileOptions(cfg *arenaconfig.Config, configDir string) ([]prompt.CompileOption, error) {
	var opts []prompt.CompileOption

	workflowConfig, err := parseWorkflowFromConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("parsing workflow config: %w", err)
	}
	if workflowConfig != nil {
		opts = append(opts, prompt.WithWorkflow(workflowConfig))
	}

	agentsConfig, err := parseAgentsFromConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("parsing agents config: %w", err)
	}
	if agentsConfig != nil {
		opts = append(opts, prompt.WithAgents(agentsConfig))
	}

	comps, err := parseCompositionsFromConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("parsing compositions config: %w", err)
	}
	if comps != nil {
		opts = append(opts, prompt.WithCompositions(comps))
	}

	if skillsConfig := parseSkillsFromConfig(cfg, configDir); len(skillsConfig) > 0 {
		opts = append(opts, prompt.WithSkills(skillsConfig))
	}

	return opts, nil
}
