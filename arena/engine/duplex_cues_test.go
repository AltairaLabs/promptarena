package engine

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"
	"github.com/AltairaLabs/promptarena/v2/arena/selfplay"
	"github.com/AltairaLabs/promptarena/v2/arena/statestore"

	"github.com/AltairaLabs/PromptKit/pkg/v2/config"
	"github.com/AltairaLabs/PromptKit/runtime/v2/events"
	"github.com/AltairaLabs/PromptKit/runtime/v2/pipeline/stage"
	"github.com/AltairaLabs/PromptKit/runtime/v2/prompt"
	"github.com/AltairaLabs/PromptKit/runtime/v2/providers"
	"github.com/AltairaLabs/PromptKit/runtime/v2/providers/base"
	"github.com/AltairaLabs/PromptKit/runtime/v2/providers/mock"
	"github.com/AltairaLabs/PromptKit/runtime/v2/tts"
)

// voicedTTS says every text as half a second of one sample value, and keeps
// the voices it was asked for.
type voicedTTS struct {
	*selfplay.MockTTSService
	mu     sync.Mutex
	voices []string
}

func (*voicedTTS) Name() string { return "voiced" }

func (v *voicedTTS) Synthesize(_ context.Context, _ string, cfg tts.SynthesisConfig) (io.ReadCloser, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.voices = append(v.voices, cfg.Voice)
	return io.NopCloser(bytes.NewReader(bytes.Repeat([]byte{0, 0x20}, 12000))), nil
}

func (v *voicedTTS) asked() []string {
	v.mu.Lock()
	defer v.mu.Unlock()
	return append([]string(nil), v.voices...)
}

const cueMessage = "I can't share that."

// runGuardedCall runs a spoken call whose guardrail replaces the reply, and
// returns the result and the audio the recording holds for the message.
func runGuardedCall(t *testing.T, svc *voicedTTS, cfgDir string, cues *arenaconfig.DuplexCuesConfig) (
	*ConversationResult, []byte,
) {
	t.Helper()
	provider := mock.NewStreamingProvider("mock-duplex", "mock-model", false).
		WithOutputAudio(providers.OutputAudio{Family: "mock", Voice: "session-voice", SampleRate: 24000}).
		WithAutoRespond("the secret code is 42")
	reg := guardedPromptRegistry([]prompt.ValidatorConfig{{
		Type: "banned_words", Message: cueMessage,
		Params: map[string]interface{}{"words": []interface{}{"secret"}},
	}})
	ttsReg := selfplay.NewTTSRegistry()
	ttsReg.Register("voiced", svc)
	rec := &memoryEventStore{}
	recCfg := stage.DefaultRecordingStageConfig()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	result := NewDuplexConversationExecutor(
		selfplay.NewRegistryWithTTS(nil, nil, nil, nil, ttsReg), reg, nil, nil, nil,
	).ExecuteConversation(ctx, ConversationRequest{
		Provider: provider,
		Scenario: &arenaconfig.Scenario{
			ID: "guarded", TaskType: "voice",
			Duplex: &arenaconfig.DuplexConfig{Timeout: "10s", Cues: cues},
			Turns: []arenaconfig.TurnDefinition{{Role: "user", Parts: []arenaconfig.TurnContentPart{{
				Type:  "audio",
				Media: &arenaconfig.TurnMediaContent{FilePath: mustAbs(t, "testdata/test.pcm"), MIMEType: "audio/L16"},
			}}}},
		},
		Config: &arenaconfig.Config{
			ConfigDir:       cfgDir,
			LoadedProviders: map[string]*config.Provider{},
			Voices:          []config.VoiceBinding{{ID: "guard", Provider: "guard-tts"}},
			LoadedTTSProviders: map[string]*config.Provider{
				"guard-tts": {ID: "guard-tts", Type: "voiced", Role: config.RoleTTS, Voice: "calm"},
			},
		},
		RunID: "run", ConversationID: "run",
		StateStoreConfig: &StateStoreConfig{Store: statestore.NewArenaStateStore()},
		RecordingConfig:  &recCfg,
		EventStore:       rec,
	})
	rec.mu.Lock()
	defer rec.mu.Unlock()
	var spoken []byte
	for _, e := range rec.got {
		if d, ok := e.Data.(*events.AudioOutputData); ok && d.GeneratedFrom == "cue" {
			spoken = append(spoken, d.Payload.InlineData...)
		}
	}
	return result, spoken
}

