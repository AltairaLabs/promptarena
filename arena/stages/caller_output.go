package stages

import (
	"context"
	"maps"
	"time"
	"unicode/utf8"

	"github.com/AltairaLabs/promptarena/v2/arena/assertions/calleroutput"

	"github.com/AltairaLabs/PromptKit/runtime/v2/audio"
	"github.com/AltairaLabs/PromptKit/runtime/v2/pipeline/stage"
	"github.com/AltairaLabs/PromptKit/runtime/v2/types"
)

// Message metadata keys of a streamed reply a guardrail replaced.
const (
	// DeliveredCharsKey holds how many characters of the reply had reached the
	// caller by then. The text itself is not stored: it can be what the
	// guardrail is there to keep out of a report.
	DeliveredCharsKey = "delivered_chars"
	// DeliveredAudioKey holds how many milliseconds of the reply's audio had.
	DeliveredAudioKey = "delivered_audio_ms"
)

// CallerOutputStage records what the caller gets from a guarded reply: the
// text and audio streamed before a guardrail replaced it, and the guardrail
// messages that are played. It goes after the provider stage (and the cue stage,
// in a realtime session) and before the stages that check and save the reply.
// It writes to the run's calleroutput.Recorder, when ctx carries one, and
// passes every element on.
type CallerOutputStage struct {
	stage.BaseStage
}

// NewCallerOutputStage creates the stage.
func NewCallerOutputStage() *CallerOutputStage {
	return &CallerOutputStage{BaseStage: stage.NewBaseStage("caller_output", stage.StageTypeTransform)}
}

// Process passes elements on, recording as it goes.
func (s *CallerOutputStage) Process(
	ctx context.Context, input <-chan stage.StreamElement, output chan<- stage.StreamElement,
) error {
	defer close(output)
	w := callerOutputWatch{
		rec: calleroutput.FromContext(ctx), streamed: map[string]calleroutput.Delivered{}, replaced: map[string]calleroutput.Delivered{},
	}
	var fwd cancelForwarder
	for elem := range input {
		w.observe(&elem)
		fwd.forward(ctx, output, elem)
	}
	return ctx.Err()
}

// callerOutputWatch is one Process call's state. Output is kept by the ID of the
// message it is part of, which is empty in a realtime session: there it is
// part of the next reply.
type callerOutputWatch struct {
	rec      *calleroutput.Recorder
	streamed map[string]calleroutput.Delivered // the replies still streaming
	replaced map[string]calleroutput.Delivered // what had been streamed of the replaced ones
	cue      *stage.Cue                        // the cue being played
}

func (w *callerOutputWatch) observe(elem *stage.StreamElement) {
	if cue := elem.Meta.CueAudio; cue != nil && cue != w.cue {
		w.cue = cue // one pointer for a whole playback
		if cue.Kind == stage.CueGuardrailMessage && w.rec != nil {
			w.rec.Spoke(cue.Text, cue.Source)
		}
	}
	if elem.Audio != nil && elem.Meta.CueAudio == nil {
		d := w.streamed[elem.Meta.MessageID]
		d.Audio += audioLength(elem.Audio)
		w.streamed[elem.Meta.MessageID] = d
	}
	if elem.Text != nil {
		w.observeText(elem.Meta.MessageID, *elem.Text, elem.Meta.ReplacesText)
	}
	if elem.Message != nil && elem.Message.Role == roleAssistant && !elem.Meta.FromHistory {
		elem.Message = w.finish(elem.Message)
	}
}

func (w *callerOutputWatch) observeText(id, text string, replaces bool) {
	if !replaces {
		d := w.streamed[id]
		d.Text += text
		w.streamed[id] = d
		return
	}
	if _, already := w.replaced[id]; !already {
		w.replaced[id] = w.streamed[id]
	}
}

// audioLength is how long a plays, worked out from its PCM16 samples when it
// does not say.
func audioLength(a *stage.AudioData) time.Duration {
	if a.Duration > 0 {
		return a.Duration
	}
	return audio.PCM16Duration(len(a.Samples), a.SampleRate, max(a.Channels, 1))
}

// finish returns the completed reply msg, marked with what was delivered of it
// when a guardrail replaced it.
func (w *callerOutputWatch) finish(msg *types.Message) *types.Message {
	id := msg.ID()
	delivered, found := w.replaced[id]
	if !found {
		id = ""
		delivered, found = w.replaced[id]
	}
	delete(w.streamed, id)
	delete(w.replaced, id)
	if !found {
		return msg
	}
	marked := types.EnsureMessageID(*msg)
	marked.Meta = maps.Clone(marked.Meta)
	marked.Meta[DeliveredCharsKey] = utf8.RuneCountInString(delivered.Text)
	marked.Meta[DeliveredAudioKey] = delivered.Audio.Milliseconds()
	if w.rec != nil {
		w.rec.Replaced(marked.ID(), delivered)
	}
	return &marked
}
