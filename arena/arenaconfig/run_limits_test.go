package arenaconfig

import (
	"testing"
	"time"

	"github.com/AltairaLabs/PromptKit/runtime/v2/composition"
	"github.com/AltairaLabs/PromptKit/runtime/v2/limits"
	"github.com/AltairaLabs/PromptKit/runtime/v2/packspec"
	"github.com/AltairaLabs/PromptKit/runtime/v2/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestRunLimits_Validate(t *testing.T) {
	withWorkflow := &Config{WorkflowSpec: &workflow.Spec{}}
	withComps := &Config{CompositionSpecs: map[string]*composition.Composition{"c": {}}}
	// The team is in a foreach, in a pack.
	withTeam := &Config{LoadedCompositions: map[string]*composition.Composition{"c": {Steps: []*composition.Step{
		{ID: "each", Kind: composition.KindForeach, Step: &packspec.ForeachInnerStep{Kind: composition.KindTeam}},
	}}}}
	cases := []struct {
		name   string
		limits *RunLimits
		cfg    *Config
		errMsg string
	}{
		{"nil limits", nil, &Config{}, ""},
		{"empty limits", &RunLimits{}, &Config{}, ""},
		{"max_rounds needs nothing", &RunLimits{MaxRounds: 10, UsePackLimits: true}, &Config{}, ""},
		{"workflow keys with workflow", &RunLimits{WorkflowMaxVisits: 5, WorkflowMaxToolCalls: 5,
			WorkflowMaxWallTimeSec: 5}, withWorkflow, ""},
		{"composition keys with compositions", &RunLimits{AgentStepMaxRounds: 5, RetryAttempts: 2}, withComps, ""},
		{"composition keys with a pack's compositions", &RunLimits{AgentStepMaxRounds: 5}, withTeam, ""},
		{"team keys with a team", &RunLimits{TeamMembers: 5, TeamConcurrency: 2}, withTeam, ""},
		{"negative team_members", &RunLimits{TeamMembers: -1}, withTeam, "limits.team_members must be >= 0"},
		{"negative team_concurrency", &RunLimits{TeamConcurrency: -1}, withTeam, "limits.team_concurrency must be >= 0"},
		{"team_members without a team", &RunLimits{TeamMembers: 5}, withComps,
			"limits.team_members is set but the config has no team step"},
		{"team_concurrency without a team", &RunLimits{TeamConcurrency: 5}, &Config{},
			"limits.team_concurrency is set but the config has no team step"},
		{"negative max_rounds", &RunLimits{MaxRounds: -1}, &Config{}, "limits.max_rounds must be >= 0"},
		{"negative agent_step_max_rounds", &RunLimits{AgentStepMaxRounds: -1}, withComps,
			"limits.agent_step_max_rounds must be >= 0"},
		{"negative retry_attempts", &RunLimits{RetryAttempts: -1}, withComps, "limits.retry_attempts must be >= 0"},
		{"negative workflow_max_visits", &RunLimits{WorkflowMaxVisits: -1}, withWorkflow,
			"limits.workflow_max_visits must be >= 0"},
		{"negative workflow_max_tool_calls", &RunLimits{WorkflowMaxToolCalls: -1}, withWorkflow,
			"limits.workflow_max_tool_calls must be >= 0"},
		{"negative workflow_max_wall_time_sec", &RunLimits{WorkflowMaxWallTimeSec: -1}, withWorkflow,
			"limits.workflow_max_wall_time_sec must be >= 0"},
		{"workflow_max_visits without workflow", &RunLimits{WorkflowMaxVisits: 5}, &Config{},
			"limits.workflow_max_visits is set but the config has no workflow"},
		{"workflow_max_tool_calls without workflow", &RunLimits{WorkflowMaxToolCalls: 5}, &Config{},
			"limits.workflow_max_tool_calls is set but the config has no workflow"},
		{"workflow_max_wall_time_sec without workflow", &RunLimits{WorkflowMaxWallTimeSec: 5}, &Config{},
			"limits.workflow_max_wall_time_sec is set but the config has no workflow"},
		{"agent_step_max_rounds without compositions", &RunLimits{AgentStepMaxRounds: 5}, &Config{},
			"limits.agent_step_max_rounds is set but the config has no compositions"},
		{"retry_attempts without compositions", &RunLimits{RetryAttempts: 5}, withWorkflow,
			"limits.retry_attempts is set but the config has no compositions"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := c.limits.validate(&Scenario{ID: "s"}, c.cfg)
			if c.errMsg == "" {
				assert.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Equal(t, c.errMsg, err.Error())
		})
	}
}

func TestRunLimits_ValidatedByConfigValidator(t *testing.T) {
	cfg := &Config{LoadedScenarios: map[string]*Scenario{
		"s": {ID: "s", Limits: &RunLimits{WorkflowMaxVisits: 5}},
	}}
	err := NewConfigValidatorWithPath(cfg, "").Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "scenario s: limits.workflow_max_visits is set but the config has no workflow")
}

func TestScenario_ValidateRejectsNegativeLimits(t *testing.T) {
	s := &Scenario{ID: "s", Limits: &RunLimits{MaxRounds: -2}}
	assert.EqualError(t, s.Validate(), "scenario s: limits.max_rounds must be >= 0")
}

func TestScenario_LimitsYAML(t *testing.T) {
	src := `
id: s
limits:
  max_rounds: 7
  agent_step_max_rounds: 8
  retry_attempts: 2
  workflow_max_visits: 9
  workflow_max_tool_calls: 10
  workflow_max_wall_time_sec: 11
  team_members: 12
  team_concurrency: 3
  use_pack_limits: true
`
	var s Scenario
	require.NoError(t, yaml.Unmarshal([]byte(src), &s))
	require.NotNil(t, s.Limits)
	assert.Equal(t, RunLimits{
		MaxRounds: 7, AgentStepMaxRounds: 8, RetryAttempts: 2, WorkflowMaxVisits: 9,
		WorkflowMaxToolCalls: 10, WorkflowMaxWallTimeSec: 11, TeamMembers: 12, TeamConcurrency: 3, UsePackLimits: true,
	}, *s.Limits)
}

func TestRunLimits_RuntimeLimits(t *testing.T) {
	var nilLimits *RunLimits
	assert.Equal(t, limits.Limits{}, nilLimits.RuntimeLimits(), "nil limits mean every runtime default")

	full := &RunLimits{
		MaxRounds: 1, AgentStepMaxRounds: 2, RetryAttempts: 3, WorkflowMaxVisits: 4,
		WorkflowMaxToolCalls: 5, WorkflowMaxWallTimeSec: 6, TeamMembers: 7, TeamConcurrency: 8, UsePackLimits: true,
	}
	assert.Equal(t, limits.Limits{
		MaxRounds: 1, AgentStepMaxRounds: 2, RetryAttempts: 3, WorkflowMaxVisits: 4,
		WorkflowMaxToolCalls: 5, WorkflowMaxWallTime: 6 * time.Second, TeamMembers: 7, TeamConcurrency: 8, UsePackLimits: true,
	}, full.RuntimeLimits())
}
