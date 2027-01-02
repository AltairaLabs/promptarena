package arenaconfig

import (
	"fmt"
	"slices"
	"time"

	"github.com/AltairaLabs/PromptKit/runtime/v2/composition"
	"github.com/AltairaLabs/PromptKit/runtime/v2/limits"
)

// RunLimits sets the numeric spend limits a scenario's runs execute under:
// tool rounds, retries and the workflow budget. They are operator settings, so
// they live in the scenario rather than in the pack. A field left at 0 uses
// the runtime default.
type RunLimits struct {
	// MaxRounds caps the tool-call rounds in one turn. 0 or unset uses the
	// runtime default, 50.
	MaxRounds int `json:"max_rounds,omitempty" yaml:"max_rounds,omitempty" jsonschema:"minimum=0"`
	// AgentStepMaxRounds caps the tool-call rounds in one composition agent
	// step. 0 or unset uses the runtime default, the value of max_rounds.
	AgentStepMaxRounds int `json:"agent_step_max_rounds,omitempty" yaml:"agent_step_max_rounds,omitempty" jsonschema:"minimum=0"` //nolint:lll
	// RetryAttempts caps the attempts for a composition step that declares
	// retry. 0 or unset uses the runtime default, 3.
	RetryAttempts int `json:"retry_attempts,omitempty" yaml:"retry_attempts,omitempty" jsonschema:"minimum=0"`
	// WorkflowMaxVisits caps the total state visits of a workflow run, across
	// all states.
	// 0 or unset uses the runtime default, 100.
	WorkflowMaxVisits int `json:"workflow_max_visits,omitempty" yaml:"workflow_max_visits,omitempty" jsonschema:"minimum=0"` //nolint:lll
	// WorkflowMaxToolCalls caps the tool calls across a whole workflow run.
	// 0 or unset sets no limit.
	WorkflowMaxToolCalls int `json:"workflow_max_tool_calls,omitempty" yaml:"workflow_max_tool_calls,omitempty" jsonschema:"minimum=0"` //nolint:lll
	// WorkflowMaxWallTimeSec caps the wall-clock seconds of a whole workflow
	// run. 0 or unset sets no limit.
	WorkflowMaxWallTimeSec int `json:"workflow_max_wall_time_sec,omitempty" yaml:"workflow_max_wall_time_sec,omitempty" jsonschema:"minimum=0"` //nolint:lll
	// TeamMembers caps the members one team can have in all, those that left
	// included. 0 or unset uses the runtime default, 10.
	TeamMembers int `json:"team_members,omitempty" yaml:"team_members,omitempty" jsonschema:"minimum=0"`
	// TeamConcurrency caps the members of one team that run at once. 0 or unset
	// uses the runtime default, 4. A team whose every role runs on a mock provider
	// always runs its members one at a time.
	TeamConcurrency int `json:"team_concurrency,omitempty" yaml:"team_concurrency,omitempty" jsonschema:"minimum=0"`
	// UsePackLimits lets the pack's deprecated tool_policy.max_rounds,
	// max_tool_calls_per_turn, termination.max_steps, retry.max_attempts and
	// workflow.engine.budget narrow these limits, as an operator can opt in to
	// in production.
	UsePackLimits bool `json:"use_pack_limits,omitempty" yaml:"use_pack_limits,omitempty"`
}

// RuntimeLimits returns the limits as the runtime's limits.Limits, which is how
// the runtime's tool loop, composition executor and workflow state machine take
// them. It is nil-safe: nil limits map to the zero value, which means every
// runtime default.
func (l *RunLimits) RuntimeLimits() limits.Limits {
	if l == nil {
		return limits.Limits{}
	}
	return limits.Limits{
		MaxRounds:            l.MaxRounds,
		AgentStepMaxRounds:   l.AgentStepMaxRounds,
		RetryAttempts:        l.RetryAttempts,
		WorkflowMaxVisits:    l.WorkflowMaxVisits,
		WorkflowMaxToolCalls: l.WorkflowMaxToolCalls,
		WorkflowMaxWallTime:  time.Duration(l.WorkflowMaxWallTimeSec) * time.Second,
		TeamMembers:          l.TeamMembers,
		TeamConcurrency:      l.TeamConcurrency,
		UsePackLimits:        l.UsePackLimits,
	}
}

// validate checks the limits against the scenario and the config it runs in.
// A nil cfg skips the checks that need the config.
func (l *RunLimits) validate(_ *Scenario, cfg *Config) error {
	if l == nil {
		return nil
	}
	fields := []struct {
		key      string
		value    int
		needs    string // "workflow", "compositions", "team step", or "" for none
		hasNeeds func(*Config) bool
	}{
		{"max_rounds", l.MaxRounds, "", nil},
		{"agent_step_max_rounds", l.AgentStepMaxRounds, "compositions", hasCompositions},
		{"retry_attempts", l.RetryAttempts, "compositions", hasCompositions},
		{"workflow_max_visits", l.WorkflowMaxVisits, "workflow", hasWorkflow},
		{"workflow_max_tool_calls", l.WorkflowMaxToolCalls, "workflow", hasWorkflow},
		{"workflow_max_wall_time_sec", l.WorkflowMaxWallTimeSec, "workflow", hasWorkflow},
		{"team_members", l.TeamMembers, "team step", hasTeam},
		{"team_concurrency", l.TeamConcurrency, "team step", hasTeam},
	}
	for _, f := range fields {
		if f.value < 0 {
			return fmt.Errorf("limits.%s must be >= 0", f.key)
		}
	}
	if cfg == nil {
		return nil
	}
	for _, f := range fields {
		if f.value > 0 && f.hasNeeds != nil && !f.hasNeeds(cfg) {
			return fmt.Errorf("limits.%s is set but the config has no %s", f.key, f.needs)
		}
	}
	return nil
}

func hasWorkflow(c *Config) bool     { return c.WorkflowSpec != nil }
func hasCompositions(c *Config) bool { return len(c.RunCompositions()) > 0 }

func hasTeam(c *Config) bool {
	return slices.ContainsFunc(CompositionSteps(c.RunCompositions()), func(s *composition.Step) bool {
		return s.Kind == composition.KindTeam
	})
}
