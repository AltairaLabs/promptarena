package arenaconfig

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/AltairaLabs/PromptKit/pkg/v2/config"
	"github.com/AltairaLabs/PromptKit/runtime/v2/logger"
	"github.com/AltairaLabs/PromptKit/runtime/v2/prompt"

	"github.com/AltairaLabs/promptarena/v2/arena/configschema"
	"github.com/AltairaLabs/promptarena/v2/arena/consent"
)

const (
	defaultProviderGroup = "default"
	extYAML              = ".yaml"
	extYML               = ".yml"

	errSchemaValidationFailed = "schema validation failed for %s: %w"

	// msgProviderExcludedFromMatrix is the warning headline logged when a
	// provider is loaded into a typed map but is not eligible for the
	// agent-under-test matrix (non-Predict roles).
	msgProviderExcludedFromMatrix = "Provider loaded but excluded from matrix"
)

// mergeSpecs is a generic helper that merges inline specs into a loaded resource map.
// It checks for duplicate IDs and calls setID on each spec before storing it.
// specKind and fileRefKind are used in error messages (e.g. "scenario_specs", "scenarios").
func mergeSpecs[T any](
	specs map[string]T,
	loaded map[string]T,
	setID func(T, string),
	specKind, fileRefKind string,
) error {
	for id, spec := range specs {
		if _, exists := loaded[id]; exists {
			return fmt.Errorf(
				"%s %q defined in both %s and %s file refs",
				fileRefKind, id, specKind, fileRefKind,
			)
		}
		setID(spec, id)
		loaded[id] = spec
	}
	return nil
}

// loadResources is a generic helper that loads resources from file refs.
// It resolves each ref's file path relative to configPath, calls the loader
// function, and stores the result in dest keyed by getID(resource).
func loadResources[T any](
	files []string,
	configPath string,
	loader func(string) (T, error),
	getID func(T) string,
	dest map[string]T,
	kind string,
) error {
	for _, file := range files {
		fullPath := config.ResolveFilePath(configPath, file)
		resource, err := loader(fullPath)
		if err != nil {
			return fmt.Errorf("failed to load %s %s: %w", kind, file, err)
		}
		dest[getID(resource)] = resource
	}
	return nil
}

// claimProviderID records that path declares provider id. Provider ids are one
// namespace across every provider slot, so two different files declaring the
// same id is an error: the later one used to replace the earlier silently. The
// same file listed twice (say under providers: and image_providers:) is fine.
func (c *Config) claimProviderID(id, path string) error {
	if c.providerFiles == nil {
		c.providerFiles = make(map[string]string)
	}
	if prev, ok := c.providerFiles[id]; ok && prev != path {
		return fmt.Errorf("provider id %q is declared by both %s and %s; provider ids must be unique", id, prev, path)
	}
	c.providerFiles[id] = path
	return nil
}

// mergeProviderSpecs merges inline provider specs into LoadedProviders.
func (c *Config) mergeProviderSpecs() error {
	for id, spec := range c.ProviderSpecs {
		if _, exists := c.LoadedProviders[id]; exists {
			return fmt.Errorf("provider %q defined in both provider_specs and providers file refs", id)
		}
		spec.ID = id
		c.LoadedProviders[id] = spec
		c.ProviderGroups[id] = defaultProviderGroup
		if len(spec.Capabilities) > 0 {
			c.ProviderCapabilities[id] = spec.Capabilities
		}
	}
	return nil
}

// mergeScenarioSpecs merges inline scenario specs into LoadedScenarios.
func (c *Config) mergeScenarioSpecs() error {
	return mergeSpecs(
		c.ScenarioSpecs, c.LoadedScenarios,
		func(s *Scenario, id string) { s.ID = id },
		"scenario_specs", "scenarios",
	)
}

// loadInlineScenarioData validates inline scenario specs that declare a data
// block and reads their datasets, resolved against the arena config file.
// File-referenced scenarios were loaded by LoadScenario, which skips them here.
func (c *Config) loadInlineScenarioData(configPath string) error {
	for _, scenario := range c.LoadedScenarios {
		if scenario.Data == nil || scenario.Data.Rows != nil {
			continue
		}
		if err := scenario.Validate(); err != nil {
			return err
		}
		if err := loadScenarioData(scenario, configPath); err != nil {
			return err
		}
	}
	return nil
}

// mergeEvalSpecs merges inline eval specs into LoadedEvals.
func (c *Config) mergeEvalSpecs() error {
	return mergeSpecs(
		c.EvalSpecs, c.LoadedEvals,
		func(e *Eval, id string) { e.ID = id },
		"eval_specs", "evals",
	)
}

// mergeToolSpecs merges inline tool specs into LoadedTools as marshaled YAML manifests.
//
// The manifest must be one the tool loader accepts: it requires metadata.name,
// and it picks the parser from the file extension, so the synthetic path ends
// in .yaml to match the data.
func (c *Config) mergeToolSpecs() error {
	for name, spec := range c.ToolSpecs {
		spec.Name = name
		manifest := ToolConfigSchema{
			APIVersion: "promptkit.altairalabs.ai/v1alpha1",
			Kind:       "Tool",
			Metadata:   config.ObjectMeta{Name: name},
			Spec:       *spec,
		}
		data, err := yaml.Marshal(manifest)
		if err != nil {
			return fmt.Errorf("failed to marshal inline tool spec %q: %w", name, err)
		}
		c.LoadedTools = append(c.LoadedTools, config.ToolData{
			FilePath: fmt.Sprintf("<inline:%s>.yaml", name),
			Data:     data,
		})
	}
	return nil
}

