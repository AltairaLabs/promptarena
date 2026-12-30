package engine

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"
	arenaaudio "github.com/AltairaLabs/promptarena/v2/arena/audio"
	"github.com/AltairaLabs/promptarena/v2/arena/statestore"

	"github.com/AltairaLabs/PromptKit/pkg/v2/config"
	"github.com/AltairaLabs/PromptKit/runtime/v2/events"
	"github.com/AltairaLabs/PromptKit/runtime/v2/pipeline/stage"
	"github.com/AltairaLabs/PromptKit/runtime/v2/prompt"
	"github.com/AltairaLabs/PromptKit/runtime/v2/providers"
	"github.com/AltairaLabs/PromptKit/runtime/v2/providers/mock"
	"github.com/AltairaLabs/PromptKit/runtime/v2/storage"
	"github.com/AltairaLabs/PromptKit/runtime/v2/types"
)

var enabled = true

// nopMediaStorage is a media store no test writes to.
type nopMediaStorage struct{ storage.MediaStorageService }

func duplexStageNames(t *testing.T, de *DuplexConversationExecutor, req *ConversationRequest) []string {
	t.Helper()
	provider := mock.NewStreamingProvider("mock-duplex", "mock-model", false)
	stages, _, err := de.buildDuplexStages(req, provider)
	if err != nil {
		t.Fatalf("buildDuplexStages: %v", err)
	}
	names := make([]string, len(stages))
	for i, s := range stages {
		names[i] = s.Name()
	}
	return names
}

// The stages before the provider are Arena's own; from the provider on they
// are the runtime's realtime chain, with Arena's stages in its slots.
func TestDuplexStages_FullRun(t *testing.T) {
	recCfg := stage.DefaultRecordingStageConfig()
	de := NewDuplexConversationExecutor(nil, guardedPromptRegistry(nil), nil, nopMediaStorage{}, nil)
	got := duplexStageNames(t, de, &ConversationRequest{
		Scenario:         &arenaconfig.Scenario{TaskType: "voice", Duplex: &arenaconfig.DuplexConfig{}},
		Config:           &arenaconfig.Config{},
		StateStoreConfig: &StateStoreConfig{Store: statestore.NewArenaStateStore()},
		RecordingConfig:  &recCfg,
		EventStore:       &memoryEventStore{},
		AudioRouter:      arenaaudio.NewAudioRouter(24000),
	})
	want := []string{
		"audio-pacing", "monitor_tap_input", "audio-resample", "audio_turn",
		"variable_provider", "prompt_assembly", "template",
		"duplex_provider", "cue", "recording_output", "caller_output", "media_externalizer",
		"arena_statestore_save", "audio-pacing-output", "monitor_tap_output",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("duplex stages\n got %q\nwant %q", got, want)
	}
}

// Headless self-play has no listener, so nothing is paced, and a run with
// nothing to record or save has no stage for either.
func TestDuplexStages_HeadlessSelfPlay(t *testing.T) {
	de := NewDuplexConversationExecutor(nil, guardedPromptRegistry(nil), nil, nil, nil)
	got := duplexStageNames(t, de, &ConversationRequest{
		Scenario: &arenaconfig.Scenario{TaskType: "voice", Duplex: &arenaconfig.DuplexConfig{}},
		Config:   &arenaconfig.Config{SelfPlay: &arenaconfig.SelfPlayConfig{Enabled: &enabled}},
	})
	want := []string{
		"audio-resample", "audio_turn", "variable_provider", "prompt_assembly", "template",
		"duplex_provider", "cue", "caller_output",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("duplex stages\n got %q\nwant %q", got, want)
	}
}

func TestDuplexOutputPacing(t *testing.T) {
	selfPlay := &arenaconfig.Config{SelfPlay: &arenaconfig.SelfPlayConfig{Enabled: &enabled}}
	for _, tt := range []struct {
		name string
		req  *ConversationRequest
		want stage.RealtimePacing
	}{
		{"a listener hears a cut reply out", &ConversationRequest{}, stage.RealtimePacingPlayThrough},
		{"barge-in drops a cut reply", &ConversationRequest{VoiceBargeIn: true}, stage.RealtimePacingFlushOnCut},
		{"headless self-play is not paced", &ConversationRequest{Config: selfPlay}, stage.RealtimePacingNone},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := duplexOutputPacing(tt.req); got != tt.want {
				t.Fatalf("pacing = %d, want %d", got, tt.want)
			}
		})
	}
}

const cueRenderCost = 0.25

// speakingProvider is a mock realtime provider whose session voices a
// guardrail's message itself, as OpenAI Realtime does, and bills for it.
type speakingProvider struct{ *mock.StreamingProvider }

func (p *speakingProvider) CreateStreamSession(
	ctx context.Context, cfg *providers.StreamingInputConfig,
) (providers.StreamInputSession, error) {
	s, err := p.StreamingProvider.CreateStreamSession(ctx, cfg)
	if err != nil {
		return nil, err
	}
	return &speakingSession{s.(*mock.MockStreamSession)}, nil
}

type speakingSession struct{ *mock.MockStreamSession }

func (*speakingSession) OutputAudio() (providers.OutputAudio, bool) {
	return providers.OutputAudio{Family: "cue-cost-test", Voice: "v", SampleRate: 24000}, true
}

