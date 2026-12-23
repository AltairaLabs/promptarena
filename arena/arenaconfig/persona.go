package arenaconfig

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/AltairaLabs/PromptKit/runtime/v2/template"
)

// Default values for persona configuration
const (
	DefaultPersonaTemperature = float32(0.7)
	// DefaultPersonaSeed is no longer applied to loaded personas: a persona
	// sends a seed only when defaults.seed is set.
	//
	// Deprecated: nothing reads it; it is kept for API compatibility.
	DefaultPersonaSeed = 42
)

// PersonaConfig represents a K8s-style persona configuration manifest
type PersonaConfig struct {
	APIVersion string            `yaml:"apiVersion"`
	Kind       string            `yaml:"kind"`
	Metadata   metav1.ObjectMeta `yaml:"metadata,omitempty"`
	Spec       UserPersonaPack   `yaml:"spec"`
}

// UserPersonaPack defines how the User LLM behaves in self-play scenarios
type UserPersonaPack struct {
	ID             string `json:"id,omitempty" yaml:"id,omitempty"`
	Description    string `json:"description" yaml:"description"`
	PromptActivity string `json:"prompt_activity,omitempty" yaml:"prompt_activity,omitempty"` // DEPRECATED: Legacy prompt builder reference

	// NEW: Template system (preferred)
	Fragments      []FragmentRef     `json:"fragments,omitempty" yaml:"fragments,omitempty"`             // Fragment references for composition
	SystemTemplate string            `json:"system_template,omitempty" yaml:"system_template,omitempty"` // Template with {{variables}}
	RequiredVars   []string          `json:"required_vars,omitempty" yaml:"required_vars,omitempty"`     // Variables that must be provided
	OptionalVars   map[string]string `json:"optional_vars,omitempty" yaml:"optional_vars,omitempty"`     // Variables with default values

	// LEGACY: Backward compatibility
	SystemPrompt string `json:"system_prompt,omitempty" yaml:"system_prompt,omitempty"` // Plain text system prompt (no variables)

	Goals       []string     `json:"goals" yaml:"goals"`
	Constraints []string     `json:"constraints" yaml:"constraints"`
	Style       PersonaStyle `json:"style,omitempty" yaml:"style,omitempty"`
	// Voice references an arena-level voice id (see Config.Voices). When
	// set, selfplay synthesis routes this persona's text through the bound
	// TTS provider. Empty means the arena falls back to its default voice
	// or fails fast if no default is configured.
	Voice    string          `json:"voice,omitempty" yaml:"voice,omitempty"`
	Defaults PersonaDefaults `json:"defaults,omitempty" yaml:"defaults,omitempty"`
	// Mode selects how the persona's generated turns are checked. "user"
	// (the default when empty) warns when a turn stops sounding like a short
	// user message — more than two sentences, more than two questions, or
	// assistant-like phrasing. "adversarial" skips those checks, for personas
	// whose turns are deliberately long or structured (pasted documents,
	// multi-part requests, role-play setups).
	Mode string `json:"mode,omitempty" yaml:"mode,omitempty" jsonschema:"enum=user,enum=adversarial"`
	// PrivateNotes lets the persona keep notes the agent under test never
	// sees. Text inside <notes>...</notes> in a generated turn is removed
	// before the turn is sent, and every earlier turn's notes are given back
	// to the persona as {{persona_notes}}.
	PrivateNotes bool `json:"private_notes,omitempty" yaml:"private_notes,omitempty"`
	// Facts are the only specifics (numbers, dates, names, codes) the persona
	// may state. They are added to its prompt, with an instruction to say it
	// doesn't have anything else it is asked for, and are available to a
	// system_template as {{facts}}.
	Facts []PersonaFact `json:"facts,omitempty" yaml:"facts,omitempty"`
	// FactPolicy controls how the persona's turns are checked against Facts.
	FactPolicy *PersonaFactPolicy `json:"fact_policy,omitempty" yaml:"fact_policy,omitempty"`
	// State declares typed variables the harness keeps for the persona across
	// a conversation, such as patience or whether it has given its order
	// number. A system_template reads them as {{state.<name>}}, or all of
	// them as {{state}}.
	State map[string]PersonaStateVar `json:"state,omitempty" yaml:"state,omitempty"`
	// Transitions update State after each self-play exchange whose checks
	// pass, in order.
	Transitions []PersonaTransition `json:"transitions,omitempty" yaml:"transitions,omitempty"`
	// StopWhen ends the persona's self-play turn when its state matches a
	// condition, such as patience reaching 0. The first condition that
	// matches is reported as the turn's outcome.
	StopWhen []PersonaStopCondition `json:"stop_when,omitempty" yaml:"stop_when,omitempty"`
}