// mergeJudgeSpecs merges inline judge specs into LoadedJudges.
func (c *Config) mergeJudgeSpecs() error {
	for name, spec := range c.JudgeSpecs {
		if _, exists := c.LoadedJudges[name]; exists {
			return fmt.Errorf("judge %q defined in both judge_specs and judges refs", name)
		}
		provider, ok := c.LoadedProviders[spec.Provider]
		if !ok {
			return fmt.Errorf("judge_specs %q references unknown provider %q", name, spec.Provider)
		}
		c.LoadedJudges[name] = &JudgeTarget{
			Name:     name,
			Provider: provider,
		}
	}
	return nil
}

// mergePromptSpecs merges inline prompt specs into LoadedPromptConfigs.
func (c *Config) mergePromptSpecs(configPath string) error {
	for taskType, spec := range c.PromptSpecs {
		if _, exists := c.LoadedPromptConfigs[taskType]; exists {
			return fmt.Errorf(
				"prompt config %q defined in both prompt_specs and prompt_configs file refs",
				taskType,
			)
		}
		promptConfig := &prompt.Config{Spec: *spec}
		// The compiled pack requires a prompt name, which a file-based config
		// takes from metadata.name. An inline spec has no metadata, so its key names it.
		promptConfig.Metadata.Name = taskType
		c.LoadedPromptConfigs[taskType] = &PromptConfigData{
			FilePath: fmt.Sprintf("<inline:%s>", taskType),
			Dir:      absDir(configPath),
			Config:   promptConfig,
			TaskType: spec.TaskType,
		}
	}
	return nil
}

// LoadConfig loads and validates configuration from a YAML file in K8s-style manifest format.
// Reads all referenced resource files (scenarios, providers, tools, personas) and populates
// the Config struct, making it self-contained for programmatic use without physical files.
func LoadConfig(filename string) (*Config, error) {
	data, err := os.ReadFile(filename) //nosec G304 -- operator-provided config file path is the loader's purpose
	if err != nil {
		return nil, fmt.Errorf("failed to read config file: %w", err)
	}

	// Step 1: JSON Schema validation (structure, types, required fields, kind values)
	if err := configschema.Check(config.ConfigTypeArena, data); err != nil {
		return nil, fmt.Errorf("schema validation failed: %w", err)
	}

	// Use K8s version for unmarshaling to support full ObjectMeta
	var arenaConfigK8s ArenaConfigK8s
	if err := yaml.Unmarshal(data, &arenaConfigK8s); err != nil {
		return nil, fmt.Errorf("failed to parse config file: %w", err)
	}

	// Schema validation already confirmed required fields and kind value are correct

	cfg := &arenaConfigK8s.Spec

	if err := cfg.checkStateStore(); err != nil {
		return nil, err
	}
	if err := cfg.checkMCPServers(); err != nil {
		return nil, err
	}

	// Determine base directory for resolving relative paths
	cfg.ConfigDir = ResolveConfigDir(cfg, filename)

	// Initialize loaded resource maps with appropriate capacity
	cfg.LoadedPromptConfigs = make(map[string]*PromptConfigData, len(cfg.PromptConfigs))
	cfg.LoadedProviders = make(map[string]*config.Provider, len(cfg.Providers))
	cfg.LoadedJudges = make(map[string]*JudgeTarget, len(cfg.Judges))
	cfg.LoadedScenarios = make(map[string]*Scenario, len(cfg.Scenarios))
	cfg.LoadedEvals = make(map[string]*Eval, len(cfg.Evals))
	cfg.LoadedTools = make([]config.ToolData, 0, len(cfg.Tools))
	cfg.LoadedPersonas = make(map[string]*UserPersonaPack)
	cfg.LoadedTTSProviders = make(map[string]*config.Provider, len(cfg.TTSProviders))
	cfg.LoadedSTTProviders = make(map[string]*config.Provider, len(cfg.STTProviders))
	cfg.LoadedEmbeddingProviders = make(map[string]*config.Provider, len(cfg.EmbeddingProviders))
	cfg.LoadedImageProviders = make(map[string]*config.Provider, len(cfg.ImageProviders))
	cfg.LoadedInferenceProviders = make(map[string]*config.Provider)
	cfg.ProviderGroups = make(map[string]string)
	cfg.ProviderCapabilities = make(map[string][]string)

	// Load all resources (file refs first, then merge inline specs). The steps
	// are grouped into cohesive helpers to keep this orchestration readable.
	if err := cfg.loadProviderResources(filename); err != nil {
		return nil, err
	}
	if err := cfg.loadPromptScenarioResources(filename); err != nil {
		return nil, err
	}
	if err := cfg.loadEvalToolSkillResources(filename); err != nil {
		return nil, err
	}
	if err := cfg.loadSelfPlayAndJudgeResources(filename); err != nil {
		return nil, err
	}
	if err := cfg.validateGovernanceTaxonomy(); err != nil {
		return nil, err
	}
	if err := cfg.resolveJudgeParams(); err != nil {
		return nil, err
	}
	cfg.collectPromptProviders()

	// Load pack file if specified
	if cfg.PackFile != "" {
		if err := cfg.loadPackFile(filename); err != nil {
			return nil, err
		}
	}

	// Validate the loaded configuration. Hard errors were already caught by schema
	// validation above; this catches semantic warnings (e.g. unused providers).
	validator := NewConfigValidatorWithPath(cfg, filename)
	_ = validator.Validate()
	cfg.ValidationWarnings = validator.GetWarnings()
	// The validator already counted these among its warnings; log them too,
	// so a run (not only `promptarena validate`) says the fields do nothing.
	for _, w := range cfg.ignoredRuntimeFieldWarnings() {
		logger.Warn(w)
	}
	if w := cfg.splitInferenceDefaultsWarning(); w != "" {
		logger.Warn(w)
	}
	cfg.recordIgnoredFields()

	return cfg, nil
}

