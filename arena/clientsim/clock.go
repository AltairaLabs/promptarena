package clientsim

import (
	"context"
	"sync"
	"time"

	"github.com/AltairaLabs/PromptKit/runtime/v2/tools"
)

// ownTimeoutSlack is how much of a tool's timeout may have gone by before the
// call reaches its executor.
const ownTimeoutSlack = 100 * time.Millisecond

// callClock runs a client tool call's timeout, and stops while the persona is
// answering a question the call led to: the timeout is for software, not for a
// person or a model.
type callClock struct {
	cancel context.CancelFunc
	stops  []func() bool

	mu     sync.Mutex
	timer  *time.Timer
	left   time.Duration
	since  time.Time
	paused bool
}

// newCallClock returns a context for a call of d, in place of ctx, whose
// deadline is the tool's timeout. It still ends when ctx is stopped by
// anything else, or turn is. When ctx's deadline is not the tool's own, but the
// run's, ctx is used as it is and the clock does nothing.
func newCallClock(ctx, turn context.Context, d *tools.ToolDescriptor) (context.Context, *callClock) {
	deadline, ok := ctx.Deadline()
	left, limit := time.Until(deadline), time.Duration(d.TimeoutMs)*time.Millisecond
	if !ok || d.TimeoutMs <= 0 || left > limit || left < limit-ownTimeoutSlack {
		return ctx, nil
	}
	call, cancel := context.WithCancel(context.WithoutCancel(ctx))
	c := &callClock{cancel: cancel, left: left, since: time.Now()}
	c.timer = time.AfterFunc(left, cancel)
	c.stops = append(c.stops, context.AfterFunc(ctx, func() {
		if time.Now().Before(deadline) {
			cancel() // not the timeout, so the run or its turn was stopped
		}
	}))
	if turn != nil {
		c.stops = append(c.stops, context.AfterFunc(turn, cancel))
	}
	return call, c
}

func (c *callClock) pause() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.paused && c.timer.Stop() {
		c.left -= time.Since(c.since)
		c.paused = true
	}
}

func (c *callClock) resume() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.paused {
		c.since, c.paused = time.Now(), false
		c.timer = time.AfterFunc(max(c.left, 0), c.cancel)
	}
}

// stop ends the call's context.
func (c *callClock) stop() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.timer.Stop()
	for _, stop := range c.stops {
		stop()
	}
	c.cancel()
}
