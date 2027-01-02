package arenaconfig

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/AltairaLabs/promptarena/v2/arena/mcpsource"

	"github.com/AltairaLabs/PromptKit/pkg/v2/config"
	"github.com/AltairaLabs/PromptKit/runtime/v2/workflow"
)

// ValidationCheck represents a single validation check result
type ValidationCheck struct {
	Name    string   // Name of the check (e.g., "Prompt configs exist")
	Passed  bool     // Whether the check passed
	Issues  []string // List of specific issues if failed
	Warning bool     // Whether this is a warning (not an error)
}

// ValidationResult contains structured validation results
type ValidationResult struct {
	Checks []ValidationCheck
}

// ConfigValidator validates configuration consistency and references
type ConfigValidator struct {
	config     *Config
	configPath string // path to the config file for resolving relative paths
	errors     []error
	warns      []string
	checks     []ValidationCheck // structured check results
}

// NewConfigValidatorWithPath creates a new configuration validator with a config file path
// for resolving relative file references
func NewConfigValidatorWithPath(cfg *Config, configPath string) *ConfigValidator {
	return &ConfigValidator{
		config:     cfg,
		configPath: configPath,
		errors:     make([]error, 0),
		warns:      make([]string, 0),
		checks:     make([]ValidationCheck, 0),
	}
}

// Validate performs comprehensive validation of the configuration
func (v *ConfigValidator) Validate() error {
	if err := v.config.ResolveDeprecatedFields(); err != nil {
		return err
	}
	v.validatePromptConfigs()
	v.validateProviders()
	v.validateTTSProviders()
	v.validateScenarios()
	v.validateEvals()
	v.validatePersonas()
	v.validateSelfPlay()
	v.validateJudges()
	v.validateJudgeDefaults()
	v.validateCrossReferences()
	v.validateToolUsage()
	v.validateDurable()
	v.validateRuntimeHooks()
	v.validateSkillAllowedTools()
	v.validateRealtimeSessions()
	v.validateToolModes()
	v.validateAllowedToolsResolve()
	v.validateMCPMounts()
	v.validateTaskTypeUsage()
	v.validateWorkflow()
	v.warns = append(v.warns, v.config.ignoredRuntimeFieldWarnings()...)
	if w := v.config.splitInferenceDefaultsWarning(); w != "" {
		v.warns = append(v.warns, w)
	}

	if len(v.errors) > 0 {
		return fmt.Errorf("configuration validation failed with %d errors: %v", len(v.errors), v.errors)
	}
	return nil
}

// GetWarnings returns all validation warnings
func (v *ConfigValidator) GetWarnings() []string {
	return v.warns
}

// GetErrors returns all validation errors as strings
func (v *ConfigValidator) GetErrors() []string {
	var errStrings []string
	for _, err := range v.errors {
		errStrings = append(errStrings, err.Error())
	}
	return errStrings
}

// validatePromptConfigs validates prompt configuration entries
func (v *ConfigValidator) validatePromptConfigs() {
	if len(v.config.PromptConfigs) == 0 {
		v.warns = append(v.warns, "no prompt configs defined")
		return
	}

	seen := make(map[string]bool)
	for i, pc := range v.config.PromptConfigs {
		// Validate ID is not empty
		if pc.ID == "" {
			v.errors = append(v.errors, fmt.Errorf("prompt config at index %d missing ID", i))
			continue
		}

		// Check for duplicates
		if seen[pc.ID] {
			v.errors = append(v.errors, fmt.Errorf("duplicate prompt config ID: %s", pc.ID))
		}
		seen[pc.ID] = true

		// Validate file exists if specified
		if pc.File != "" {
			// Resolve path relative to base config directory
			configDir := ResolveConfigDir(v.config, v.configPath)
			checkPath := pc.File
			if !filepath.IsAbs(checkPath) {
				checkPath = filepath.Join(configDir, checkPath)
			}
			if _, err := os.Stat(checkPath); os.IsNotExist(err) {
				v.errors = append(v.errors, fmt.Errorf("prompt config file not found: %s", pc.File))
			}
		} else {
			v.warns = append(v.warns, fmt.Sprintf("prompt config %s has no file specified", pc.ID))
		}
	}
}