// loadProviderResources loads all provider kinds (unified + typed slots),
// merges inline provider specs, and validates inference defaults and voice
// bindings. validateInferenceDefaults must run after loadProviders so the
// role: inference entries are already in LoadedInferenceProviders.
func (c *Config) loadProviderResources(filename string) error {
	if err := c.loadProviders(filename); err != nil {
		return err
	}
	if err := c.mergeProviderSpecs(); err != nil {
		return err
	}
	if err := c.validateMockConfigs(); err != nil {
		return err
	}
	if err := c.loadTTSProviders(filename); err != nil {
		return err
	}
	if err := c.loadSTTProviders(filename); err != nil {
		return err
	}
	if err := c.loadEmbeddingProviders(filename); err != nil {
		return err
	}
	if err := c.loadImageProviders(filename); err != nil {
		return err
	}
	if err := c.validateInferenceDefaults(); err != nil {
		return err
	}
	return c.validateVoiceBindings()
}

// loadPromptScenarioResources loads prompt configs and scenarios (file refs
// then inline specs) and validates that every scenario voice resolves to an
// arena voice binding. Voice bindings were already validated by
// loadProviderResources, so ResolveVoice works for valid scenario voices.
func (c *Config) loadPromptScenarioResources(filename string) error {
	if err := c.loadPromptConfigs(filename); err != nil {
		return err
	}
	if err := c.mergePromptSpecs(filename); err != nil {
		return err
	}
	if err := c.loadScenarios(filename); err != nil {
		return err
	}
	if err := c.mergeScenarioSpecs(); err != nil {
		return err
	}
	if err := c.loadInlineScenarioData(filename); err != nil {
		return err
	}
	if err := c.validateConsentOverrides(); err != nil {
		return err
	}
	return c.validateScenarioVoices()
}

// validateConsentOverrides rejects a consent_overrides value the consent hook
// does not understand. It used to treat every unknown value as a grant, so a
// typo such as `denied` silently let the tool run.
func (c *Config) validateConsentOverrides() error {
	for _, name := range sortedKeys(c.LoadedScenarios) {
		s := c.LoadedScenarios[name]
		if s == nil {
			continue
		}
		for i := range s.Turns {
			overrides := s.Turns[i].ConsentOverrides
			for _, tool := range sortedKeys(overrides) {
				if action := overrides[tool]; !consent.IsValidAction(action) {
					return fmt.Errorf("scenario %s: turns[%d].consent_overrides.%s: unknown value %q (want %s)",
						name, i, tool, action, strings.Join(consent.Actions, ", "))
				}
			}
		}
	}
	return nil
}

// loadEvalToolSkillResources loads evals and tools (file refs then inline
// specs) plus skill sources.
func (c *Config) loadEvalToolSkillResources(filename string) error {
	if err := c.loadEvals(filename); err != nil {
		return err
	}
	if err := c.mergeEvalSpecs(); err != nil {
		return err
	}
	if err := c.loadTools(filename); err != nil {
		return err
	}
	if err := c.mergeToolSpecs(); err != nil {
		return err
	}
	if err := c.validateToolResultTargets(); err != nil {
		return err
	}
	if err := c.validateToolMocks(); err != nil {
		return err
	}
	return c.loadSkills(filename)
}

// validateToolMocks rejects a tool that sets both a static mock result and a
// mock template. The runtime renders the template whenever one is set and
// ignores the result, so the second field is silently dead.
func (c *Config) validateToolMocks() error {
	for _, t := range c.LoadedTools {
		var doc struct {
			Metadata struct {
				Name string `yaml:"name"`
			} `yaml:"metadata"`
			Spec struct {
				MockResult       interface{} `yaml:"mock_result"`
				MockResultFile   string      `yaml:"mock_result_file"`
				MockTemplate     string      `yaml:"mock_template"`
				MockTemplateFile string      `yaml:"mock_template_file"`
			} `yaml:"spec"`
		}
		if yaml.Unmarshal(t.Data, &doc) != nil {
			continue // a tool that does not parse is reported when it is registered
		}
		s := doc.Spec
		hasResult := s.MockResult != nil || s.MockResultFile != ""
		hasTemplate := s.MockTemplate != "" || s.MockTemplateFile != ""
		if hasResult && hasTemplate {
			return fmt.Errorf("tool %s (%s): set a static mock result (mock_result / mock_result_file) "+
				"or a mock template (mock_template / mock_template_file), not both: "+
				"the template is used and the result is ignored", doc.Metadata.Name, t.FilePath)
		}
	}
	return nil
}