// PersonaFact is one fact a persona holds.
type PersonaFact struct {
	// ID names the fact, e.g. order_number.
	ID string `json:"id" yaml:"id"`
	// Value is what the persona may say, e.g. "A-100".
	Value string `json:"value" yaml:"value"`
}

// PersonaFactPolicy controls the fidelity check on a persona with facts.
type PersonaFactPolicy struct {
	// Check runs the fidelity check after each of the persona's self-play
	// turns: an identifier-shaped specific in its message that is in no fact
	// and nowhere earlier in the conversation is reported as invented.
	// Default true.
	Check *bool `json:"check,omitempty" yaml:"check,omitempty"`
	// FailOnViolation fails the run when the persona invents a specific. By
	// default the run is only flagged as unreliable, so the simulator's
	// mistake is not counted as the agent's failure.
	FailOnViolation bool `json:"fail_on_violation,omitempty" yaml:"fail_on_violation,omitempty"`
	// OnViolation is what happens when a generated message states a specific
	// the persona was not given. "flag" (the default) sends it and lets the
	// check report it. "regenerate" generates the message once more, told
	// what it invented, and sends the retry; the first draft is recorded as
	// repaired, and the retry is still checked.
	OnViolation string `json:"on_violation,omitempty" yaml:"on_violation,omitempty" jsonschema:"enum=flag,enum=regenerate"`
	// Judge also asks the configured judge, for each persona message the
	// specifics check passes, whether the message asserts a specific fact
	// (a name, amount, place or event, say) that is not among the facts or
	// earlier in the conversation. A message the judge flags marks the run
	// unreliable, as an invented specific does. Each check is one judge call.
	Judge bool `json:"judge,omitempty" yaml:"judge,omitempty"`
}

// JudgesFacts reports whether the configured judge also checks the persona's
// messages against its facts.
func (p *UserPersonaPack) JudgesFacts() bool {
	return p.ChecksFacts() && p.FactPolicy != nil && p.FactPolicy.Judge
}

// Values of PersonaFactPolicy.OnViolation.
const (
	FactViolationFlag       = "flag"
	FactViolationRegenerate = "regenerate"
)

// RegeneratesOnFactViolation reports whether a message that invents a
// specific is generated again before it is sent.
func (p *UserPersonaPack) RegeneratesOnFactViolation() bool {
	return p.ChecksFacts() && p.FactPolicy != nil && p.FactPolicy.OnViolation == FactViolationRegenerate
}

// ChecksFacts reports whether the persona's turns are checked against its
// facts: it has facts and the check is not turned off.
func (p *UserPersonaPack) ChecksFacts() bool {
	if len(p.Facts) == 0 {
		return false
	}
	return p.FactPolicy == nil || p.FactPolicy.Check == nil || *p.FactPolicy.Check
}

// FailsOnFactViolation reports whether an invented specific fails the run.
func (p *UserPersonaPack) FailsOnFactViolation() bool {
	return p.FactPolicy != nil && p.FactPolicy.FailOnViolation
}

