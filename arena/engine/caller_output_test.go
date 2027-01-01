package engine

import (
	"context"
	"testing"
	"time"

	"github.com/AltairaLabs/promptarena/v2/arena/assertions/calleroutput"

	"github.com/AltairaLabs/PromptKit/pkg/v2/config"
	"github.com/AltairaLabs/PromptKit/runtime/v2/evals"
	"github.com/AltairaLabs/PromptKit/runtime/v2/providers"
)

// Evals see what the run's caller got, up to when they run.
func TestWithArenaEvalMetadata_CallerOutput(t *testing.T) {
	rec := &calleroutput.Recorder{}
	rec.Spoke("Blocked.", "tts")
	rec.Replaced("a", calleroutput.Delivered{Audio: time.Second})
	shared := map[string]any{"k": "v"}

	got := withArenaEvalMetadata(calleroutput.WithRecorder(context.Background(), rec), &evals.EvalContext{Metadata: shared})
	out, ok := got.Metadata[calleroutput.MetadataKey].(calleroutput.Output)
	if !ok || len(out.Spoken) != 1 || out.Spoken[0] != (calleroutput.Spoken{Message: "Blocked.", Source: "tts"}) || out.Replaced["a"].Audio != time.Second {
		t.Errorf("caller output = %+v, want what was recorded", out)
	}
	if got.Metadata["k"] != "v" || len(shared) != 1 {
		t.Errorf("metadata = %v, shared map = %v; want a copy with the key added", got.Metadata, shared)
	}
}

// outputVoice opens a realtime session on prov and returns the spoken output
// it reports.
func outputVoice(t *testing.T, prov providers.Provider) (providers.OutputAudio, bool) {
	t.Helper()
	session, err := prov.(providers.StreamInputSupport).
		CreateStreamSession(context.Background(), &providers.StreamingInputConfig{})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	return session.(providers.OutputAudioReporter).OutputAudio()
}

// A mock realtime agent speaks only when its config gives it a voice, whether
// it was declared or stands in for a real provider.
func TestMockOutputVoice(t *testing.T) {
	for voice, wantSpoken := range map[string]bool{"alloy": true, "": false} {
		additional := map[string]any{"auto_respond": true}
		if voice != "" {
			additional["output_voice"] = voice
		}
		declared, err := createProviderImpl("", &config.Provider{
			ID: "m", Type: "mock", Model: "m", AdditionalConfig: additional,
		})
		if err != nil {
			t.Fatal(err)
		}
		eng := engineWithMockProvider(t, t.TempDir(), "")
		for k, v := range additional {
			eng.providers["declared-mock"].AdditionalConfig[k] = v
		}
		if err := eng.EnableMockProviderMode(""); err != nil {
			t.Fatal(err)
		}
		standIn, _ := eng.providerRegistry.Get("declared-mock")
		for name, prov := range map[string]providers.Provider{"declared": declared, "stand-in": standIn} {
			got, spoken := outputVoice(t, prov)
			if spoken != wantSpoken || got.Voice != voice {
				t.Errorf("%s with voice %q reports %+v, %v", name, voice, got, spoken)
			}
		}
	}
}