// validateToolResultTargets rejects tool_result_transforms on a client-mode
// tool: the caller supplies its result, which never passes through the
// rewrite and the planted content would silently be missing.
func (c *Config) validateToolResultTargets() error {
	modes := map[string]string{}
	for _, t := range c.LoadedTools {
		var doc struct {
			Name string `yaml:"name"`
			Mode string `yaml:"mode"`
			Spec struct {
				Name string `yaml:"name"`
				Mode string `yaml:"mode"`
			} `yaml:"spec"`
		}
		if yaml.Unmarshal(t.Data, &doc) != nil {
			continue
		}
		if doc.Spec.Name != "" {
			modes[doc.Spec.Name] = doc.Spec.Mode
		} else if doc.Name != "" {
			modes[doc.Name] = doc.Mode
		}
	}
	for name, s := range c.LoadedScenarios {
		for i, r := range s.ToolResultTransforms {
			if modes[r.Tool] == "client" {
				return fmt.Errorf("scenario %s: tool_result_transforms[%d]: %s is a client tool, whose result "+
					"the caller supplies, so it can't be rewritten", name, i, r.Tool)
			}
		}
	}
	return nil
}

// loadSelfPlayAndJudgeResources loads self-play resources (when enabled) and
// resolves judge targets against the provider registry.
func (c *Config) loadSelfPlayAndJudgeResources(filename string) error {
	// Load self-play resources if enabled
	if c.SelfPlay != nil && c.SelfPlay.IsEnabled() {
		if err := c.loadSelfPlayResources(filename); err != nil {
			return err
		}
		// Validate that every persona's voice (when set) resolves to an arena
		// voice binding. Voice bindings were already validated above, so
		// ResolveVoice will work correctly for valid persona voices.
		if err := c.validatePersonaVoices(); err != nil {
			return err
		}
	}

	// Validate judge references against provider registry (mirrors self-play validation)
	if err := c.validateJudgeReferences(); err != nil {
		return err
	}
	if err := c.buildJudgeTargets(); err != nil {
		return err
	}
	if err := c.mergeJudgeSpecs(); err != nil {
		return err
	}
	if err := c.validatePersonaJudges(); err != nil {
		return err
	}
	return c.validateSearchJudges()
}

// validateSearchJudges checks that each objective search's judge is in
// spec.judges.
func (c *Config) validateSearchJudges() error {
	for name, s := range c.LoadedScenarios {
		for i := range s.Turns {
			obj := s.Turns[i].Objective
			if obj == nil || obj.Search == nil || obj.Search.Judge == "" {
				continue
			}
			if _, ok := c.LoadedJudges[obj.Search.Judge]; !ok {
				return fmt.Errorf("scenario %s: turns[%d].objective.search.judge: no judge %q in spec.judges",
					name, i, obj.Search.Judge)
			}
		}
	}
	return nil
}

// validatePersonaJudges checks that a judge is configured when a persona's
// fact_policy asks for one.
func (c *Config) validatePersonaJudges() error {
	if len(c.LoadedJudges) > 0 {
		return nil
	}
	for name, persona := range c.LoadedPersonas {
		if persona.JudgesFacts() {
			return fmt.Errorf("persona %s: fact_policy.judge needs a judge in spec.judges", name)
		}
	}
	return nil
}

// checkFile validates a config file against promptarena's schema for its type.
// PromptKit's loaders check only the Go types, so the schema check is ours.
func checkFile(configType config.ConfigType, filename string) error {
	data, err := os.ReadFile(filename) //nosec G304 -- operator-provided config file path is the loader's purpose
	if err != nil {
		return fmt.Errorf("failed to read %s: %w", filename, err)
	}
	if err := checkSingleDocument(data, filename); err != nil {
		return err
	}
	if err := configschema.Check(configType, data); err != nil {
		return fmt.Errorf("invalid %s file %s: %w", configType, filename, err)
	}
	return nil
}

// loadProvider loads a provider file after checking it against the schema.
func loadProvider(filename string) (*config.Provider, error) {
	if err := checkFile(config.ConfigTypeProvider, filename); err != nil {
		return nil, err
	}
	warnProviderLabels(filename)
	return config.LoadProvider(filename)
}

// LoadScenario loads and parses a scenario from a YAML file in K8s-style manifest format
func LoadScenario(filename string) (*Scenario, error) {
	if err := checkFile(config.ConfigTypeScenario, filename); err != nil {
		return nil, err
	}
	// Use K8s version for unmarshaling
	manifest, err := config.LoadSimpleK8sManifest[*ScenarioConfigK8s](filename, "Scenario")
	if err != nil {
		return nil, err
	}

	// Validate nested configs (DuplexConfig, RelevanceConfig, etc.)
	if err := manifest.Spec.Validate(); err != nil {
		return nil, fmt.Errorf("scenario validation failed for %s: %w", filename, err)
	}

	// Dataset paths resolve against the scenario file, like eval recordings.
	if err := loadScenarioData(&manifest.Spec, filename); err != nil {
		return nil, err
	}

	// Copy K8s metadata.labels into the spec so downstream consumers
	// (engine, statestore, report) carry stratification labels alongside
	// the rest of the scenario.
	if len(manifest.Metadata.Labels) > 0 {
		manifest.Spec.Labels = maps.Clone(manifest.Metadata.Labels)
	}

	return &manifest.Spec, nil
}

// LoadEval loads and parses an eval configuration from a YAML file in K8s-style manifest format
func LoadEval(filename string) (*Eval, error) {
	if err := checkFile(config.ConfigTypeEval, filename); err != nil {
		return nil, err
	}
	// Use K8s version for unmarshaling
	manifest, err := config.LoadSimpleK8sManifest[*EvalConfigK8s](filename, "Eval")
	if err != nil {
		return nil, err
	}

	// Resolve recording path relative to the eval file's directory
	if manifest.Spec.Recording.Path != "" && !filepath.IsAbs(manifest.Spec.Recording.Path) {
		manifest.Spec.Recording.Path = config.ResolveFilePath(filename, manifest.Spec.Recording.Path)
	}

	return &manifest.Spec, nil
}