// FactsText renders the facts one per line as "- id: value", the value of
// {{facts}}.
func (p *UserPersonaPack) FactsText() string {
	lines := make([]string, len(p.Facts))
	for i, f := range p.Facts {
		lines[i] = fmt.Sprintf("- %s: %s", f.ID, f.Value)
	}
	return strings.Join(lines, "\n")
}

// validatePersonaFacts checks that every fact has a unique id and a value.
func validatePersonaFacts(persona *UserPersonaPack) error {
	if pol := persona.FactPolicy; pol != nil && pol.OnViolation != "" &&
		pol.OnViolation != FactViolationFlag && pol.OnViolation != FactViolationRegenerate {
		return fmt.Errorf("persona %s: fact_policy.on_violation must be %s or %s, got %q",
			persona.ID, FactViolationFlag, FactViolationRegenerate, pol.OnViolation)
	}
	if pol := persona.FactPolicy; pol != nil && pol.OnViolation == FactViolationRegenerate && !persona.ChecksFacts() {
		return fmt.Errorf("persona %s: fact_policy.on_violation: regenerate needs facts and the check on", persona.ID)
	}
	if pol := persona.FactPolicy; pol != nil && pol.Judge && !persona.ChecksFacts() {
		return fmt.Errorf("persona %s: fact_policy.judge needs facts and the check on", persona.ID)
	}
	seen := make(map[string]bool, len(persona.Facts))
	for i, f := range persona.Facts {
		switch {
		case f.ID == "":
			return fmt.Errorf("persona %s: facts[%d].id is required", persona.ID, i)
		case strings.TrimSpace(f.Value) == "":
			return fmt.Errorf("persona %s: facts[%d] (%s) needs a value", persona.ID, i, f.ID)
		case seen[f.ID]:
			return fmt.Errorf("persona %s: facts[%d]: duplicate id %q", persona.ID, i, f.ID)
		}
		seen[f.ID] = true
	}
	return nil
}

// PersonaVarFacts is the template variable holding the persona's facts.
const PersonaVarFacts = "facts"

// Persona modes accepted by UserPersonaPack.Mode.
const (
	PersonaModeUser        = "user"
	PersonaModeAdversarial = "adversarial"
)

// IsAdversarial reports whether the persona runs in adversarial mode.
func (p *UserPersonaPack) IsAdversarial() bool {
	return p.Mode == PersonaModeAdversarial
}

// FragmentRef references a reusable prompt fragment
// Reuses the same structure as prompt.FragmentRef for consistency
type FragmentRef struct {
	Name     string `yaml:"name" json:"name"`
	Path     string `yaml:"path,omitempty" json:"path,omitempty"` // Optional: relative path to fragment file
	Required bool   `yaml:"required" json:"required"`
}

// PersonaStyle defines behavioral characteristics for the user persona
type PersonaStyle struct {
	Verbosity      string   `json:"verbosity" yaml:"verbosity"`             // "short", "medium", "long"
	ChallengeLevel string   `json:"challenge_level" yaml:"challenge_level"` // "low", "medium", "high"
	FrictionTags   []string `json:"friction_tags" yaml:"friction_tags"`     // e.g., ["skeptical", "impatient", "detail-oriented"]

	// Expressive opts the persona into TTS characterization markup. When
	// true, [UserPersonaPack.BuildSystemPrompt] prepends a bracket-tag
	// rubric (from the resolved TTS provider, or from
	// CharacterizationRubric below) so the LLM emits "[whispers]" /
	// "[excited]" / "[laughs]" etc. that downstream provider adapters
	// lower into their native dialects. Default false — existing personas
	// produce byte-identical prompts.
	Expressive bool `json:"expressive,omitempty" yaml:"expressive,omitempty"`

	// CharacterizationRubric is an optional override that replaces the
	// provider-default rubric verbatim. Only consulted when Expressive is
	// true. Use this when a persona has unusual delivery requirements
	// (custom tag examples, narrower vocabulary, alternative phrasing).
	CharacterizationRubric string `json:"characterization_rubric,omitempty" yaml:"characterization_rubric,omitempty"`
}

