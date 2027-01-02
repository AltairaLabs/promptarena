package turnexecutors

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"

	"github.com/AltairaLabs/PromptKit/runtime/v2/composition"
	"github.com/AltairaLabs/PromptKit/runtime/v2/packspec"
	"github.com/AltairaLabs/PromptKit/runtime/v2/pipeline/stage"
	"github.com/AltairaLabs/PromptKit/runtime/v2/prompt"
	"github.com/AltairaLabs/PromptKit/runtime/v2/providers"
	"github.com/AltairaLabs/PromptKit/runtime/v2/providers/mock"
	"github.com/AltairaLabs/PromptKit/runtime/v2/tools"
	"github.com/AltairaLabs/PromptKit/runtime/v2/types"
)

// stepReply is what the mock model answers every step with. The validators
// below block it.
const stepReply = "forbidden figures"

// taskPrompts serves one Config per task.
type taskPrompts map[string]*prompt.Config

func (p taskPrompts) LoadPrompt(task string) (*prompt.Config, error) {
	if cfg, ok := p[task]; ok {
		return cfg, nil
	}
	return nil, fmt.Errorf("no prompt %q", task)
}

func (p taskPrompts) LoadFragment(_, _, _ string) (*prompt.Fragment, error) { return nil, nil }
func (p taskPrompts) ListPrompts() ([]string, error)                        { return nil, nil }
func (p taskPrompts) SavePrompt(_ *prompt.Config) error                     { return nil }

func taskPrompt(task string, validators ...prompt.ValidatorConfig) *prompt.Config {
	return &prompt.Config{
		APIVersion: "promptkit.altairalabs.ai/v1alpha1",
		Kind:       "PromptConfig",
		Spec: prompt.Spec{
			TaskType: task, Version: "v1.0.0", SystemTemplate: "Do " + task + ".", Validators: validators,
		},
	}
}

func blockForbidden(message string) prompt.ValidatorConfig {
	return prompt.ValidatorConfig{
		Type: "banned_words", Params: map[string]any{"words": []any{"forbidden"}}, Message: message,
	}
}

func promptStep(id, task string) *composition.Step {
	return &composition.Step{
		ID: id, Kind: composition.KindPrompt, PromptTask: task,
		Input: &packspec.StepInput{String: "${input}"},
	}
}

// runStepValidators runs steps as a turn whose entry prompt is entryTask and
// returns what each step put out.
func runStepValidators(
	t *testing.T, prompts taskPrompts, entryTask string, steps ...*composition.Step,
) map[string]any {
	t.Helper()
	rec := stage.NewCompositionRecorder()
	req := &TurnRequest{
		Provider:            mock.NewProviderWithRepository("m", "m", false, mock.NewInMemoryMockRepository(stepReply)),
		Scenario:            &arenaconfig.Scenario{ID: "sc", TaskType: entryTask},
		TaskType:            entryTask,
		PromptRegistry:      prompt.NewRegistryWithRepository(prompts),
		BaseDir:             t.TempDir(),
		CompositionRecorder: rec,
		ActiveComposition:   &composition.Composition{Version: 1, Steps: steps},
	}
	pipe, err := NewPipelineExecutor(tools.NewRegistry(), nil).buildStagePipeline(req, map[string]string{})
	require.NoError(t, err)
	_, err = pipe.ExecuteSync(context.Background(),
		stage.StreamElement{Message: &types.Message{Role: "user", Content: "hi"}})
	require.NoError(t, err)
	out := map[string]any{}
	for _, s := range rec.Snapshot().Steps {
		var v any
		require.NoError(t, json.Unmarshal(s.Output, &v), "output of step %q", s.ID)
		out[s.ID] = v
	}
	return out
}

// A guardrail on the entry prompt judges only the step that runs that prompt.
// Before, it judged every step, and its message replaced an earlier step's
// output (#696).
func TestCompositionTurn_EntryPromptValidatorsRunOnItsOwnStepOnly(t *testing.T) {
	out := runStepValidators(t, taskPrompts{
		"work_out": taskPrompt("work_out"),
		"lay_out":  taskPrompt("lay_out", blockForbidden("document blocked")),
	}, "lay_out", promptStep("figures", "work_out"), promptStep("document", "lay_out"))

	assert.Equal(t, stepReply, out["figures"], "a step without validators keeps its output")
	assert.Equal(t, "document blocked", out["document"])
}