// validateProviders validates provider configurations
func (v *ConfigValidator) validateProviders() {
	if len(v.config.Providers) == 0 {
		v.warns = append(v.warns, "no providers defined")
		return
	}

	seen := make(map[string]bool)
	for i, provider := range v.config.Providers {
		// Check for duplicate files
		if seen[provider.File] {
			v.warns = append(v.warns, fmt.Sprintf("duplicate provider file: %s", provider.File))
		}
		seen[provider.File] = true

		// Validate file exists - resolve relative to config path
		checkPath := provider.File
		if v.configPath != "" {
			checkPath = config.ResolveFilePath(v.configPath, provider.File)
		}
		if _, err := os.Stat(checkPath); os.IsNotExist(err) {
			v.errors = append(v.errors, fmt.Errorf("provider file not found: %s", provider.File))
		}

		// Default group if not set
		if provider.Group == "" {
			v.config.Providers[i].Group = "default"
		}
	}
}

// validateScenarios validates scenario file references
func (v *ConfigValidator) validateScenarios() {
	if len(v.config.Scenarios) == 0 && len(v.config.Evals) == 0 {
		v.warns = append(v.warns, "no scenarios or evals defined")
		return
	}

	seen := make(map[string]bool)
	for _, scenario := range v.config.Scenarios {
		// Check for duplicates
		if seen[scenario.File] {
			v.warns = append(v.warns, fmt.Sprintf("duplicate scenario file: %s", scenario.File))
		}
		seen[scenario.File] = true

		// Validate file exists - resolve relative to config path
		checkPath := scenario.File
		if v.configPath != "" {
			checkPath = config.ResolveFilePath(v.configPath, scenario.File)
		}
		if _, err := os.Stat(checkPath); os.IsNotExist(err) {
			v.errors = append(v.errors, fmt.Errorf("scenario file not found: %s", scenario.File))
		}
	}
}

// validateEvals validates eval file references
func (v *ConfigValidator) validateEvals() {
	if len(v.config.Evals) == 0 {
		return
	}

	seen := make(map[string]bool)
	for _, eval := range v.config.Evals {
		// Check for duplicates
		if seen[eval.File] {
			v.warns = append(v.warns, fmt.Sprintf("duplicate eval file: %s", eval.File))
		}
		seen[eval.File] = true

		// Validate file exists - resolve relative to config path
		checkPath := eval.File
		if v.configPath != "" {
			checkPath = config.ResolveFilePath(v.configPath, eval.File)
		}
		if _, err := os.Stat(checkPath); os.IsNotExist(err) {
			v.errors = append(v.errors, fmt.Errorf("eval file not found: %s", eval.File))
		}
	}
}

// validatePersonas validates persona configurations
func (v *ConfigValidator) validatePersonas() {
	if v.config.SelfPlay == nil || len(v.config.SelfPlay.Personas) == 0 {
		v.warns = append(v.warns, "no personas defined")
		return
	}

	seen := make(map[string]bool)
	for _, personaRef := range v.config.SelfPlay.Personas {
		// Check for duplicate files
		if seen[personaRef.File] {
			v.warns = append(v.warns, fmt.Sprintf("duplicate persona file: %s", personaRef.File))
		}
		seen[personaRef.File] = true

		// Validate file exists - resolve relative to config path
		checkPath := personaRef.File
		if v.configPath != "" {
			checkPath = config.ResolveFilePath(v.configPath, personaRef.File)
		}
		if _, err := os.Stat(checkPath); os.IsNotExist(err) {
			v.errors = append(v.errors, fmt.Errorf("persona file not found: %s", personaRef.File))
		}
	}
}

