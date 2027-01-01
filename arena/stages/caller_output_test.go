package stages

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/promptarena/v2/arena/assertions/calleroutput"

	"github.com/AltairaLabs/PromptKit/runtime/v2/pipeline/stage"
	"github.com/AltairaLabs/PromptKit/runtime/v2/types"
)

func callerText(id, text string, replaces bool) stage.StreamElement {
	e := stage.StreamElement{Text: &text}
	e.Meta.MessageID, e.Meta.ReplacesText = id, replaces
	return e
}

func callerReply(id, content string) stage.StreamElement {
	m := &types.Message{Role: "assistant", Content: content}
	if id != "" {
		m.Meta = map[string]any{types.MetaMessageID: id}
	}
	return stage.StreamElement{Message: m}
}

func cueAudio(cue *stage.Cue) stage.StreamElement {
	e := stage.NewAudioElement(&stage.AudioData{Samples: []byte{1, 0}, SampleRate: 24000, Channels: 1})
	e.Meta.CueAudio = cue
	return e
}

func runCallerOutput(ctx context.Context, t *testing.T, elems ...stage.StreamElement) []stage.StreamElement {
	t.Helper()
	in := make(chan stage.StreamElement, len(elems))
	for _, e := range elems {
		in <- e
	}
	close(in)
	out := make(chan stage.StreamElement, len(elems))
	require.NoError(t, NewCallerOutputStage().Process(ctx, in, out))
	var got []stage.StreamElement
	for e := range out {
		got = append(got, e)
	}
	require.Len(t, got, len(elems))
	return got
}

func TestCallerOutputStage_ReplacedReplies(t *testing.T) {
	rec := &calleroutput.Recorder{}
	got := runCallerOutput(calleroutput.WithRecorder(context.Background(), rec), t,
		callerText("round-1", "Let me look. ", false),
		callerText("round-2", "It is ", false),
		callerText("round-2", "42.", false),
		callerText("round-2", "Blocked.", true),
		callerReply("round-1", "Let me look. "),
		callerReply("round-2", "Blocked."),
	)
	assert.Equal(t, map[string]calleroutput.Delivered{"round-2": {Text: "It is 42."}}, rec.Output().Replaced)
	assert.NotContains(t, got[4].Message.Meta, DeliveredCharsKey, "a reply no guardrail replaced is left alone")
	assert.Equal(t, 9, got[5].Message.Meta[DeliveredCharsKey])
}

// A realtime session's text names no message: it belongs to the next reply.
func TestCallerOutputStage_RealtimeReplies(t *testing.T) {
	rec := &calleroutput.Recorder{}
	got := runCallerOutput(calleroutput.WithRecorder(context.Background(), rec), t,
		callerText("", "Hello.", false),
		callerReply("", "Hello."),
		callerText("", "The code is 42", false),
		callerText("", "Blocked.", true),
		stage.StreamElement{Message: &types.Message{Role: "user", Content: "late transcript"}},
		callerReply("", "Blocked."),
	)
	assert.Empty(t, got[1].Message.ID())
	id := got[5].Message.ID()
	require.NotEmpty(t, id, "the reply is named, so that a check can find it")
	assert.Equal(t, map[string]calleroutput.Delivered{id: {Text: "The code is 42"}}, rec.Output().Replaced)
	assert.Equal(t, 14, got[5].Message.Meta[DeliveredCharsKey])
}

// A realtime provider speaks ahead of its transcript, so the caller can have
// heard a reply whose text a guardrail held.
func TestCallerOutputStage_SpokenReplies(t *testing.T) {
	speech := func() stage.StreamElement {
		return stage.NewAudioElement(&stage.AudioData{Samples: make([]byte, 24000), SampleRate: 24000, Channels: 1})
	}
	rec := &calleroutput.Recorder{}
	got := runCallerOutput(calleroutput.WithRecorder(context.Background(), rec), t,
		speech(), callerReply("", "Hello."),
		speech(), speech(), callerText("", "Blocked.", true),
		cueAudio(&stage.Cue{Kind: stage.CueGuardrailMessage, Text: "Blocked."}), callerReply("", "Blocked."),
	)
	assert.NotContains(t, got[1].Message.Meta, DeliveredAudioKey)
	assert.Equal(t, int64(1000), got[6].Message.Meta[DeliveredAudioKey], "neither the first reply's audio nor the cue's")
	assert.Equal(t, map[string]calleroutput.Delivered{got[6].Message.ID(): {Audio: time.Second}}, rec.Output().Replaced)
}

func TestCallerOutputStage_Cues(t *testing.T) {
	rec := &calleroutput.Recorder{}
	first := &stage.Cue{Kind: stage.CueGuardrailMessage, Text: "Blocked.", Source: stage.CueSourceTTS}
	again := &stage.Cue{Kind: stage.CueGuardrailMessage, Text: "Blocked.", Source: stage.CueSourceEarcon}
	runCallerOutput(calleroutput.WithRecorder(context.Background(), rec), t,
		cueAudio(first), cueAudio(first),
		cueAudio(&stage.Cue{Kind: stage.CueBackchannel, Text: "mm-hm"}),
		cueAudio(again),
	)
	assert.Equal(t, []calleroutput.Spoken{
		{Message: "Blocked.", Source: "tts"}, {Message: "Blocked.", Source: "earcon"},
	}, rec.Output().Spoken)
}

func TestCallerOutputStage_WithoutRecorderStillCounts(t *testing.T) {
	got := runCallerOutput(context.Background(), t, callerText("a", "ab", false), callerText("a", "No.", true), callerReply("a", "No."))
	assert.Equal(t, 2, got[2].Message.Meta[DeliveredCharsKey])
}
