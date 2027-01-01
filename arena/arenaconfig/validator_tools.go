package arenaconfig

import (
	"errors"
	"fmt"
	"maps"
	"slices"

	"gopkg.in/yaml.v3"

	"github.com/AltairaLabs/PromptKit/runtime/v2/composition"
	"github.com/AltairaLabs/PromptKit/runtime/v2/skills"
	"github.com/AltairaLabs/PromptKit/runtime/v2/tools"
)

// Assertion types whose tool list names tools the model must call.
var toolCallAssertionTypes = map[string]bool{
	"tools_called":         true,
	"tools_called_session": true,
}

// validateToolUsage warns about defined tools the model is never offered. Of
// the tools a config defines, a prompt offers the model only those in its
// allowed_tools, plus whatever an active skill grants. (Platform tools, such as
// workflow__transition, are offered by their feature and are never "defined".)
// A real model never calls a tool the config defines but no prompt or skill
// lists, and when a prompt offers no tools at all even a
// scripted mock call does not run, so a tools_called assertion fails with
// "got 0" — which reads like a mock problem rather than the missing
// allowed_tools entry it is.
//
// A composition needs no prompt to list its tools: a tool step calls its tool
// itself, and an agent step's model is offered the step's own tools.
func (v *ConfigValidator) validateToolUsage() {
	if len(v.config.LoadedPromptConfigs) == 0 {
		return // prompts come from a pack built elsewhere; nothing to compare
	}
	defined := v.getDefinedToolNames()
	if len(defined) == 0 {
		return
	}
	granted, known := v.getSkillGrantedToolNames()
	if !known {
		// A skill could not be read, so any tool might be granted at run
		// time. Saying a tool is unreachable would be a guess.
		return
	}
	if v.hasDuplexScenario() {
		// A duplex streaming session hands the model every registered tool,
		// whatever allowed_tools says, so no tool is unreachable.
		v.validateAssertedToolsOffered(defined, granted)
		return
	}
	allowed := v.getAllowedToolNames()
	inSteps := compositionToolNames(v.config.RunCompositions())

	orStep := ""
	if hasCompositions(v.config) {
		orStep = " and no composition step uses it"
	}
	check := ValidationCheck{Name: "Tools are offered by prompts", Passed: true}
	for _, name := range slices.Sorted(maps.Keys(defined)) {
		if allowed[name] || granted[name] || inSteps[name] {
			continue
		}
		issue := fmt.Sprintf(
			"tool %q is defined but no prompt lists it in allowed_tools%s, so the model is never offered it", name, orStep)
		check.Passed = false
		check.Warning = true
		check.Issues = append(check.Issues, issue)
		v.warns = append(v.warns, issue)
	}
	v.checks = append(v.checks, check)

	v.validateAssertedToolsOffered(defined, granted)
}

// compositionToolNames returns the tools that compositions' steps call or offer
// to their agents, exit gates' included.
func compositionToolNames(compositions map[string]*composition.Composition) map[string]bool {
	names := map[string]bool{}
	var add func(steps []*composition.Step)
	add = func(steps []*composition.Step) {
		for _, step := range steps {
			if step == nil {
				continue
			}
			if step.Tool != "" {
				names[step.Tool] = true
			}
			for _, name := range step.Tools {
				names[name] = true
			}
			if step.Termination != nil && step.Termination.Gate != nil {
				names[step.Termination.Gate.Tool] = true
			}
			add(composition.NestedSteps(step))
		}
	}
	for _, comp := range compositions {
		if comp != nil {
			add(comp.Steps)
		}
	}
	return names
}

// sdkOnlyToolMode is the tool mode PromptKit's registry accepts as built in
// but promptarena cannot execute: the runtime routes it to an executor named
// "local" (an in-process Go handler) that only the PromptKit SDK registers.
const sdkOnlyToolMode = "local"

// execToolMode is the subprocess tool mode. The PromptKit SDK registers its
// executor; promptarena does not, so the runtime's registry rejects such a
// tool at load with a generic "mode must be ..." error.
const execToolMode = "exec"

// CheckToolModeRunnable reports a tool promptarena loads but cannot execute. A
// mode: local tool passes the runtime's mode check, so without this it loaded
// cleanly and failed only when the model called it. packc does not apply it:
// the SDK runs such a tool from a compiled pack.
func CheckToolModeRunnable(t *tools.ToolDescriptor) error {
	if t == nil || t.Mode != sdkOnlyToolMode {
		return nil
	}
	return sdkOnlyModeError(t.Name, t.Mode)
}