// validateSelfPlay validates self-play configuration
func (v *ConfigValidator) validateSelfPlay() {
	if v.config.SelfPlay == nil {
		return // Self-play is optional
	}

	if !v.config.SelfPlay.IsEnabled() {
		return // Disabled, no need to validate
	}

	// Validate roles
	if len(v.config.SelfPlay.Roles) == 0 {
		v.warns = append(v.warns, "self-play enabled but no roles defined")
		return
	}

	seen := make(map[string]bool)

	for _, role := range v.config.SelfPlay.Roles {
		// Check for duplicate role IDs
		if seen[role.ID] {
			v.errors = append(v.errors, fmt.Errorf("duplicate self-play role ID: %s", role.ID))
		}
		seen[role.ID] = true
		if role.ID == RoleExternal {
			v.errors = append(v.errors, fmt.Errorf(
				"self-play role ID %q is reserved for what happens while a composition waits", RoleExternal))
		}

		// Validate provider ID reference
		if role.Provider == "" {
			v.errors = append(v.errors, fmt.Errorf("self-play role %s missing provider", role.ID))
		}
		// Note: Provider existence validation happens in loadSelfPlayResources
		// after all providers are loaded
	}
}

// validateJudges validates judge configuration (names, provider references)
func (v *ConfigValidator) validateJudges() {
	if len(v.config.Judges) == 0 {
		return
	}

	seen := make(map[string]bool)
	for _, judge := range v.config.Judges {
		if judge.Name == "" {
			v.errors = append(v.errors, fmt.Errorf("judge entry missing name"))
		}
		if seen[judge.Name] {
			v.errors = append(v.errors, fmt.Errorf("duplicate judge name: %s", judge.Name))
		}
		seen[judge.Name] = true

		if judge.Provider == "" {
			v.errors = append(v.errors, fmt.Errorf("judge %s missing provider", judge.Name))
		}
		// Provider existence is enforced in loader via validateJudgeReferences after providers load
	}
}

// validateJudgeDefaults validates judge default settings (optional)
func (v *ConfigValidator) validateJudgeDefaults() {
	if v.config.JudgeDefaults == nil {
		return
	}
	// No required fields, but warn if prompt is empty when judge defaults are present
	if v.config.JudgeDefaults.Prompt == "" {
		v.warns = append(v.warns, "judge_defaults specified without a prompt")
	}
}

// validateCrossReferences validates references between components.
// It uses already-loaded scenarios from v.config.LoadedScenarios to avoid
// redundant file I/O.
func (v *ConfigValidator) validateCrossReferences() {
	taskTypes := v.getPromptTaskTypes()

	// Validate scenario task_type references using already-loaded scenarios.
	for id, scenario := range v.config.LoadedScenarios {
		if scenario == nil {
			continue
		}
		// Check task_type exists in loaded prompt configs
		if scenario.TaskType != "" && !taskTypes[scenario.TaskType] {
			err := fmt.Errorf("scenario %s references unknown task_type: %s",
				id, scenario.TaskType)
			v.errors = append(v.errors, err)
		}
		v.validateScenarioProviders(id, scenario)
		v.validateScenarioContext(id, scenario)
		v.validateTurnRoles(id, scenario)
		v.validateExternalUse(id, scenario)
		if err := scenario.Limits.validate(scenario, v.config); err != nil {
			v.errors = append(v.errors, fmt.Errorf("scenario %s: %w", id, err))
		}
		if err := scenario.validateSeedPosts(v.config); err != nil {
			v.errors = append(v.errors, fmt.Errorf("scenario %s: %w", id, err))
		}
	}
}

// validateScenarioContext warns about spec.context.variables. spec.context is
// free-form notes that a run never reads (only prompt-debug reads its
// user_context key), so values put under context.variables never reach the
// prompt template, though the name suggests they do (#446 item 4).
func (v *ConfigValidator) validateScenarioContext(id string, scenario *Scenario) {
	if _, ok := scenario.Context["variables"]; !ok {
		return
	}
	v.warns = append(v.warns, fmt.Sprintf(
		"scenario %s: spec.context.variables is not read by a run; set template values in spec.variables", id))
}

