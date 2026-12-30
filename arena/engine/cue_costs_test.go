package engine

import (
	"testing"

	"github.com/AltairaLabs/PromptKit/runtime/v2/events"
)

func ttsCall(source string, cost float64) *events.Event {
	return &events.Event{
		Type: events.EventTTSCallCompleted,
		Data: &events.TTSCallCompletedData{CapabilityCallData: events.CapabilityCallData{Source: source, Cost: cost}},
	}
}

// Other speech the run pays for is counted on its message, so only a cue's
// render counts here.
func TestCueCostRecorder_CountsOnlyCues(t *testing.T) {
	r := &cueCostRecorder{}
	bus := r.bus(nil)
	bus.Publish(ttsCall("selfplay", 5))
	if got := r.total(); got != nil {
		t.Fatalf("total with no cue = %+v, want nil", got)
	}
	bus.Publish(ttsCall(cueCallSource, 0.25))
	bus.Publish(ttsCall(cueCallSource, 0.5))
	if got := r.total(); got == nil || !closeTo(got.TotalCost, 0.75) {
		t.Fatalf("total = %+v, want 0.75", got)
	}
}

// The recorder's bus is the run's bus to everything else, and the pipeline
// can't close it.
func TestCueCostBus_PassesThrough(t *testing.T) {
	run := events.NewEventBus()
	bus := (&cueCostRecorder{}).bus(run)
	var typed, all int
	bus.Subscribe(events.EventTTSCallCompleted, func(*events.Event) { typed++ })
	bus.SubscribeAll(func(*events.Event) { all++ })
	bus.Close()
	if !bus.Publish(ttsCall("selfplay", 1)) {
		t.Error("the run's bus refused an event after the pipeline closed its own")
	}
	run.Close()
	if typed != 1 || all != 1 {
		t.Errorf("subscribers got %d typed and %d of all events, want 1 and 1", typed, all)
	}

	none := (&cueCostRecorder{}).bus(nil)
	none.Subscribe(events.EventTTSCallCompleted, func(*events.Event) {})()
	none.SubscribeAll(func(*events.Event) {})()
	if none.Publish(ttsCall(cueCallSource, 1)) {
		t.Error("an event was reported delivered with no bus behind the recorder")
	}
}
