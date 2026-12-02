package turnexecutors

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestTurnPipelineConfig_ExecutionTimeout(t *testing.T) {
	e := NewPipelineExecutor(nil, nil)
	timeout := func(deadline time.Time) time.Duration {
		return e.turnPipelineConfig(&TurnRequest{RunDeadline: deadline}).ExecutionTimeout
	}

	assert.Equal(t, time.Duration(0), timeout(time.Time{}), "no run deadline leaves the default")
	assert.Equal(t, minExecutionTimeout, timeout(time.Now().Add(-time.Hour)), "a spent budget still gets a minimal timeout")
	got := timeout(time.Now().Add(time.Hour))
	assert.Greater(t, got, 59*time.Minute)
	assert.LessOrEqual(t, got, time.Hour)
}