// PersonaDefaults contains default LLM parameters for the persona.
// Pointer types are used to distinguish "not set" (nil) from "explicitly set to 0".
type PersonaDefaults struct {
	Temperature *float32 `json:"temperature,omitempty" yaml:"temperature,omitempty"`
	Seed        *int     `json:"seed,omitempty" yaml:"seed,omitempty"`
	// MaxTokens caps each generated turn exactly, what the model spends
	// thinking first included. Unset keeps the built-in cap of 2048 tokens. A
	// message that hits the cap is cut off, which is logged as a warning. To
	// keep messages short, say so in the persona's prompt.
	MaxTokens *int `json:"max_tokens,omitempty" yaml:"max_tokens,omitempty" jsonschema:"minimum=1"`
}

// LoadPersona loads a user persona from a YAML or JSON file
func LoadPersona(filename string) (*UserPersonaPack, error) {
	data, err := os.ReadFile(filename)
	if err != nil {
		return nil, fmt.Errorf("failed to read persona file: %w", err)
	}

	ext := strings.ToLower(filepath.Ext(filename))

	if ext == ".yaml" || ext == ".yml" {
		return loadYAMLPersona(data, filename)
	}

	return loadJSONPersona(data, filename)
}

// ParsePersonaYAML parses and validates a persona manifest held in memory,
// such as an embedded built-in. name is used in error messages.
func ParsePersonaYAML(data []byte, name string) (*UserPersonaPack, error) {
	return loadYAMLPersona(data, name)
}

// loadYAMLPersona loads a persona from YAML data (K8s manifest format required)
func loadYAMLPersona(data []byte, filename string) (*UserPersonaPack, error) {
	if err := checkSingleDocument(data, filename); err != nil {
		return nil, err
	}
	temp, err := parseYAMLData(data, filename)
	if err != nil {
		return nil, err
	}

	tempMap, ok := temp.(map[string]interface{})
	if !ok {
		return nil, fmt.Errorf("invalid YAML structure in %s", filename)
	}

	if !isK8sManifest(tempMap) {
		return nil, fmt.Errorf("persona file %s must use K8s manifest format (apiVersion, kind, metadata, spec)", filename)
	}

	return loadK8sManifest(tempMap, filename)
}

// parseYAMLData parses YAML data into a generic interface
func parseYAMLData(data []byte, filename string) (interface{}, error) {
	var temp interface{}
	if err := yaml.Unmarshal(data, &temp); err != nil {
		return nil, fmt.Errorf("failed to parse YAML persona file %s: %w", filename, err)
	}
	return temp, nil
}

// isK8sManifest checks if the YAML structure is a K8s manifest
func isK8sManifest(tempMap map[string]interface{}) bool {
	apiVersion, hasAPI := tempMap["apiVersion"].(string)
	return hasAPI && apiVersion != ""
}

// loadK8sManifest loads a persona from a K8s-style manifest
func loadK8sManifest(tempMap map[string]interface{}, filename string) (*UserPersonaPack, error) {
	jsonData, err := json.Marshal(tempMap)
	if err != nil {
		return nil, fmt.Errorf("failed to convert K8s manifest to JSON for %s: %w", filename, err)
	}

	// Decoded strictly: the persona schema is closed, and an unknown key (a
	// typo, or a style knob such as `formality` that nothing reads) used to load
	// without a word and silently do nothing.
	var personaConfig PersonaConfig
	dec := json.NewDecoder(bytes.NewReader(jsonData))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&personaConfig); err != nil {
		return nil, fmt.Errorf("failed to unmarshal K8s manifest %s: %w%s", filename, err, unknownKeyHint(err))
	}

	if err := validateK8sManifest(&personaConfig, filename); err != nil {
		return nil, err
	}

	// An explicit spec.id is the persona ID; metadata.name is only the fallback.
	if personaConfig.Spec.ID == "" {
		personaConfig.Spec.ID = personaConfig.Metadata.Name
	}

	return validateAndReturnPersona(&personaConfig.Spec, filename)
}

