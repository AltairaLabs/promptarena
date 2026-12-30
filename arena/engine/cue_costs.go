package engine

import (
	"context"
	"sync"

	"github.com/AltairaLabs/PromptKit/runtime/v2/events"
	"github.com/AltairaLabs/PromptKit/runtime/v2/logger"
	"github.com/AltairaLabs/PromptKit/runtime/v2/statestore"
	"github.com/AltairaLabs/PromptKit/runtime/v2/types"
)

const (
	// cueCostMetaKey is the conversation metadata key holding what rendering
	// the conversation's spoken cues cost, so the run's stored total counts
	// it. Stored in the same map shape as self_play_cost.
	cueCostMetaKey = "cue_cost"
	// cueCapability labels cue cost in the report's cost breakdown.
	cueCapability = "cue"
	// cueCallSource is the source of the TTS call event the runtime publishes
	// for a rendered cue.
	cueCallSource = "cue"
)

// cueCostRecorder adds up what rendering a voice run's cues cost (the clips
// its guardrail messages are spoken from). A cue is in no message, so its call
// event is the only place its cost is reported. The recorder reads the event
// as it is published, since the bus may drop events.
type cueCostRecorder struct {
	mu   sync.Mutex
	cost *types.CostInfo
}

// bus returns next with the recorder in front of it. next may be nil.
func (r *cueCostRecorder) bus(next events.Bus) events.Bus {
	return &cueCostBus{next: next, costs: r}
}

// add counts event when it is a rendered cue's.
func (r *cueCostRecorder) add(event *events.Event) {
	data, ok := event.Data.(*events.TTSCallCompletedData)
	if !ok || data.Source != cueCallSource {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cost == nil {
		r.cost = &types.CostInfo{}
	}
	addCost(r.cost, &types.CostInfo{TotalCost: data.Cost, Quantities: data.Quantities})
}

// total returns the cost so far, nil when no cue was rendered.
func (r *cueCostRecorder) total() *types.CostInfo {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cost == nil {
		return nil
	}
	var c types.CostInfo
	addCost(&c, r.cost)
	return &c
}

// record adds the cost to the conversation's stored total, and to result when
// there is one.
func (r *cueCostRecorder) record(ctx context.Context, req *ConversationRequest, result *ConversationResult) {
	cost := r.total()
	if cost == nil {
		return
	}
	if result != nil {
		addCost(&result.Cost, cost)
	}
	if req.StateStoreConfig == nil {
		return
	}
	store, ok := req.StateStoreConfig.Store.(interface {
		statestore.Store
		statestore.BulkWriter
	})
	if !ok {
		return
	}
	// The run's context may have ended; what it cost is still recorded.
	ctx = context.WithoutCancel(ctx)
	state, err := store.Load(ctx, req.ConversationID)
	if err == nil {
		if state.Metadata == nil {
			state.Metadata = map[string]any{}
		}
		state.Metadata[cueCostMetaKey] = addCostToMeta(state.Metadata[cueCostMetaKey], cost, cueCapability)
		err = store.Save(ctx, state)
	}
	if err != nil {
		logger.Warn("the cost of the run's spoken cues was not recorded", "run_id", req.RunID, "error", err)
	}
}

// cueCostBus is an event bus with a cueCostRecorder in front of it.
type cueCostBus struct {
	next  events.Bus
	costs *cueCostRecorder
}

// Publish counts the event's cost, then passes the event on.
func (b *cueCostBus) Publish(event *events.Event) bool {
	b.costs.add(event)
	return b.next != nil && b.next.Publish(event)
}

// Subscribe subscribes to the bus behind this one.
func (b *cueCostBus) Subscribe(eventType events.EventType, listener events.Listener) func() {
	if b.next == nil {
		return func() {}
	}
	return b.next.Subscribe(eventType, listener)
}

// SubscribeAll subscribes to the bus behind this one.
func (b *cueCostBus) SubscribeAll(listener events.Listener) func() {
	if b.next == nil {
		return func() {}
	}
	return b.next.SubscribeAll(listener)
}

// Close does nothing: the run's bus is not the pipeline's to close.
func (*cueCostBus) Close() {}