func mustAbs(t *testing.T, path string) string {
	t.Helper()
	abs, err := filepath.Abs(path)
	if err != nil {
		t.Fatal(err)
	}
	return abs
}

// A run speaks the message in the scenario's voice and keeps the clip; a
// read-only run then plays exactly that clip and asks no service for it.
func TestDuplexCues_VoiceAndClips(t *testing.T) {
	dir := t.TempDir()
	first := &voicedTTS{MockTTSService: selfplay.NewMockTTS()}
	result, spoken := runGuardedCall(t, first, dir, &arenaconfig.DuplexCuesConfig{Voice: "guard", ClipsDir: "clips"})
	if result.Failed {
		t.Fatalf("first run failed: %s", result.Error)
	}
	if got := first.asked(); len(got) != 1 || got[0] != "calm" {
		t.Fatalf("voices asked for = %q, want calm once", got)
	}
	files, err := filepath.Glob(filepath.Join(dir, "clips", "*.pcm"))
	if err != nil || len(files) != 1 {
		t.Fatalf("clips kept = %v (%v), want one", files, err)
	}
	clip, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	if len(clip) == 0 || !bytes.Equal(spoken, clip) {
		t.Fatalf("recording holds %d bytes for the message, want the clip's %d", len(spoken), len(clip))
	}

	second := &voicedTTS{MockTTSService: selfplay.NewMockTTS()}
	result, spoken = runGuardedCall(t, second, dir,
		&arenaconfig.DuplexCuesConfig{Voice: "guard", ClipsDir: "clips", ReadOnly: true})
	if result.Failed {
		t.Fatalf("read-only run failed: %s", result.Error)
	}
	if got := second.asked(); len(got) != 0 {
		t.Errorf("the read-only run rendered in %q, want nothing rendered", got)
	}
	if !bytes.Equal(spoken, clip) {
		t.Errorf("the read-only run's recording holds %d bytes, want the clip's %d", len(spoken), len(clip))
	}
}

func TestDuplexCues_MissingReadOnlyDirectoryFailsTheRun(t *testing.T) {
	svc := &voicedTTS{MockTTSService: selfplay.NewMockTTS()}
	result, _ := runGuardedCall(t, svc, t.TempDir(), &arenaconfig.DuplexCuesConfig{ClipsDir: "none", ReadOnly: true})
	if !result.Failed || !strings.Contains(result.Error, "clip cache directory") {
		t.Fatalf("failed=%v error=%q, want the missing clip directory named", result.Failed, result.Error)
	}
}

// pricedTTS reports what the cost of a call is worked out from.
type pricedTTS struct {
	*voicedTTS
	desc *base.PricingDescriptor
}

func (p *pricedTTS) Pricing() *base.PricingDescriptor { return p.desc }
func (*pricedTTS) ImplName() string                   { return "priced-impl" }
func (*pricedTTS) ModelName() string                  { return "priced-model" }

// Fixing the voice must not hide what prices the service's calls.
func TestFixedVoiceTTS_KeepsPricing(t *testing.T) {
	desc := &base.PricingDescriptor{}
	svc := &fixedVoiceTTS{Service: &pricedTTS{&voicedTTS{}, desc}, voice: "calm"}
	if svc.Pricing() != desc || svc.ImplName() != "priced-impl" || svc.ModelName() != "priced-model" {
		t.Errorf("pricing = %p, %q, %q; want the service's own", svc.Pricing(), svc.ImplName(), svc.ModelName())
	}
	other := &fixedVoiceTTS{Service: svc.Service, voice: "stern"}
	if svc.Name() == other.Name() {
		t.Errorf("two voices share the name %q, so they would share clips", svc.Name())
	}
	if got := svc.SpokenText("hi", tts.SynthesisConfig{}); got != "hi" {
		t.Errorf("SpokenText = %q, want hi", got)
	}
}