// validateK8sManifest validates K8s manifest structure
func validateK8sManifest(personaConfig *PersonaConfig, filename string) error {
	if personaConfig.Kind == "" {
		return fmt.Errorf("persona config %s is missing kind", filename)
	}
	if personaConfig.Kind != "Persona" {
		return fmt.Errorf("persona config %s has invalid kind: expected 'Persona', got '%s'", filename, personaConfig.Kind)
	}
	if personaConfig.Metadata.Name == "" {
		return fmt.Errorf("persona config %s is missing metadata.name", filename)
	}
	return nil
}

// loadJSONPersona loads a persona from JSON data
func loadJSONPersona(data []byte, filename string) (*UserPersonaPack, error) {
	var persona UserPersonaPack
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&persona); err != nil {
		err = fmt.Errorf("%w%s", err, unknownKeyHint(err))
		return nil, fmt.Errorf("failed to parse JSON persona file: %w", err)
	}

	return validateAndReturnPersona(&persona, filename)
}

// unknownKeyHint explains a strict-decode rejection of an unknown key.
func unknownKeyHint(err error) string {
	if !strings.Contains(err.Error(), "unknown field") {
		return ""
	}
	return " (a persona file accepts only the keys in the persona schema; remove the key or fix its spelling)"
}

// validateAndReturnPersona validates a persona and returns it
func validateAndReturnPersona(persona *UserPersonaPack, filename string) (*UserPersonaPack, error) {
	// Validate required fields
	if persona.ID == "" {
		return nil, fmt.Errorf("persona ID is required in %s", filename)
	}

	// Require at least one prompt configuration method (in priority order):
	// 1. system_template (new, preferred)
	// 2. system_prompt (legacy, backwards compatible)
	// 3. prompt_activity (deprecated, scheduled for removal)
	if persona.SystemTemplate == "" && persona.SystemPrompt == "" && persona.PromptActivity == "" {
		return nil, fmt.Errorf("persona %s must specify system_template, system_prompt, or prompt_activity", persona.ID)
	}

	// Reject fragment configs at validation time so callers get a clear error
	// during config loading rather than a runtime error during prompt rendering.
	if len(persona.Fragments) > 0 {
		return nil, fmt.Errorf(
			"persona %s: fragment composition is not yet supported; "+
				"use system_template or system_prompt instead", persona.ID)
	}

	if err := validatePersonaGeneration(persona); err != nil {
		return nil, err
	}

	// Validate style properties
	if err := validatePersonaStyle(persona.Style); err != nil {
		return nil, fmt.Errorf("persona %s style validation failed: %w", persona.ID, err)
	}

	// Set defaults only if not specified (nil means "use default").
	// This correctly preserves an explicit temperature=0. The seed is left
	// unset: a persona sends a seed only when it declares one.
	if persona.Defaults.Temperature == nil {
		defaultTemp := DefaultPersonaTemperature
		persona.Defaults.Temperature = &defaultTemp
	}

	return persona, nil
}

// validatePersonaGeneration checks the fields that control turn generation
// (mode and defaults.max_tokens). File personas and inline persona_specs
// both go through it.
func validatePersonaGeneration(persona *UserPersonaPack) error {
	if persona.Mode != "" && persona.Mode != PersonaModeUser && persona.Mode != PersonaModeAdversarial {
		return fmt.Errorf("persona %s: invalid mode %q, must be one of: %s, %s",
			persona.ID, persona.Mode, PersonaModeUser, PersonaModeAdversarial)
	}
	if persona.Defaults.MaxTokens != nil && *persona.Defaults.MaxTokens <= 0 {
		return fmt.Errorf("persona %s: defaults.max_tokens must be positive, got %d",
			persona.ID, *persona.Defaults.MaxTokens)
	}
	if err := validatePersonaFacts(persona); err != nil {
		return err
	}
	return validatePersonaState(persona)
}