// Each step runs its own prompt's validators, a step nested in a parallel one
// included, whatever the entry prompt is.
func TestCompositionTurn_EachStepRunsItsOwnValidators(t *testing.T) {
	prompts := taskPrompts{
		"plain": taskPrompt("plain"),
		"left":  taskPrompt("left", blockForbidden("left blocked")),
		"right": taskPrompt("right", blockForbidden("right blocked")),
	}
	for _, entry := range []string{"", "plain"} {
		t.Run("entry="+entry, func(t *testing.T) {
			out := runStepValidators(t, prompts, entry,
				promptStep("alone", "left"),
				&composition.Step{
					ID: "both", Kind: composition.KindParallel,
					Branches: []*composition.Step{promptStep("a", "right"), promptStep("b", "plain")},
					Reduce:   &packspec.Reducer{Strategy: composition.ReduceAppend, Into: "both"},
				})

			assert.Equal(t, "left blocked", out["alone"])
			assert.Equal(t, "right blocked", out["a"])
			assert.Equal(t, stepReply, out["b"])
		})
	}
}

// A step validator of an unknown type fails the turn and names the step, as an
// entry prompt's does. A required variable that only the step supplies does not
// hide it.
func TestCompositionTurn_UnknownStepValidatorFailsTheTurn(t *testing.T) {
	for name, vars := range map[string][]prompt.VariableMetadata{
		"no variables":      nil,
		"required variable": {{Name: "amount", Type: "string", Required: true}},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := taskPrompt("work_out", prompt.ValidatorConfig{Type: "banned_word"})
			cfg.Spec.Variables = vars
			req := &TurnRequest{
				Provider:       mock.NewProvider("m", "m", false),
				Scenario:       &arenaconfig.Scenario{ID: "sc"},
				PromptRegistry: prompt.NewRegistryWithRepository(taskPrompts{"work_out": cfg}),
				BaseDir:        t.TempDir(),
				ActiveComposition: &composition.Composition{
					Version: 1, Steps: []*composition.Step{promptStep("figures", "work_out")},
				},
			}
			_, err := NewPipelineExecutor(tools.NewRegistry(), nil).buildStagePipeline(req, map[string]string{})
			require.ErrorContains(t, err, `composition step "figures"`)
			assert.ErrorContains(t, err, "banned_word")
		})
	}
}

// Each member of a team runs the validators of its own role's prompt.
func TestStepHookRegistries_RolesOfATeam(t *testing.T) {
	req := &TurnRequest{
		Provider: mock.NewProvider("m", "m", false),
		PromptRegistry: prompt.NewRegistryWithRepository(taskPrompts{
			"lead":   taskPrompt("lead"),
			"worker": taskPrompt("worker", blockForbidden("worker blocked")),
		}),
		ActiveComposition: &composition.Composition{Version: 1, Steps: []*composition.Step{{
			ID: "solve", Kind: composition.KindTeam, Roles: []string{"lead", "worker"},
		}}},
	}

	hooksOf, err := stepHookRegistries(req, nil)

	require.NoError(t, err)
	assert.Nil(t, hooksOf("lead"), "a role without validators runs the shared hooks")
	assert.NotSame(t, hooksOf("lead"), hooksOf("worker"), "worker has hooks of its own")
}

// Scripted members have to run one at a time, or the same script gives another
// run each time.
func TestCompositionLimits_ScriptedTeamsRunInOrder(t *testing.T) {
	scripted := mock.NewProvider("m", "m", false)
	live := &liveProvider{}
	e := NewPipelineExecutor(nil, nil)
	e.SetProviderBinding(keyBinding{"scripted": scripted, "live": live})
	sc := &arenaconfig.Scenario{ID: "sc", Limits: &arenaconfig.RunLimits{MaxRounds: 7, TeamConcurrency: 3}}
	solve := &composition.Step{ID: "solve", Kind: composition.KindTeam, Roles: []string{"lead", "worker"}}

	for name, tc := range map[string]struct {
		provider providers.Provider
		roles    map[string]string
		want     int
	}{
		"the scenario's provider is the mock":  {scripted, nil, 1},
		"the scenario's provider is a model":   {live, nil, 3},
		"every role names the mock":            {live, map[string]string{"lead": "scripted", "worker": "scripted"}, 1},
		"one role names the mock":              {live, map[string]string{"worker": "scripted"}, 3},
		"a role names a model beside the mock": {scripted, map[string]string{"worker": "live"}, 3},
	} {
		t.Run(name, func(t *testing.T) {
			got := e.compositionLimits(&TurnRequest{
				Provider: tc.provider, Scenario: sc, PromptProviders: tc.roles,
				ActiveComposition: &composition.Composition{Version: 1, Steps: []*composition.Step{solve}},
			})
			assert.Equal(t, tc.want, got.TeamConcurrency)
			assert.Equal(t, 7, got.MaxRounds)
		})
	}
}

// liveProvider is no mock.
type liveProvider struct{ providers.Provider }