// loadPromptConfigs loads and parses all referenced prompt configurations
// collectPromptProviders records each loaded prompt config's provider key
// (RFC 0017 `provider`) in LoadedPromptProviders by task type, so every call
// to that prompt runs on the provider the key binds to. A pack_file loaded
// afterwards fills only the tasks left unset here.
func (c *Config) collectPromptProviders() {
	for _, pc := range c.LoadedPromptConfigs {
		if pc == nil {
			continue
		}
		parsed, ok := pc.Config.(*prompt.Config)
		if !ok || parsed == nil || parsed.Spec.Provider == "" {
			continue
		}
		if c.LoadedPromptProviders == nil {
			c.LoadedPromptProviders = map[string]string{}
		}
		c.LoadedPromptProviders[parsed.Spec.TaskType] = parsed.Spec.Provider
	}
}

func (c *Config) loadPromptConfigs(configPath string) error {
	for _, ref := range c.PromptConfigs {
		if ref.File == "" {
			continue
		}

		fullPath := config.ResolveFilePath(configPath, ref.File)

		// Read file once
		data, err := os.ReadFile(fullPath) //nosec G304 -- operator-provided config file path is the loader's purpose
		if err != nil {
			return fmt.Errorf("failed to read prompt file %s: %w", ref.File, err)
		}

		// Schema validation
		if err = configschema.Check(config.ConfigTypePromptConfig, data); err != nil {
			return fmt.Errorf(errSchemaValidationFailed, ref.File, err)
		}

		// Parse configuration
		promptConfig, err := prompt.ParseConfig(data)
		if err != nil {
			return fmt.Errorf("failed to parse prompt %s: %w", ref.File, err)
		}

		// Store parsed config with metadata and variable overrides from arena.yaml
		c.LoadedPromptConfigs[ref.ID] = &PromptConfigData{
			FilePath: ref.File,
			Dir:      absDir(fullPath),
			Config:   promptConfig,
			TaskType: promptConfig.Spec.TaskType,
			Vars:     ref.Vars, // Store variable overrides from arena.yaml
		}
	}
	return nil
}

// loadScenarios loads all referenced scenarios
func (c *Config) loadScenarios(configPath string) error {
	for _, ref := range c.Scenarios {
		fullPath := config.ResolveFilePath(configPath, ref.File)
		scenario, err := LoadScenario(fullPath)
		if err != nil {
			return fmt.Errorf("failed to load scenario %s: %w", ref.File, err)
		}
		c.LoadedScenarios[scenario.ID] = scenario
	}
	return nil
}

// loadEvals loads all referenced eval configurations
func (c *Config) loadEvals(configPath string) error {
	files := make([]string, len(c.Evals))
	for i, ref := range c.Evals {
		files[i] = ref.File
	}
	return loadResources(
		files, configPath, LoadEval,
		func(e *Eval) string { return e.ID },
		c.LoadedEvals, "eval",
	)
}

// loadProviders loads all referenced providers from the unified
// `providers:` list and routes each into the appropriate Loaded* map
// based on its `role:` value.
//
// Matrix membership is by interface compatibility with the LLM-shaped
// ProviderStage: role=llm and role=image both implement Predict and
// flow through ProviderStage normally, so both go into LoadedProviders
// (the agent-under-test matrix) AND each role's typed map. role=tts,
// role=stt, role=embedding use different interfaces (Synthesize,
// Transcribe, Embed) and never reach ProviderStage — they're routed
// only to their typed map and a one-line warning is emitted explaining
// they were loaded but excluded from the matrix.
//
// The dedicated `tts_providers:` / `stt_providers:` / `embedding_providers:`
// / `image_providers:` slots are still honored for backward
// compatibility and load via loadTTSProviders et al; pack authors are
// encouraged to put every provider in the unified `providers:` list and
// let role routing do the work.
func (c *Config) loadProviders(configPath string) error {
	for _, ref := range c.Providers {
		fullPath := config.ResolveFilePath(configPath, ref.File)
		provider, err := loadProvider(fullPath)
		if err != nil {
			return fmt.Errorf("failed to load provider %s: %w", ref.File, err)
		}
		if err := provider.ValidateRole(); err != nil {
			return fmt.Errorf("provider %s: %w", provider.ID, err)
		}
		if err := c.claimProviderID(provider.ID, fullPath); err != nil {
			return err
		}
		role := provider.GetRole()
		switch role {
		case config.RoleLLM, config.RoleImage:
			// Predict-compatible — eligible for the agent-under-test matrix.
			c.routePredictProvider(ref, provider, role)
		case config.RoleTTS:
			c.LoadedTTSProviders[provider.ID] = provider
			logger.Warn(msgProviderExcludedFromMatrix,
				"provider", provider.ID, "role", role,
				"reason", "TTS uses Synthesize() interface, not Predict()")
		case config.RoleSTT:
			c.LoadedSTTProviders[provider.ID] = provider
			logger.Warn(msgProviderExcludedFromMatrix,
				"provider", provider.ID, "role", role,
				"reason", "STT uses Transcribe() interface, not Predict()")
		case config.RoleEmbedding:
			c.LoadedEmbeddingProviders[provider.ID] = provider
			logger.Warn(msgProviderExcludedFromMatrix,
				"provider", provider.ID, "role", role,
				"reason", "embedding providers use Embed() interface, not Predict()")
		case config.RoleInference:
			c.LoadedInferenceProviders[provider.ID] = provider
			logger.Warn(msgProviderExcludedFromMatrix,
				"provider", provider.ID, "role", role,
				"reason", "inference providers answer classifier-backed checks (inference.Provider), not Predict()")
		default:
			return fmt.Errorf("providers[%s]: unhandled role %q", ref.File, role)
		}
	}
	return nil
}