// validatePersonaStyle validates the persona style properties
func validatePersonaStyle(style PersonaStyle) error {
	// Validate verbosity
	validVerbosities := map[string]bool{"short": true, "medium": true, "long": true}
	if style.Verbosity != "" && !validVerbosities[style.Verbosity] {
		return fmt.Errorf("invalid verbosity '%s', must be one of: short, medium, long", style.Verbosity)
	}

	// Validate challenge_level
	validChallengeLevels := map[string]bool{"low": true, "medium": true, "high": true}
	if style.ChallengeLevel != "" && !validChallengeLevels[style.ChallengeLevel] {
		return fmt.Errorf("invalid challenge_level '%s', must be one of: low, medium, high", style.ChallengeLevel)
	}

	// Validate friction_tags (no specific validation needed, but could add length limits)
	if len(style.FrictionTags) > 10 {
		return fmt.Errorf("too many friction_tags (%d), maximum allowed is 10", len(style.FrictionTags))
	}

	return nil
}

// BuildSystemPrompt builds the system prompt using template system or falls back to legacy methods.
// Priority order:
// 1. system_template + fragments (new, preferred)
// 2. system_prompt (legacy, plain text)
// 3. prompt_activity (deprecated, will be removed)
//
// Callers that want TTS characterization markup (issue #1130) should use
// [UserPersonaPack.BuildSystemPromptWithRubric] instead.
func (p *UserPersonaPack) BuildSystemPrompt(region string, contextVars map[string]string) (string, error) {
	return p.BuildSystemPromptWithRubric(region, contextVars, "")
}

// BuildSystemPromptWithRubric builds the system prompt and optionally
// prepends a TTS characterization rubric so the LLM emits bracket-tagged
// expressive output the configured TTS provider can act on.
//
// Rubric selection (matches the build-path rules from issue #1130):
//   - p.Style.Expressive is false → providerRubric is ignored; result is
//     byte-identical to [UserPersonaPack.BuildSystemPrompt].
//   - p.Style.CharacterizationRubric is non-empty → it replaces
//     providerRubric verbatim.
//   - Otherwise → providerRubric is used as supplied (callers pass the
//     empty string when the resolved provider has no characterization
//     support, which makes this method a no-op).
//
// The rubric is prepended to the rendered system prompt, separated by a
// blank line. The base prompt body is unchanged.
func (p *UserPersonaPack) BuildSystemPromptWithRubric(
	region string, contextVars map[string]string, providerRubric string,
) (string, error) {
	body, err := p.buildSystemPromptBody(region, contextVars)
	if err != nil {
		return "", err
	}
	rubric := p.resolveRubric(providerRubric)
	if rubric == "" {
		return body, nil
	}
	return rubric + "\n\n" + body, nil
}

// resolveRubric picks the rubric to prepend per the precedence in
// [UserPersonaPack.BuildSystemPromptWithRubric]. Returns "" when no
// rubric should be injected.
func (p *UserPersonaPack) resolveRubric(providerRubric string) string {
	if !p.Style.Expressive {
		return ""
	}
	if p.Style.CharacterizationRubric != "" {
		return p.Style.CharacterizationRubric
	}
	return providerRubric
}

// buildSystemPromptBody renders the persona's base prompt (without any
// characterization rubric prefix). Shared by BuildSystemPrompt and
// BuildSystemPromptWithRubric.
func (p *UserPersonaPack) buildSystemPromptBody(region string, contextVars map[string]string) (string, error) {
	// NEW: Use template system if system_template is specified
	if p.SystemTemplate != "" || len(p.Fragments) > 0 {
		return p.buildTemplatedPrompt(region, contextVars)
	}

	// LEGACY: Fallback to plain system_prompt
	if p.SystemPrompt != "" {
		return p.SystemPrompt, nil
	}

	// REMOVED: prompt_activity system was deprecated and has been removed
	// Use system_template instead
	if p.PromptActivity != "" {
		return "", fmt.Errorf("prompt_activity is no longer supported for persona %s, use system_template instead", p.ID)
	}

	return "", fmt.Errorf("no system_template or system_prompt specified for persona %s", p.ID)
}

