package engine

import (
	"sync"
	"time"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"
)

// runClock is a run's clock: what its prompts read as the date, and what the
// timeouts of its composition's steps run out by. An external turn moves it.
type runClock struct {
	// pinned is the time it stands still at, nil for the wall clock.
	pinned *time.Time

	mu    sync.Mutex
	moved time.Duration
}

func newRunClock(cfg *arenaconfig.Config, scenario *arenaconfig.Scenario) *runClock {
	return &runClock{pinned: fixedNow(cfg, scenario)}
}

// Now reads the clock.
func (c *runClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.pinned != nil {
		return c.pinned.Add(c.moved)
	}
	return time.Now().Add(c.moved)
}

// Advance moves the clock forward.
func (c *runClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.moved += d
}