// validateScenarioProviders checks that every spec.providers id names a
// loaded provider. An unknown id used to pass validation and fail the run
// with "provider not found" (#446 item 3).
func (v *ConfigValidator) validateScenarioProviders(id string, scenario *Scenario) {
	for _, providerID := range scenario.Providers {
		if _, ok := v.config.LoadedProviders[providerID]; ok {
			continue
		}
		v.errors = append(v.errors, fmt.Errorf(
			"scenario %s: spec.providers names unknown provider %q (known: %s)",
			id, providerID, strings.Join(v.loadedProviderIDs(), ", ")))
	}
}

// loadedProviderIDs returns the loaded provider ids, sorted.
func (v *ConfigValidator) loadedProviderIDs() []string {
	ids := make([]string, 0, len(v.config.LoadedProviders))
	for providerID := range v.config.LoadedProviders {
		ids = append(ids, providerID)
	}
	sort.Strings(ids)
	return ids
}

// validateTurnRoles checks that each turn's role is one the executors run:
// "user", "external", or the ID of a self-play role when self-play is enabled. Anything
// else, "assistant" included, used to pass validation and then fail the run
// with "unsupported role" (#428). The assistant's side of a turn is the
// provider's reply; a scenario does not script it.
func (v *ConfigValidator) validateTurnRoles(id string, scenario *Scenario) {
	selfPlayRoles := make(map[string]bool)
	if sp := v.config.SelfPlay; sp != nil && sp.IsEnabled() {
		for _, role := range sp.Roles {
			selfPlayRoles[role.ID] = true
		}
	}
	for i := range scenario.Turns {
		role := scenario.Turns[i].Role
		if role == "user" || role == RoleExternal || selfPlayRoles[role] {
			continue
		}
		v.errors = append(v.errors, fmt.Errorf(
			"scenario %s: turns[%d].role %q is not \"user\", \"external\" or a self-play role ID (spec.self_play.roles)",
			id, i, role))
	}
}

// validateWorkflow runs the shared PromptKit workflow validator over the
// config's workflow, so the rules the runtime enforces — including RFC 0014's
// `control` (an unrecognized value is an error; `control: agent` on a
// terminal state, or an agent-controlled cycle with nothing to yield, is a
// warning) — reach authors at validate time rather than at run time (#175).
//
// prompt_task references resolve against the loaded prompt configs' task
// types, which is what the engine binds workflow states to.
func (v *ConfigValidator) validateWorkflow() {
	spec := v.config.WorkflowSpec
	if spec == nil {
		return
	}
	taskTypes := v.getPromptTaskTypes()
	promptKeys := make([]string, 0, len(taskTypes))
	for k := range taskTypes {
		promptKeys = append(promptKeys, k)
	}
	result := workflow.Validate(spec, promptKeys)
	for _, e := range result.Errors {
		v.errors = append(v.errors, fmt.Errorf("%s", e))
	}
	v.warns = append(v.warns, result.Warnings...)
}

// Helper methods to build ID sets

// getPromptTaskTypes returns all task_types from loaded prompt configs
func (v *ConfigValidator) getPromptTaskTypes() map[string]bool {
	taskTypes := make(map[string]bool)
	for _, pcData := range v.config.LoadedPromptConfigs {
		if pcData != nil && pcData.TaskType != "" {
			taskTypes[pcData.TaskType] = true
		}
	}
	return taskTypes
}