// buildTemplatedPrompt uses the new template system to build a persona system prompt.
// This method supports:
// - Fragment composition for reusable persona components
// - Variable substitution with {{variable}} syntax
// - Required and optional variables
// - Persona-specific variable injection (goals, constraints, style)
func (p *UserPersonaPack) buildTemplatedPrompt(region string, contextVars map[string]string) (string, error) {
	// Create template renderer
	renderer := template.NewRenderer()

	// Build variable map by merging (priority: context > optional_vars)
	vars := make(map[string]string)

	// 1. Start with optional variable defaults
	for k, v := range p.OptionalVars {
		vars[k] = v
	}

	// The state's starting values, so a template renders outside a run; the
	// run passes the current state as context variables.
	if p.HasState() {
		for k, v := range p.StateVars(p.InitialState()) {
			vars[k] = v
		}
	}

	// 2. Merge context variables (higher priority)
	for k, v := range contextVars {
		vars[k] = v
	}

	// 3. Add persona-specific variables (highest priority, always injected)
	vars["persona_goals"] = strings.Join(p.Goals, ", ")
	vars["persona_constraints"] = strings.Join(p.Constraints, ", ")
	vars["verbosity"] = p.Style.Verbosity
	vars["challenge_level"] = p.Style.ChallengeLevel
	vars["friction_tags"] = strings.Join(p.Style.FrictionTags, ", ")
	vars["region"] = region
	if len(p.Facts) > 0 {
		vars[PersonaVarFacts] = p.FactsText()
	}

	// Set defaults for persona-specific variables if empty
	const defaultVerbosity = "medium"
	if vars["verbosity"] == "" {
		vars["verbosity"] = defaultVerbosity
	}
	if vars["challenge_level"] == "" {
		vars["challenge_level"] = "medium"
	}
	if vars["friction_tags"] == "" {
		vars["friction_tags"] = "none"
	}
	if vars["persona_goals"] == "" {
		vars["persona_goals"] = "Interact naturally and helpfully"
	}
	if vars["persona_constraints"] == "" {
		vars["persona_constraints"] = "Be respectful and constructive"
	}

	// 4. Process fragments if configured
	templateText := p.SystemTemplate
	if len(p.Fragments) > 0 {
		// For personas, fragments are typically stored relative to the persona file
		// We'll use the YAML repository approach to load fragments from disk
		// Note: This still uses file I/O but through the repository pattern
		// which is acceptable for the config layer

		// Create a basic fragment loader for personas
		// The fragment resolver itself will be created with repository pattern
		// when the runtime layer needs it

		// For now, just validate that fragments are specified
		// The actual fragment loading will be handled when needed
		// This is a temporary approach - proper fragment loading through repository
		// should be implemented when persona system is refactored further
		// TODO: reject fragment configs at validation time (in ConfigValidator) so that
		// callers get a clear error during config loading rather than at render time.
		return "", fmt.Errorf("fragment loading for personas not yet fully implemented in config-first pattern for persona %s", p.ID)
	}

	// 5. Validate required variables
	if len(p.RequiredVars) > 0 {
		if err := renderer.ValidateRequiredVars(p.RequiredVars, vars); err != nil {
			return "", fmt.Errorf("persona %s validation failed: %w", p.ID, err)
		}
	}

	// 6. Render template with variables
	result, err := renderer.Render(templateText, vars)
	if err != nil {
		return "", fmt.Errorf("failed to render template for persona %s: %w", p.ID, err)
	}

	return result, nil
}