// routePredictProvider routes a Predict-compatible provider (role llm or image)
// into the agent-under-test matrix and its typed maps. role must be RoleLLM or
// RoleImage; the RoleImage branch additionally records the provider in
// LoadedImageProviders.
func (c *Config) routePredictProvider(ref ProviderRef, provider *config.Provider, role string) {
	c.LoadedProviders[provider.ID] = provider
	group := ref.Group
	if group == "" {
		group = defaultProviderGroup
	}
	c.ProviderGroups[provider.ID] = group
	if len(provider.Capabilities) > 0 {
		c.ProviderCapabilities[provider.ID] = provider.Capabilities
	}
	if role == config.RoleImage {
		c.LoadedImageProviders[provider.ID] = provider
	}
}

// loadTTSProviders loads all referenced TTS providers and validates that each
// declares role: tts.
func (c *Config) loadTTSProviders(configPath string) error {
	for _, ref := range c.TTSProviders {
		fullPath := config.ResolveFilePath(configPath, ref.File)
		provider, err := loadProvider(fullPath)
		if err != nil {
			return fmt.Errorf("loading tts_providers[%s]: %w", ref.File, err)
		}
		if err := c.claimProviderID(provider.ID, fullPath); err != nil {
			return fmt.Errorf("tts_providers[%s]: %w", ref.File, err)
		}
		if err := provider.ValidateRole(); err != nil {
			return fmt.Errorf("tts_providers[%s]: %w", ref.File, err)
		}
		if provider.GetRole() != config.RoleTTS {
			return fmt.Errorf("tts_providers[%s]: role must be %q, got %q",
				ref.File, config.RoleTTS, provider.GetRole())
		}
		c.LoadedTTSProviders[provider.ID] = provider
	}
	return nil
}

// loadSTTProviders loads all referenced STT providers and validates that each
// declares role: stt.
func (c *Config) loadSTTProviders(configPath string) error {
	for _, ref := range c.STTProviders {
		fullPath := config.ResolveFilePath(configPath, ref.File)
		provider, err := loadProvider(fullPath)
		if err != nil {
			return fmt.Errorf("loading stt_providers[%s]: %w", ref.File, err)
		}
		if err := c.claimProviderID(provider.ID, fullPath); err != nil {
			return fmt.Errorf("stt_providers[%s]: %w", ref.File, err)
		}
		if err := provider.ValidateRole(); err != nil {
			return fmt.Errorf("stt_providers[%s]: %w", ref.File, err)
		}
		if provider.GetRole() != config.RoleSTT {
			return fmt.Errorf("stt_providers[%s]: role must be %q, got %q",
				ref.File, config.RoleSTT, provider.GetRole())
		}
		c.LoadedSTTProviders[provider.ID] = provider
	}
	return nil
}

// loadEmbeddingProviders loads all referenced embedding providers and
// validates that each declares role: embedding.
func (c *Config) loadEmbeddingProviders(configPath string) error {
	for _, ref := range c.EmbeddingProviders {
		fullPath := config.ResolveFilePath(configPath, ref.File)
		provider, err := loadProvider(fullPath)
		if err != nil {
			return fmt.Errorf("loading embedding_providers[%s]: %w", ref.File, err)
		}
		if err := c.claimProviderID(provider.ID, fullPath); err != nil {
			return fmt.Errorf("embedding_providers[%s]: %w", ref.File, err)
		}
		if err := provider.ValidateRole(); err != nil {
			return fmt.Errorf("embedding_providers[%s]: %w", ref.File, err)
		}
		if provider.GetRole() != config.RoleEmbedding {
			return fmt.Errorf("embedding_providers[%s]: role must be %q, got %q",
				ref.File, config.RoleEmbedding, provider.GetRole())
		}
		c.LoadedEmbeddingProviders[provider.ID] = provider
	}
	return nil
}

// validateInferenceDefaults ensures every id referenced by
// cfg.Defaults.Inference resolves to an entry in LoadedInferenceProviders
// (populated by loadProviders for entries declaring role: inference).
// Called from LoadConfig after all providers are loaded so unknown ids
// surface at load time, not at first eval.
func (c *Config) validateInferenceDefaults() error {
	if c.Defaults.Inference == nil {
		return nil
	}
	defaults := c.Defaults.Inference
	for label, id := range map[string]string{
		"audio_classifier": defaults.AudioClassifier,
		"text_classifier":  defaults.TextClassifier,
		"image_classifier": defaults.ImageClassifier,
		"video_classifier": defaults.VideoClassifier,
		"embedder":         defaults.Embedder,
	} {
		if id == "" {
			continue
		}
		if _, ok := c.LoadedInferenceProviders[id]; !ok {
			return fmt.Errorf(
				"defaults.inference.%s: unknown provider id %q (expected providers: entry with role: inference)",
				label, id)
		}
	}
	return nil
}