// validateAllowedToolsResolve warns when a prompt's allowed_tools entry cannot
// resolve to a real tool. This is the class of mistake that passes in Arena
// (where MCP tools are currently auto-surfaced regardless of allowed_tools) but
// yields an agent with no tools once the pack is compiled and deployed, where
// only allowed_tools are honored. Two cases are flagged:
//
//	A. `mcp__<server>__<tool>` that names a server not present in mcp_servers.
//	B. a bare (un-namespaced) name in a config whose only tool source is a
//	   static MCP server — those tools register as `mcp__<server>__<tool>`, so a
//	   bare name silently resolves to nothing.
//
// Capability tools (memory__/workflow__/image__/video__/a2a__/skill__) are
// namespaced but system-managed, so they never trip case B, and case A only
// looks at the `mcp` namespace — both are intentionally left alone.
func (v *ConfigValidator) validateAllowedToolsResolve() {
	configuredMCP := make(map[string]bool)
	staticMCP := make([]string, 0)
	sourceBacked := false
	for _, s := range v.config.MCPServers {
		if s.Name == "" {
			continue
		}
		configuredMCP[s.Name] = true
		if s.Source != "" {
			sourceBacked = true
		} else {
			staticMCP = append(staticMCP, s.Name)
		}
	}

	// A bare name is only unambiguously a mis-namespaced MCP tool when the
	// config has no local tool files (which legitimately use bare names) and no
	// source-backed server (whose tools are also bare).
	bareLikelyMCP := len(v.config.LoadedTools) == 0 && !sourceBacked && len(staticMCP) > 0

	for id, pc := range v.config.LoadedPromptConfigs {
		if pc == nil || pc.Config == nil {
			continue
		}
		promptCfg, ok := pc.Config.(interface{ GetAllowedTools() []string })
		if !ok {
			continue
		}
		for _, tool := range promptCfg.GetAllowedTools() {
			if strings.Contains(tool, "__") {
				parts := strings.SplitN(tool, "__", 3)
				if parts[0] == "mcp" {
					server := ""
					if len(parts) >= 2 {
						server = parts[1]
					}
					if !configuredMCP[server] {
						v.warns = append(v.warns, fmt.Sprintf(
							"prompt %q allowed_tools references MCP server %q which is not configured in mcp_servers; tool %q will not resolve when deployed",
							id, server, tool))
					}
				}
				continue
			}
			if bareLikelyMCP {
				v.warns = append(v.warns, fmt.Sprintf(
					"prompt %q allowed_tools entry %q is not namespaced; MCP tools from server %q must be referenced as \"mcp__%s__%s\" — a bare name resolves to nothing once compiled and deployed",
					id, tool, staticMCP[0], staticMCP[0], tool))
			}
		}
	}
}

// validateTaskTypeUsage checks task_type connections between prompts and scenarios
func (v *ConfigValidator) validateTaskTypeUsage() {
	taskTypeToPrompts := v.getTaskTypeToPromptMapping()
	usedTaskTypes := v.getUsedTaskTypes()

	v.checkDuplicateTaskTypes(taskTypeToPrompts)
	v.checkUnusedTaskTypes(taskTypeToPrompts, usedTaskTypes)
	v.checkMissingTaskTypes(taskTypeToPrompts, usedTaskTypes)
}

// getTaskTypeToPromptMapping returns a map of task types to prompt IDs
func (v *ConfigValidator) getTaskTypeToPromptMapping() map[string][]string {
	taskTypeToPrompts := make(map[string][]string)
	for id, pc := range v.config.LoadedPromptConfigs {
		if pc != nil && pc.Config != nil {
			if promptCfg, ok := pc.Config.(interface{ GetTaskType() string }); ok {
				taskType := promptCfg.GetTaskType()
				if taskType != "" {
					taskTypeToPrompts[taskType] = append(taskTypeToPrompts[taskType], id)
				}
			}
		}
	}
	return taskTypeToPrompts
}

// getUsedTaskTypes returns task types referenced by scenarios
func (v *ConfigValidator) getUsedTaskTypes() map[string]bool {
	usedTaskTypes := make(map[string]bool)
	for _, scenario := range v.config.LoadedScenarios {
		if scenario != nil && scenario.TaskType != "" {
			usedTaskTypes[scenario.TaskType] = true
		}
	}
	return usedTaskTypes
}

// checkDuplicateTaskTypes checks for multiple prompts with the same task type
func (v *ConfigValidator) checkDuplicateTaskTypes(taskTypeToPrompts map[string][]string) {
	check := ValidationCheck{
		Name:   "Unique task types per prompt",
		Passed: true,
	}
	for taskType, prompts := range taskTypeToPrompts {
		if len(prompts) > 1 {
			check.Passed = false
			issue := fmt.Sprintf("task_type '%s' is defined by multiple prompts: %v", taskType, prompts)
			check.Issues = append(check.Issues, issue)
		}
	}
	v.checks = append(v.checks, check)
}