func (*speakingSession) SpeakOutOfBand(_ context.Context, text string) (providers.OutOfBandSpeech, error) {
	pcm := make([]byte, 24000) // half a second
	for i := 1; i < len(pcm); i += 2 {
		pcm[i] = 0x20
	}
	return providers.OutOfBandSpeech{
		Audio: pcm, SampleRate: 24000, Transcript: text,
		Cost: &types.CostInfo{TotalCost: cueRenderCost, Quantities: map[string]float64{"audio_token": 7}},
	}, nil
}

// A realtime session bills for voicing a guardrail's message. That is in no
// message, so the run's total has to be told.
func TestDuplexConversation_CountsCueCost(t *testing.T) {
	for _, withBus := range []bool{true, false} {
		name := map[bool]string{true: "with an event bus", false: "without an event bus"}[withBus]
		t.Run(name, func(t *testing.T) {
			provider := &speakingProvider{mock.NewStreamingProvider("mock-duplex", "mock-model", false)}
			provider.WithAutoRespond("the secret code is 42")
			reg := guardedPromptRegistry([]prompt.ValidatorConfig{{
				Type: "banned_words", Message: "I can't share that, " + name + ".",
				Params: map[string]interface{}{"words": []interface{}{"secret"}},
			}})
			store := statestore.NewArenaStateStore()
			req := ConversationRequest{
				Provider: provider,
				Scenario: &arenaconfig.Scenario{
					ID: "guarded", TaskType: "voice",
					Duplex: &arenaconfig.DuplexConfig{Timeout: "10s"},
					Turns: []arenaconfig.TurnDefinition{{Role: "user", Parts: []arenaconfig.TurnContentPart{{
						Type:  "audio",
						Media: &arenaconfig.TurnMediaContent{FilePath: "testdata/test.pcm", MIMEType: "audio/L16"},
					}}}},
				},
				Config:           &arenaconfig.Config{LoadedProviders: map[string]*config.Provider{}},
				RunID:            "cue-run",
				ConversationID:   "cue-run",
				StateStoreConfig: &StateStoreConfig{Store: store},
			}
			var published int
			if withBus {
				bus := events.NewEventBus()
				bus.Subscribe(events.EventTTSCallCompleted, func(*events.Event) { published++ })
				defer func() {
					bus.Close()
					if published != 1 {
						t.Errorf("the render's event reached the run's bus %d times, want 1", published)
					}
				}()
				req.EventBus = bus
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()

			result := NewDuplexConversationExecutor(nil, reg, nil, nil, nil).ExecuteConversation(ctx, req)
			if result.Failed {
				t.Fatalf("conversation failed: %s", result.Error)
			}
			var messages float64
			for i := range result.Messages {
				if c := result.Messages[i].CostInfo; c != nil {
					messages += c.TotalCost
				}
			}
			if got := result.Cost.TotalCost - messages; !closeTo(got, cueRenderCost) {
				t.Errorf("result cost beyond the messages = %v, want %v", got, cueRenderCost)
			}
			if err := store.SaveMetadata(ctx, "cue-run", &statestore.RunMetadata{RunID: "cue-run"}); err != nil {
				t.Fatalf("SaveMetadata: %v", err)
			}
			stored, err := store.GetResult(ctx, "cue-run")
			if err != nil {
				t.Fatalf("GetResult: %v", err)
			}
			if got := stored.Cost.TotalCost - messages; !closeTo(got, cueRenderCost) {
				t.Errorf("stored cost beyond the messages = %v, want %v", got, cueRenderCost)
			}
			if got := stored.Cost.Quantities["audio_token"]; got != 7 {
				t.Errorf("stored audio tokens = %v, want 7", got)
			}
		})
	}
}

func closeTo(a, b float64) bool { return a-b < 1e-9 && b-a < 1e-9 }

// A live voice session has no result to add the cost to, so it goes in the
// stored conversation, where InteractiveSession.Cost reads it.
func TestRunInteractiveVoice_StoresCueCost(t *testing.T) {
	provider := &speakingProvider{mock.NewStreamingProvider("mock-duplex", "mock-model", false)}
	provider.WithAutoRespond("the secret code is 42").WithCloseAfterTurns(1)
	reg := guardedPromptRegistry([]prompt.ValidatorConfig{{
		Type: "banned_words", Message: "I can't share that, live.",
		Params: map[string]interface{}{"words": []interface{}{"secret"}},
	}})
	store := statestore.NewArenaStateStore()
	req := &ConversationRequest{
		Provider:         provider,
		Scenario:         &arenaconfig.Scenario{ID: "live", TaskType: "voice", Duplex: &arenaconfig.DuplexConfig{Timeout: "5s"}},
		Config:           &arenaconfig.Config{LoadedProviders: map[string]*config.Provider{}},
		RunID:            "live",
		ConversationID:   "live",
		StateStoreConfig: &StateStoreConfig{Store: store},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	mic := make(chan []byte, 1)
	mic <- make([]byte, 320)
	close(mic)

	de := NewDuplexConversationExecutor(nil, reg, nil, nil, nil)
	if err := de.RunInteractiveVoice(ctx, req, mic, func([]byte) {}, func() {}); err != nil {
		t.Fatalf("RunInteractiveVoice: %v", err)
	}
	state, err := store.Load(ctx, "live")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	var got types.CostInfo
	addCostFromMetaKey(&got, state.Metadata, cueCostMetaKey)
	if !closeTo(got.TotalCost, cueRenderCost) {
		t.Fatalf("stored cue cost = %v, want %v", got.TotalCost, cueRenderCost)
	}
}