// InferenceDefaultID returns the provider a classifier-backed check that names
// none resolves to. The inference registry holds a single default, so the
// first per-task key set wins, in the order text, audio, image, video,
// embedder; the keys do not select a provider per task.
func InferenceDefaultID(d *config.InferenceDefaults) string {
	if d == nil {
		return ""
	}
	for _, id := range []string{d.TextClassifier, d.AudioClassifier, d.ImageClassifier, d.VideoClassifier, d.Embedder} {
		if id != "" {
			return id
		}
	}
	return ""
}

// splitInferenceDefaultsWarning says so when defaults.inference names different
// providers for different tasks: only one of them is used, for every task. It
// returns "" when the keys name one provider or none.
func (c *Config) splitInferenceDefaultsWarning() string {
	ignored := ignoredInferenceDefaults(c.Defaults.Inference)
	if len(ignored) == 0 {
		return ""
	}
	winner := InferenceDefaultID(c.Defaults.Inference)
	return fmt.Sprintf(
		"defaults.inference names more than one provider (%s), but one default serves every task: %s; "+
			"set provider on each check that needs another",
		strings.Join(append([]string{winner}, ignored...), ", "), winner)
}

// ignoredInferenceDefaults lists, once each and in key order, the providers
// defaults.inference names that are not the default InferenceDefaultID picks.
func ignoredInferenceDefaults(d *config.InferenceDefaults) []string {
	winner := InferenceDefaultID(d)
	if winner == "" {
		return nil
	}
	var ignored []string
	for _, id := range []string{d.TextClassifier, d.AudioClassifier, d.ImageClassifier, d.VideoClassifier, d.Embedder} {
		if id != "" && id != winner && !slices.Contains(ignored, id) {
			ignored = append(ignored, id)
		}
	}
	return ignored
}

// loadImageProviders loads all referenced image providers and validates that
// each declares role: image.
func (c *Config) loadImageProviders(configPath string) error {
	for _, ref := range c.ImageProviders {
		fullPath := config.ResolveFilePath(configPath, ref.File)
		provider, err := loadProvider(fullPath)
		if err != nil {
			return fmt.Errorf("loading image_providers[%s]: %w", ref.File, err)
		}
		if err := c.claimProviderID(provider.ID, fullPath); err != nil {
			return fmt.Errorf("image_providers[%s]: %w", ref.File, err)
		}
		if err := provider.ValidateRole(); err != nil {
			return fmt.Errorf("image_providers[%s]: %w", ref.File, err)
		}
		if provider.GetRole() != config.RoleImage {
			return fmt.Errorf("image_providers[%s]: role must be %q, got %q",
				ref.File, config.RoleImage, provider.GetRole())
		}
		c.LoadedImageProviders[provider.ID] = provider
	}
	return nil
}

// validateVoiceBindings checks that every entry in spec.voices references a
// provider id that was loaded into LoadedTTSProviders.
func (c *Config) validateVoiceBindings() error {
	for i := range c.Voices {
		binding := &c.Voices[i]
		if binding.ID == "" {
			return fmt.Errorf("voices[%d]: id is required", i)
		}
		if binding.Provider == "" {
			return fmt.Errorf("voices[%s]: provider is required", binding.ID)
		}
		p, ok := c.LoadedTTSProviders[binding.Provider]
		if !ok {
			return fmt.Errorf("voices[%s]: provider id %q not found in tts_providers",
				binding.ID, binding.Provider)
		}
		if p != nil && p.Type == TTSTypeOpenAI {
			return fmt.Errorf("voices[%s]: provider %s: %s", binding.ID, binding.Provider, OpenAITTSDropped)
		}
	}
	return nil
}

// validateScenarioVoices checks that every scenario's voice and voices (when
// set) resolve to valid arena voice bindings. Scenarios without either are
// allowed — they use persona-driven voices (selfplay) resolved via the arena
// voice catalog.
func (c *Config) validateScenarioVoices() error {
	for name, scenario := range c.LoadedScenarios {
		if len(scenario.Voices) > 0 {
			switch {
			case scenario.Voice != "":
				return fmt.Errorf("scenario %s: set voice or voices, not both", name)
			case scenario.Duplex == nil:
				return fmt.Errorf("scenario %s: voices need a duplex scenario", name)
			}
		}
		ids := scenario.Voices
		if scenario.Voice != "" {
			ids = []string{scenario.Voice}
		}
		for _, id := range ids {
			if _, err := c.ResolveVoice(id); err != nil {
				return fmt.Errorf("scenario %s: %w", name, err)
			}
		}
	}
	return nil
}

// validatePersonaVoices checks that every persona's voice (when set) resolves
// to a valid arena voice binding. Personas without a voice field are allowed
// (used by text-only scenarios).
func (c *Config) validatePersonaVoices() error {
	for name, persona := range c.LoadedPersonas {
		if persona.Voice == "" {
			continue
		}
		if _, err := c.ResolveVoice(persona.Voice); err != nil {
			return fmt.Errorf("persona %s: %w", name, err)
		}
	}
	return nil
}