// checkUnusedTaskTypes checks for prompt task types not used in any scenario
func (v *ConfigValidator) checkUnusedTaskTypes(taskTypeToPrompts map[string][]string, usedTaskTypes map[string]bool) {
	check := ValidationCheck{
		Name:    "Prompt task types used in scenarios",
		Passed:  true,
		Warning: true,
	}
	for taskType, prompts := range taskTypeToPrompts {
		if !usedTaskTypes[taskType] {
			check.Passed = false
			issue := fmt.Sprintf("task_type '%s' (from %v) is not used by any scenario", taskType, prompts)
			check.Issues = append(check.Issues, issue)
		}
	}
	if len(check.Issues) > 0 {
		v.checks = append(v.checks, check)
	}
}

// checkMissingTaskTypes checks for scenarios referencing non-existent task types
func (v *ConfigValidator) checkMissingTaskTypes(taskTypeToPrompts map[string][]string, usedTaskTypes map[string]bool) {
	check := ValidationCheck{
		Name:   "Scenario task types exist",
		Passed: true,
	}
	for taskType := range usedTaskTypes {
		if _, exists := taskTypeToPrompts[taskType]; !exists {
			check.Passed = false
			issue := fmt.Sprintf("scenario references task_type '%s' which has no matching prompt", taskType)
			check.Issues = append(check.Issues, issue)
		}
	}
	v.checks = append(v.checks, check)
}

// GetChecks returns the structured validation checks
func (v *ConfigValidator) GetChecks() []ValidationCheck {
	return v.checks
}

// validateMCPMounts runs each source-backed server's source_args.mounts
// through the resolver the engine uses at open, so a mount that would fail a
// run, or a relative path that used to mount an empty Docker volume, fails
// validate instead. A source with {{scenario.*}} in it is checked once per
// loaded scenario, with that scenario's variables.
func (v *ConfigValidator) validateMCPMounts() {
	base := v.config.ConfigDir
	if base == "" && v.configPath != "" {
		base = filepath.Dir(v.configPath)
	}
	if abs, err := filepath.Abs(base); err == nil {
		base = abs
	}
	for i := range v.config.MCPServers {
		s := &v.config.MCPServers[i]
		v.validateMounts(fmt.Sprintf("mcp server %q", s.Name), s, base, v.config.LoadedScenarios)
	}
	for i := range v.config.Clients {
		c := v.config.Clients[i]
		c.Scope = string(mcpsource.ScopeSession)
		users := map[string]*Scenario{}
		for id, s := range v.config.LoadedScenarios {
			if s != nil && s.Client != nil && s.Client.Use == c.Name {
				users[id] = s
			}
		}
		v.validateMounts(fmt.Sprintf("client %q", c.Name), &c, base, users)
	}
}

// validateMounts checks one server's mounts, with the variables of each of the
// scenarios it runs in when they use any. what names it in errors.
func (v *ConfigValidator) validateMounts(
	what string, s *config.MCPServerConfig, base string, scenarios map[string]*Scenario,
) {
	raw, ok := s.SourceArgs["mounts"]
	if s.Source == "" || !ok {
		return
	}
	if !strings.Contains(fmt.Sprint(raw), "{{scenario.") {
		if _, err := mcpsource.ResolveMounts(raw, base, s.Scope); err != nil {
			v.errors = append(v.errors, fmt.Errorf("%s: %w", what, err))
		}
		return
	}
	for _, id := range sortedScenarioIDs(scenarios) {
		expanded := mcpsource.ExpandArgs(map[string]any{"mounts": raw}, scenarios[id].Variables)
		if _, err := mcpsource.ResolveMounts(expanded["mounts"], base, s.Scope); err != nil {
			v.errors = append(v.errors, fmt.Errorf("scenario %s: %s: %w", id, what, err))
		}
	}
}

func sortedScenarioIDs(scenarios map[string]*Scenario) []string {
	ids := make([]string, 0, len(scenarios))
	for id, sc := range scenarios {
		if sc != nil {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids
}
