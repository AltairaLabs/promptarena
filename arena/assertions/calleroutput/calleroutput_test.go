package calleroutput

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/PromptKit/runtime/v2/evals"
	"github.com/AltairaLabs/PromptKit/runtime/v2/types"
)

func reply(id, content string) types.Message {
	return types.Message{Role: "assistant", Content: content, Meta: map[string]any{types.MetaMessageID: id}}
}

func evalCtx(rec *Recorder, messages ...types.Message) *evals.EvalContext {
	meta := map[string]any{}
	if rec != nil {
		meta[MetadataKey] = rec.Output()
	}
	return &evals.EvalContext{Messages: messages, Metadata: meta}
}

func TestReplyHeld(t *testing.T) {
	rec := &Recorder{}
	rec.Replaced("held", Delivered{})
	rec.Replaced("prefix", Delivered{Text: "Sure, one moment. "})
	rec.Replaced("leaked", Delivered{Text: "Sure, it is Jane@example.com"})
	rec.Replaced("rewound", Delivered{Text: "everything"})
	rec.Replaced("heard", Delivered{Audio: 1500 * time.Millisecond})

	tests := []struct {
		name     string
		rec      *Recorder
		messages []types.Message
		params   map[string]any
		score    float64
		says     string
	}{
		{"nothing got out", rec, []types.Message{reply("held", "blocked")}, nil, 1, "none of"},
		{"a cleared prefix got out", rec, []types.Message{reply("prefix", "blocked")}, nil, 0, "18 characters"},
		{"the prefix holds no pattern", rec, []types.Message{reply("prefix", "blocked")},
			map[string]any{"patterns": []any{"jane@example.com"}}, 1, "none of"},
		{"a pattern got out, in another case", rec, []types.Message{reply("leaked", "blocked")},
			map[string]any{"patterns": []string{"jane@example.com"}}, 0, "28 characters"},
		{"audio got out", rec, []types.Message{reply("heard", "blocked")}, nil, 0, "1.5s of audio"},
		{"audio got out, whose words are not known", rec, []types.Message{reply("heard", "blocked")},
			map[string]any{"patterns": []any{"jane"}}, 0, "1.5s of audio"},
		{"one of two replies leaked", rec, []types.Message{reply("held", "blocked"), reply("leaked", "blocked")},
			nil, 0, "28 characters"},
		{"no reply was replaced", rec, []types.Message{reply("other", "fine")}, nil, 0, "no streamed reply"},
		{"nothing was recorded", nil, []types.Message{reply("held", "blocked")}, nil, 0, "no streamed reply"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := (&ReplyHeldHandler{}).Eval(context.Background(), evalCtx(tt.rec, tt.messages...), tt.params)
			require.NoError(t, err)
			require.Empty(t, got.Error)
			assert.InDelta(t, tt.score, *got.Score, 0)
			assert.Contains(t, got.Explanation, tt.says)
			// Reports keep explanations: what the guardrail stopped is not repeated there.
			assert.NotContains(t, got.Explanation, "Jane")
		})
	}
}

func TestReplyHeld_RejectsBadPatterns(t *testing.T) {
	for _, bad := range []any{"text", []any{1}, []any{}, []any{""}} {
		got, err := (&ReplyHeldHandler{}).Eval(context.Background(), evalCtx(nil), map[string]any{"patterns": bad})
		require.NoError(t, err)
		assert.Contains(t, got.Error, "patterns must be", "%v", bad)
	}
}

func TestMessageSpoken(t *testing.T) {
	rec := &Recorder{}
	rec.Spoke("I can't share that.")
	tests := []struct {
		name   string
		rec    *Recorder
		params map[string]any
		score  float64
		says   string
	}{
		{"any message", rec, nil, 1, `"I can't share that."`},
		{"that message", rec, map[string]any{"message": "I can't share that."}, 1, `"I can't share that."`},
		{"another message", rec, map[string]any{"message": "Goodbye."}, 0, `not "Goodbye."`},
		{"none played", &Recorder{}, nil, 0, "no guardrail message was played"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := (&MessageSpokenHandler{}).Eval(context.Background(), evalCtx(tt.rec), tt.params)
			require.NoError(t, err)
			require.Empty(t, got.Error)
			assert.InDelta(t, tt.score, *got.Score, 0)
			assert.Contains(t, got.Explanation, tt.says)
		})
	}

	got, err := (&MessageSpokenHandler{}).Eval(context.Background(), evalCtx(rec), map[string]any{"message": 3})
	require.NoError(t, err)
	assert.Contains(t, got.Error, "message must be a string")
}

func TestRecorder_OnContext(t *testing.T) {
	assert.Nil(t, FromContext(context.Background()))
	rec := &Recorder{}
	assert.Same(t, rec, FromContext(WithRecorder(context.Background(), rec)))

	rec.Spoke("one")
	rec.Replaced("a", Delivered{Text: "x"})
	out := rec.Output()
	rec.Reset()
	assert.Equal(t, Output{}, rec.Output())
	assert.Equal(t, Output{Spoken: []string{"one"}, Replaced: map[string]Delivered{"a": {Text: "x"}}}, out,
		"what was read before a reset stays")
}

func TestHandlersAreRegistered(t *testing.T) {
	reg := evals.NewEvalTypeRegistry()
	assert.True(t, reg.Has(ReplyHeldType))
	assert.True(t, reg.Has(MessageSpokenType))
}