// CheckToolFileModeRunnable reports a mode: exec tool file, before the
// runtime's registry rejects it with an error that does not say why. It
// returns nil for any other file, including one that does not parse.
func CheckToolFileModeRunnable(data []byte) error {
	var doc struct {
		Spec struct {
			Name string `yaml:"name"`
			Mode string `yaml:"mode"`
		} `yaml:"spec"`
	}
	if yaml.Unmarshal(data, &doc) != nil || doc.Spec.Mode != execToolMode {
		return nil
	}
	return sdkOnlyModeError(doc.Spec.Name, doc.Spec.Mode)
}

func sdkOnlyModeError(name, mode string) error {
	return fmt.Errorf("tool %s: mode %q is run by the PromptKit SDK only; promptarena has no %s executor "+
		"(use mock, live, mcp or client)", name, mode, mode)
}

// validateToolModes reports every defined tool promptarena cannot execute.
func (v *ConfigValidator) validateToolModes() {
	for _, t := range v.config.LoadedTools {
		if err := CheckToolFileModeRunnable(t.Data); err != nil {
			v.errors = append(v.errors, fmt.Errorf("%s: %w", t.FilePath, err))
			continue
		}
		reg := tools.NewRegistry()
		if reg.LoadToolFromBytes(t.FilePath, t.Data) != nil {
			continue // a tool that does not parse is reported by the load stage
		}
		for _, d := range reg.GetTools() {
			if err := CheckToolModeRunnable(d); err != nil {
				v.errors = append(v.errors, fmt.Errorf("%s: %w", t.FilePath, err))
			}
		}
	}
}

// validateAssertedToolsOffered warns when a scenario asserts that the model
// calls a tool its prompt does not offer. A mock can still pass such a
// scenario, because it executes whatever calls it scripts once the turn
// offers any tool at all; a real model cannot. Only tools the config defines
// are checked: capability, MCP and A2A tools are offered by other means.
func (v *ConfigValidator) validateAssertedToolsOffered(defined, granted map[string]bool) {
	for _, name := range slices.Sorted(maps.Keys(v.config.LoadedScenarios)) {
		scenario := v.config.LoadedScenarios[name]
		if scenario == nil || scenario.Duplex != nil {
			continue // a duplex session offers every registered tool
		}
		offered, prompts := v.toolsOfferedToScenario(scenario)
		if prompts == "" {
			continue // no prompt matches the task type; reported elsewhere
		}
		for _, a := range v.scenarioAssertions(scenario) {
			if !toolCallAssertionTypes[a.Type] {
				continue
			}
			for _, tool := range assertedToolNames(a.Params) {
				if !defined[tool] || offered[tool] || granted[tool] {
					continue
				}
				v.warns = append(v.warns, fmt.Sprintf(
					"scenario %q asserts %s on tool %q, which is not in the allowed_tools of %s; "+
						"a real model is never offered it, so only a mock scripting the call can satisfy the assertion",
					name, a.Type, tool, prompts))
			}
		}
	}
}

// toolsOfferedToScenario returns the tools the scenario's prompts list in
// allowed_tools, and those prompts described for a message ("" when none
// match). A workflow,
// composition or multi-agent config moves a conversation between prompts, so
// every prompt counts there; otherwise it is the prompts sharing the
// scenario's task_type.
func (v *ConfigValidator) toolsOfferedToScenario(scenario *Scenario) (map[string]bool, string) {
	if v.config.WorkflowSpec != nil || len(v.config.CompositionSpecs) > 0 || v.config.Agents != nil {
		return v.getAllowedToolNames(), "any prompt"
	}
	offered := make(map[string]bool)
	var ids []string
	for _, id := range slices.Sorted(maps.Keys(v.config.LoadedPromptConfigs)) {
		pc := v.config.LoadedPromptConfigs[id]
		if pc == nil || pc.Config == nil || promptTaskType(pc) != scenario.TaskType {
			continue
		}
		ids = append(ids, id)
		for _, tool := range promptAllowedTools(pc) {
			offered[tool] = true
		}
	}
	switch len(ids) {
	case 0:
		return offered, ""
	case 1:
		return offered, fmt.Sprintf("prompt %q (task_type %q)", ids[0], scenario.TaskType)
	default:
		return offered, fmt.Sprintf("any prompt with task_type %q", scenario.TaskType)
	}
}

func (v *ConfigValidator) hasDuplexScenario() bool {
	for _, s := range v.config.LoadedScenarios {
		if s != nil && s.Duplex != nil {
			return true
		}
	}
	return false
}

