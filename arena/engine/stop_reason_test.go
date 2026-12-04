package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"
	arenaassertions "github.com/AltairaLabs/promptarena/v2/arena/assertions"
	"github.com/AltairaLabs/promptarena/v2/arena/turnexecutors"

	"github.com/AltairaLabs/PromptKit/runtime/v2/limits"
	"github.com/AltairaLabs/PromptKit/runtime/v2/pipeline/stage"
	"github.com/AltairaLabs/PromptKit/runtime/v2/statestore"
	"github.com/AltairaLabs/PromptKit/runtime/v2/types"
	"github.com/AltairaLabs/PromptKit/runtime/v2/workflow"
)

func TestStopFor(t *testing.T) {
	tests := []struct {
		name       string
		err        error
		wantReason string
		wantLimit  string
	}{
		{"max rounds", fmt.Errorf("pipeline execution failed: %w", &stage.MaxRoundsError{Rounds: 2}), "budget_exhausted", "max_rounds"},
		{"workflow visits", fmt.Errorf("workflow: %w", &workflow.BudgetExhaustedError{Limit: workflow.BudgetLimitTotalVisits, Current: 5, Max: 5}), "budget_exhausted", "max_total_visits"},
		{"cost cap", fmt.Errorf("provider stage: %w", &limits.CostBudgetError{Spent: 2, Max: 1}), "budget_exhausted", "max_cost_usd"},
		{"pipeline execution timeout", fmt.Errorf("pipeline execution failed: %w", stage.ErrExecutionTimeout), "budget_exhausted", "max_execution_time"},
		{"caller deadline", context.DeadlineExceeded, "", ""},
		{"context canceled", context.Canceled, "", ""},
		{"eof", io.EOF, "", ""},
		{"nil", nil, "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reason, limit := stopFor(tt.err)
			assert.Equal(t, tt.wantReason, reason)
			assert.Equal(t, tt.wantLimit, limit)
		})
	}
}

func TestRunResult_StopLimitJSONRoundTrip(t *testing.T) {
	data, err := json.Marshal(RunResult{RunID: "r", StopReason: "budget_exhausted", StopLimit: "max_rounds"})
	require.NoError(t, err)
	assert.Contains(t, string(data), `"StopLimit":"max_rounds"`)

	var back RunResult
	require.NoError(t, json.Unmarshal(data, &back))
	assert.Equal(t, "budget_exhausted", back.StopReason)
	assert.Equal(t, "max_rounds", back.StopLimit)

	turn, err := json.Marshal(ConversationResult{StopReason: "budget_exhausted", StopLimit: "max_rounds"})
	require.NoError(t, err)
	assert.Contains(t, string(turn), `"stop_limit":"max_rounds"`)
}

func TestConversationExecutor_HandleTurnExecutionError_MaxRoundsSetsStopReason(t *testing.T) {
	ce := &DefaultConversationExecutor{}
	req := ConversationRequest{Scenario: &arenaconfig.Scenario{}}
	err := fmt.Errorf("pipeline execution failed: %w", &stage.MaxRoundsError{Rounds: 3})

	result := ce.handleTurnExecutionError(context.Background(), &req, err, 0, arenaconfig.TurnDefinition{Role: "user"})

	require.True(t, result.Failed)
	assert.Equal(t, StopReasonBudgetExhausted, result.StopReason)
	assert.Equal(t, "max_rounds", result.StopLimit)
}

// TestExecuteConversation_MaxRoundsStillEvaluatesConversationAssertions guards
// #332: a run whose tool loop hits max_rounds must still be scored. The
// conversation assertions run on the partial transcript and the result says
// why the run stopped.
func TestExecuteConversation_MaxRoundsStillEvaluatesConversationAssertions(t *testing.T) {
	// The tool loop persists each round before the cap ends the turn, so the
	// store holds a partial transcript when the error comes back.
	scriptedExecutor := &MockTurnExecutor{
		executeFunc: func(ctx context.Context, req turnexecutors.TurnRequest) error {
			appender := req.StateStoreConfig.Store.(statestore.MessageAppender)
			partial := []types.Message{
				{Role: "user", Content: "Build it"},
				{Role: "assistant", Content: "Working on it"},
			}
			if err := appender.AppendMessages(ctx, req.ConversationID, partial); err != nil {
				return err
			}
			return fmt.Errorf("pipeline execution failed: %w", &stage.MaxRoundsError{Rounds: 2})
		},
	}
	executor := NewDefaultConversationExecutor(scriptedExecutor, nil, nil, createTestPromptRegistry(t), nil)

	req := ConversationRequest{
		Region:           "us",
		ConversationID:   "capped-run",
		StateStoreConfig: &StateStoreConfig{Store: createTestStateStore(), UserID: "test-user"},
		Scenario: &arenaconfig.Scenario{
			ID:       "capped",
			TaskType: "support",
			Turns:    []arenaconfig.TurnDefinition{{Role: "user", Content: "Build it"}},
			ConversationAssertions: []arenaassertions.AssertionConfig{
				{Type: "content_not_includes", Params: map[string]interface{}{"patterns": []string{"forbidden"}}},
			},
		},
		Provider: &MockProvider{id: "test"},
		Config:   &arenaconfig.Config{},
	}

	result := executor.ExecuteConversation(context.Background(), req)

	require.True(t, result.Failed)
	assert.Equal(t, StopReasonBudgetExhausted, result.StopReason)
	assert.Equal(t, "max_rounds", result.StopLimit)
	assert.Len(t, result.ConversationAssertionResults, 1, "conversation assertions must still be evaluated")
}

func TestExecuteConversation_OtherErrorLeavesStopReasonEmpty(t *testing.T) {
	scriptedExecutor := &MockTurnExecutor{
		executeFunc: func(context.Context, turnexecutors.TurnRequest) error {
			return errors.New("executor failed")
		},
	}
	executor := NewDefaultConversationExecutor(scriptedExecutor, nil, nil, createTestPromptRegistry(t), nil)

	result := executor.ExecuteConversation(context.Background(), ConversationRequest{
		Scenario: &arenaconfig.Scenario{
			ID: "broken", TaskType: "support",
			Turns: []arenaconfig.TurnDefinition{{Role: "user", Content: "Hello"}},
		},
		Provider: &MockProvider{id: "test"},
		Config:   &arenaconfig.Config{},
	})

	require.True(t, result.Failed)
	assert.Empty(t, result.StopReason)
	assert.Empty(t, result.StopLimit)
}

// The deprecated StopReasonMaxRounds still names the round limit, now the
// StopLimit a budget_exhausted run reports.
func TestStopReasonMaxRounds_NamesTheRoundLimit(t *testing.T) {
	if StopReasonMaxRounds != "max_rounds" {
		t.Fatalf("StopReasonMaxRounds = %q, want max_rounds", StopReasonMaxRounds)
	}
}
