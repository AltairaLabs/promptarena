package engine

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"
)

func newYear2030() *time.Time {
	now := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	return &now
}

func TestRunClock_PinnedMovesOnlyByAdvance(t *testing.T) {
	c := newRunClock(&arenaconfig.Config{}, &arenaconfig.Scenario{Now: newYear2030()})

	first := c.Now()
	time.Sleep(2 * time.Millisecond)
	assert.Equal(t, *newYear2030(), first)
	assert.Equal(t, first, c.Now())

	c.Advance(48 * time.Hour)
	assert.Equal(t, time.Date(2030, 1, 3, 0, 0, 0, 0, time.UTC), c.Now())
}

func TestRunClock_RealTimeKeepsRunning(t *testing.T) {
	c := newRunClock(nil, &arenaconfig.Scenario{})
	c.Advance(48 * time.Hour)

	first := c.Now()
	assert.WithinDuration(t, time.Now().Add(48*time.Hour), first, time.Second)
	time.Sleep(2 * time.Millisecond)
	assert.True(t, c.Now().After(first))
}

func TestBuildTurnRequest_FollowsTheClock(t *testing.T) {
	executor := NewDefaultConversationExecutor(nil, nil, nil, createTestPromptRegistry(t), nil)
	req := ConversationRequest{
		Config:   &arenaconfig.Config{},
		Scenario: &arenaconfig.Scenario{Now: newYear2030(), Variables: map[string]string{"current_year": "mine"}},
	}
	req.clock = newRunClock(req.Config, req.Scenario)

	before := executor.buildTurnRequest(req, arenaconfig.TurnDefinition{})
	req.clock.Advance(48 * time.Hour)
	after := executor.buildTurnRequest(req, arenaconfig.TurnDefinition{})

	assert.Equal(t, "2030-01-01", before.PromptVars["current_date"])
	assert.Equal(t, "2030-01-03", after.PromptVars["current_date"])
	assert.Equal(t, "mine", after.PromptVars["current_year"], "a variable the scenario sets wins")
	require.NotNil(t, after.Now)
	assert.Equal(t, time.Date(2030, 1, 3, 0, 0, 0, 0, time.UTC), after.Now())
}