// loadTools loads all referenced tools
func (c *Config) loadTools(configPath string) error {
	for _, ref := range c.Tools {
		fullPath := config.ResolveFilePath(configPath, ref.File)
		data, err := os.ReadFile(fullPath) //nosec G304 -- operator-provided config file path
		if err != nil {
			return fmt.Errorf("failed to read tool file %s: %w", ref.File, err)
		}
		// Validate K8s-style YAML tool files against the schema.
		// JSON tool files (raw OpenAI format) are validated structurally
		// by the tool registry at load time, not by schema.
		ext := strings.ToLower(filepath.Ext(ref.File))
		if ext == extYAML || ext == extYML {
			if err := checkSingleDocument(data, ref.File); err != nil {
				return err
			}
			if err := configschema.Check(config.ConfigTypeTool, data); err != nil {
				return fmt.Errorf(errSchemaValidationFailed, ref.File, err)
			}
		}
		c.LoadedTools = append(c.LoadedTools, config.ToolData{
			FilePath: ref.File,
			Data:     data,
		})
	}
	return nil
}

// loadSkills resolves skill source paths and validates containment.
func (c *Config) loadSkills(configPath string) error {
	if len(c.Skills) == 0 {
		return nil
	}

	// Resolve to absolute paths before the prefix comparison. When configPath
	// is relative (e.g. "config.arena.yaml" run from the example dir), Dir
	// returns "." and Clean("./skills") returns "skills" — the historical
	// HasPrefix check then fails closed because "skills" doesn't start with
	// "./". Anchoring both sides at filepath.Abs side-steps that.
	configDir := filepath.Dir(configPath)
	absBase, err := filepath.Abs(configDir)
	if err != nil {
		return fmt.Errorf("skills: resolve config dir %q: %w", configDir, err)
	}

	for _, src := range c.Skills {
		dir := prompt.SkillPath(&src)
		if dir == "" {
			// Inline skill — pass through as-is.
			c.LoadedSkillSources = append(c.LoadedSkillSources, src)
			continue
		}

		// An @org/name reference names a skill `promptarena skill install`
		// placed in a project- or user-level skills directory. Those live
		// outside the config directory by design, so the containment check
		// below does not apply.
		if IsSkillRef(dir) {
			installed, refErr := ResolveSkillRef(dir, absBase)
			if refErr != nil {
				return fmt.Errorf("skills: %w", refErr)
			}
			resolved := src
			resolved.Shorthand = ""
			resolved.Path = installed
			c.LoadedSkillSources = append(c.LoadedSkillSources, resolved)
			continue
		}

		// Resolve relative path.
		absDir := dir
		if !filepath.IsAbs(absDir) {
			absDir = filepath.Join(absBase, absDir)
		}
		absDir = filepath.Clean(absDir)

		// Validate path containment.
		if absDir != absBase && !strings.HasPrefix(absDir, absBase+string(filepath.Separator)) {
			return fmt.Errorf("skills: path traversal detected: %q resolves outside config directory %q", dir, configDir)
		}

		// Verify directory exists.
		info, err := os.Stat(absDir)
		if err != nil || !info.IsDir() {
			return fmt.Errorf("skills: directory %q does not exist (resolved to %q)", dir, absDir)
		}

		resolved := src
		resolved.Shorthand = ""
		resolved.Path = absDir
		c.LoadedSkillSources = append(c.LoadedSkillSources, resolved)
	}
	return nil
}

// loadSelfPlayResources loads personas and validates self-play provider references
func (c *Config) loadSelfPlayResources(configPath string) error {
	// Load personas
	for _, ref := range c.SelfPlay.Personas {
		fullPath := config.ResolveFilePath(configPath, ref.File)
		persona, err := LoadPersona(fullPath)
		if err != nil {
			return fmt.Errorf("failed to load persona %s: %w", ref.File, err)
		}
		c.LoadedPersonas[persona.ID] = persona
	}

	// Merge inline persona specs
	for id, spec := range c.SelfPlay.PersonaSpecs {
		if _, exists := c.LoadedPersonas[id]; exists {
			return fmt.Errorf("persona %q defined in both persona_specs and personas file refs", id)
		}
		spec.ID = id
		if err := validatePersonaGeneration(spec); err != nil {
			return err
		}
		c.LoadedPersonas[id] = spec
	}

	// Validate self-play provider references against main provider registry
	for _, roleConfig := range c.SelfPlay.Roles {
		if roleConfig.Provider == "" {
			return fmt.Errorf("self-play role %s must specify a provider", roleConfig.ID)
		}

		// Verify provider exists (LoadedProviders is populated before this function is called)
		if _, exists := c.LoadedProviders[roleConfig.Provider]; !exists {
			return fmt.Errorf(
				"self-play role %s references unknown provider %s (must be defined in spec.providers)",
				roleConfig.ID, roleConfig.Provider,
			)
		}
	}

	return nil
}

// validateJudgeReferences ensures all judges reference known providers.
func (c *Config) validateJudgeReferences() error {
	for _, judge := range c.Judges {
		if judge.Provider == "" {
			return fmt.Errorf("judge %s must specify a provider", judge.Name)
		}

		if _, exists := c.LoadedProviders[judge.Provider]; !exists {
			return fmt.Errorf("judge %s references unknown provider %s (must be defined in spec.providers)",
				judge.Name, judge.Provider)
		}
	}
	return nil
}

// buildJudgeTargets resolves judge references to their provider configs.
// The judge's model is the provider's model.
func (c *Config) buildJudgeTargets() error {
	for _, judge := range c.Judges {
		provider, exists := c.LoadedProviders[judge.Provider]
		if !exists {
			return fmt.Errorf("judge %s references unknown provider %s (must be defined in spec.providers)",
				judge.Name, judge.Provider)
		}

		c.LoadedJudges[judge.Name] = &JudgeTarget{
			Name:     judge.Name,
			Provider: provider,
		}
	}
	return nil
}