// getDefinedToolNames returns the names of the tools the config defines, as
// the runtime registers them.
func (v *ConfigValidator) getDefinedToolNames() map[string]bool {
	reg := tools.NewRegistry()
	for _, t := range v.config.LoadedTools {
		// A tool that does not parse is reported by the load stage.
		_ = reg.LoadToolFromBytes(t.FilePath, t.Data)
	}
	names := make(map[string]bool)
	for name := range reg.GetTools() {
		names[name] = true
	}
	return names
}

// getAllowedToolNames returns every tool any prompt lists in allowed_tools.
func (v *ConfigValidator) getAllowedToolNames() map[string]bool {
	allowed := make(map[string]bool)
	for _, pc := range v.config.LoadedPromptConfigs {
		for _, tool := range promptAllowedTools(pc) {
			allowed[tool] = true
		}
	}
	return allowed
}

// validateSkillAllowedTools reports, as errors, skill allowed-tools entries
// that can never be granted: patterns, and names the config doesn't define
// that aren't MCP tools. The runtime drops such a grant without a word, so the
// skill silently does less than it says. packc applies the same rule.
func (v *ConfigValidator) validateSkillAllowedTools() {
	if len(v.config.LoadedSkillSources) == 0 {
		return
	}
	check := ValidationCheck{Name: "Skill allowed-tools name defined tools", Passed: true}
	reg := skills.NewRegistry()
	if err := reg.Discover(v.config.SkillSources()); err != nil {
		// A skill the runtime refuses to load (a pattern in allowed-tools, a bad
		// SKILL.md) would fail the run, so it fails validation too.
		check.Passed = false
		check.Issues = append(check.Issues, err.Error())
		v.errors = append(v.errors, err)
		v.checks = append(v.checks, check)
		return
	}
	defined := v.getDefinedToolNames()
	skipBare := false
	for _, s := range v.config.MCPServers {
		if s.Source != "" {
			skipBare = true // its tools have bare names known only at run time
		}
	}

	for _, sk := range reg.List() {
		for _, issue := range SkillAllowedToolIssues(sk.Name, sk.AllowedTools, defined, skipBare) {
			check.Passed = false
			check.Issues = append(check.Issues, issue)
			v.errors = append(v.errors, errors.New(issue))
		}
	}
	v.checks = append(v.checks, check)
}

// getSkillGrantedToolNames returns the tools the config's skills may grant on
// activation. known is false when the skills could not be discovered.
func (v *ConfigValidator) getSkillGrantedToolNames() (granted map[string]bool, known bool) {
	granted = make(map[string]bool)
	if len(v.config.LoadedSkillSources) == 0 {
		return granted, true
	}
	reg := skills.NewRegistry()
	if err := reg.Discover(v.config.SkillSources()); err != nil {
		return nil, false
	}
	for _, sk := range reg.List() {
		for _, tool := range sk.AllowedTools {
			granted[tool] = true
		}
	}
	return granted, true
}

func promptAllowedTools(pc *PromptConfigData) []string {
	if pc == nil || pc.Config == nil {
		return nil
	}
	if cfg, ok := pc.Config.(interface{ GetAllowedTools() []string }); ok {
		return cfg.GetAllowedTools()
	}
	return nil
}

func promptTaskType(pc *PromptConfigData) string {
	if cfg, ok := pc.Config.(interface{ GetTaskType() string }); ok {
		return cfg.GetTaskType()
	}
	return pc.TaskType
}

// scenarioAssertions returns the assertions evaluated for the scenario: the
// arena-level global conversation assertions, its own, and its turns'.
func (v *ConfigValidator) scenarioAssertions(s *Scenario) []AssertionConfig {
	var all []AssertionConfig
	if v.config.Globals != nil {
		all = append(all, v.config.Globals.ConversationAssertions...)
	}
	all = append(all, s.ConversationAssertions...)
	for i := range s.Turns {
		all = append(all, s.Turns[i].Assertions...)
	}
	return all
}

// assertedToolNames reads the tool list a tools_called assertion checks:
// tool_names, or tools when tool_names is absent, as the handlers do.
func assertedToolNames(params map[string]interface{}) []string {
	names := stringList(params["tool_names"])
	if len(names) == 0 {
		names = stringList(params["tools"])
	}
	return names
}

func stringList(v interface{}) []string {
	switch list := v.(type) {
	case []string:
		return list
	case []interface{}:
		out := make([]string, 0, len(list))
		for _, item := range list {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}
