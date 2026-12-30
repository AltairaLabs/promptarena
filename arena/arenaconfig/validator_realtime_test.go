package arenaconfig

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/PromptKit/pkg/v2/config"
	"github.com/AltairaLabs/PromptKit/runtime/v2/prompt"
	"github.com/AltairaLabs/PromptKit/runtime/v2/workflow"
)

// realtimeConfig is a kit with one duplex scenario, one Gemini and one OpenAI
// provider, both in the default group.
func realtimeConfig() *Config {
	return &Config{
		LoadedProviders: map[string]*config.Provider{
			"live":     {ID: "live", Type: "gemini"},
			"realtime": {ID: "realtime", Type: "openai"},
		},
		LoadedScenarios: map[string]*Scenario{"call": {ID: "call", TaskType: "support", Duplex: &DuplexConfig{}}},
		LoadedTools:     []config.ToolData{toolData("refund_order"), toolData("lookup")},
		LoadedPromptConfigs: map[string]*PromptConfigData{
			"support": {Config: &prompt.Config{Spec: prompt.Spec{TaskType: "support", AllowedTools: []string{"lookup"}}}},
		},
	}
}

func twoStates() *workflow.Spec {
	return &workflow.Spec{Entry: "greet", States: map[string]*workflow.State{
		"greet": {PromptTask: "support", OnEvent: map[string]string{"Next": "close"}},
		"close": {PromptTask: "support"},
	}}
}

func realtimeErrors(cfg *Config) []string {
	v := NewConfigValidatorWithPath(cfg, "")
	v.validateRealtimeSessions()
	return v.GetErrors()
}

func TestValidateRealtime_MultiStateWorkflow(t *testing.T) {
	cfg := realtimeConfig()
	cfg.WorkflowSpec = twoStates()
	errs := realtimeErrors(cfg)
	require.Len(t, errs, 1)
	assert.Contains(t, errs[0], `scenario "call" runs a workflow with 2 states on provider "live"`)

	cfg.LoadedScenarios["call"].Providers = []string{"realtime"}
	assert.Empty(t, realtimeErrors(cfg), "OpenAI Realtime takes the new state's prompt and tools")

	cfg.LoadedScenarios["call"].Providers = nil
	cfg.LoadedScenarios["call"].Duplex = nil
	assert.Empty(t, realtimeErrors(cfg), "a text scenario has no live session")

	cfg = realtimeConfig()
	cfg.WorkflowSpec = twoStates()
	delete(cfg.WorkflowSpec.States, "close")
	assert.Empty(t, realtimeErrors(cfg), "one state never changes")
}

// A scenario is judged on the providers a run would give it.
func TestValidateRealtime_ProviderSelection(t *testing.T) {
	cfg := realtimeConfig()
	cfg.WorkflowSpec = twoStates()
	cfg.ProviderGroups = map[string]string{"live": "other", "realtime": "default"}
	assert.Empty(t, realtimeErrors(cfg), "live is not in the scenario's group")

	cfg.LoadedScenarios["call"].ProviderGroup = "other"
	assert.Len(t, realtimeErrors(cfg), 1)

	cfg.LoadedScenarios["call"].ProviderGroup = "nobody"
	assert.Len(t, realtimeErrors(cfg), 1, "an empty group falls back to every provider")

	cfg.LoadedScenarios["call"].RequiredCapabilities = []string{"video"}
	cfg.ProviderCapabilities = map[string][]string{"live": {"audio"}, "realtime": {"audio", "video"}}
	assert.Empty(t, realtimeErrors(cfg), "live lacks a required capability")
}

func TestValidateRealtime_OnDemandSkillThatGrantsATool(t *testing.T) {
	skill := func(allowed string, preload bool) *Config {
		cfg := realtimeConfig()
		cfg.LoadedSkillSources = []prompt.SkillSourceConfig{
			{Path: writeSkill(t, t.TempDir(), "refunds", allowed), Preload: &preload}}
		return cfg
	}
	errs := realtimeErrors(skill("[refund_order, lookup]", false))
	require.Len(t, errs, 1)
	assert.Contains(t, errs[0], `skill "refunds" grants refund_order when it is activated`)
	assert.Contains(t, errs[0], `provider "live"`)
	assert.Contains(t, errs[0], "preload: true")

	assert.Empty(t, realtimeErrors(skill("[refund_order]", true)), "a preloaded skill grants its tools before the session starts")
	assert.Empty(t, realtimeErrors(skill("[lookup]", false)), "the prompt already offers lookup")
	assert.Empty(t, realtimeErrors(skill("[]", false)), "a skill without tools changes no offer")
}

func TestValidate_RunsTheRealtimeRule(t *testing.T) {
	cfg := realtimeConfig()
	cfg.WorkflowSpec = twoStates()
	require.ErrorContains(t, NewConfigValidatorWithPath(cfg, "").Validate(), "runs a workflow with 2 states")
}
