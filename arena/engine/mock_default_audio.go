package engine

import (
	"context"
	"os"
	"path/filepath"

	"github.com/AltairaLabs/PromptKit/runtime/v2/logger"
	"github.com/AltairaLabs/PromptKit/runtime/v2/providers"
	"github.com/AltairaLabs/PromptKit/runtime/v2/providers/mock"

	arenaaudio "github.com/AltairaLabs/promptarena/v2/arena/audio"
)

// selfPlayUserArenaRole is the ArenaRole the runtime tags a self-play user
// turn with. Those turns' audio is synthesized by the mock TTS, so the default
// agent clip must not be applied to them.
const selfPlayUserArenaRole = "self_play_user"

// mockAssistantClipPerm is the file mode for the materialized mock assistant
// clip. Owner read/write only — it's a scratch fixture in the temp dir.
const mockAssistantClipPerm = 0o600

// defaultAudioRepository wraps a mock ResponseRepository and fills in the
// built-in "mock assistant turn" clip for agent turns that carry no audio of
// their own — so a mock duplex run has clear, self-labeling agent audio without
// any per-config setup. Turns that already declare audio, and self-play user
// turns (which get their audio from the mock TTS), are passed through untouched.
type defaultAudioRepository struct {
	inner              mock.ResponseRepository
	assistantAudioFile string
}

func newDefaultAudioRepository(inner mock.ResponseRepository, assistantAudioFile string) *defaultAudioRepository {
	return &defaultAudioRepository{inner: inner, assistantAudioFile: assistantAudioFile}
}

// GetResponse delegates to the wrapped repository unchanged.
func (r *defaultAudioRepository) GetResponse(ctx context.Context, params mock.ResponseParams) (string, error) {
	return r.inner.GetResponse(ctx, params)
}

// GetTurn delegates to the wrapped repository, then fills in the built-in
// assistant clip for agent turns that carry no audio of their own.
func (r *defaultAudioRepository) GetTurn(ctx context.Context, params mock.ResponseParams) (*mock.Turn, error) {
	turn, err := r.inner.GetTurn(ctx, params)
	if err != nil || turn == nil {
		return turn, err
	}
	if turn.AudioFile != "" || r.assistantAudioFile == "" {
		return turn, err
	}
	if params.ArenaRole == selfPlayUserArenaRole || params.PersonaID != "" {
		return turn, err // self-play user turn — audio comes from the mock TTS
	}
	// Copy before mutating so we never alter the inner repository's own state.
	clone := *turn
	clone.AudioFile = r.assistantAudioFile
	clone.AudioSampleRate = arenaaudio.MockClipSampleRate
	return &clone, nil
}

// writeMockAssistantClip writes the embedded "mock assistant turn" clip to a
// temp file and returns its absolute path (the runtime mock provider loads
// audio_file from disk; it honors absolute paths).
//
// The clip goes in a private directory rather than at a fixed name directly
// under os.TempDir(): that directory is world-writable, so on a shared host
// another user could pre-create or symlink a predictable path and have us write
// through it. os.MkdirTemp gives a 0700 directory with an unguessable name.
func writeMockAssistantClip() (string, error) {
	dir, err := os.MkdirTemp("", "promptarena-mock-audio-")
	if err != nil {
		return "", err
	}
	clipPath := filepath.Join(dir, "promptarena-mock-assistant-turn.pcm")
	if writeErr := os.WriteFile(clipPath, arenaaudio.MockAssistantTurnPCM(), mockAssistantClipPerm); writeErr != nil {
		return "", writeErr
	}
	return clipPath, nil
}

// withDefaultMockAudio wraps repo so agent turns without audio default to the
// built-in assistant clip. Best-effort: if the clip can't be materialized it
// returns repo unchanged rather than failing mock mode.
func withDefaultMockAudio(repo mock.ResponseRepository) mock.ResponseRepository {
	clipPath, err := writeMockAssistantClip()
	if err != nil {
		logger.Warn("mock provider: default agent audio unavailable, agent turns will be silent", "error", err)
		return repo
	}
	return newDefaultAudioRepository(repo, clipPath)
}

// mockResponseInjector is satisfied by the runtime mock streaming provider (via
// its embedded *StreamingProvider). It lets arena swap in a decorated
// repository after the runtime factory has already built the provider.
type mockResponseInjector interface {
	WithMockResponses(repo mock.ResponseRepository, scenarioID, fixtureBaseDir string) *mock.StreamingProvider
}

// applyDefaultMockAgentAudio re-wires a config-built mock provider so agent
// turns that declare no audio default to the built-in assistant clip. This is
// the `--provider mock-duplex` counterpart of withDefaultMockAudio (which only
// runs under --mock-provider). No-op unless the provider is a mock streaming
// provider backed by a mock_config file.
func applyDefaultMockAgentAudio(prov providers.Provider, additionalConfig map[string]any) {
	injector, ok := prov.(mockResponseInjector)
	if !ok {
		return
	}
	mockCfg, _ := additionalConfig["mock_config"].(string)
	if mockCfg == "" {
		return
	}
	repo, baseDir, err := buildDecoratedMockRepo(mockCfg)
	if err != nil {
		logger.Warn("mock provider: default agent audio unavailable", "error", err)
		return
	}
	scenarioID, _ := additionalConfig["duplex_scenario"].(string)
	injector.WithMockResponses(repo, scenarioID, baseDir)
}

// buildDecoratedMockRepo loads a FileMockRepository from mockCfg and wraps it so
// audio-less agent turns default to the built-in assistant clip. Returns the
// decorated repo and the repo's fixture base dir (relative audio_file paths
// resolve against it).
func buildDecoratedMockRepo(mockCfg string) (mock.ResponseRepository, string, error) {
	fileRepo, err := mock.NewFileMockRepository(mockCfg)
	if err != nil {
		return nil, "", err
	}
	return withDefaultMockAudio(fileRepo), fileRepo.BaseDir(), nil
}

// applyDeclaredDuplexBehavior gives a --mock-provider replacement the duplex
// behavior its provider declares. NewToolProviderWithRepository takes a
// repository and nothing else, so without this the replacement's duplex
// sessions never replied and every voice turn waited out the turn deadline
// (#510). The keys and their meaning are the runtime factory's
// (mock.NewToolProvider).
//
// auto_respond defaults to on: a replacement for a real realtime provider
// (OpenAI Realtime, Gemini Live) declares none of these keys, and a stand-in
// that never answers is never what --mock-provider means. Only an explicit
// auto_respond: false turns it off.
func applyDeclaredDuplexBehavior(
	mp *mock.ToolProvider, additional map[string]any, repo mock.ResponseRepository, fixtureBaseDir string,
) {
	if _, declared := additional["auto_respond"]; !declared || configBool(additional, "auto_respond") {
		text, _ := additional["response_text"].(string)
		if text == "" {
			text = mock.DefaultMockStreamingResponse
		}
		mp.WithAutoRespond(text)
		scenarioID, _ := additional["duplex_scenario"].(string)
		mp.WithMockResponses(repo, scenarioID, fixtureBaseDir)
	}
	if turn := configInt(additional, "interrupt_on_turn"); turn > 0 {
		mp.WithInterruptOnTurn(turn)
	}
	if turns := configInt(additional, "close_after_turns"); turns > 0 {
		mp.WithCloseAfterTurns(turns, configBool(additional, "close_no_response"))
	}
}

// mockSpeaker is satisfied by the runtime mock streaming provider.
type mockSpeaker interface {
	WithOutputAudio(audio providers.OutputAudio) *mock.StreamingProvider
}

// mockOutputVoiceKey is the additional_config key of a mock provider that
// names the voice its realtime sessions speak in.
const mockOutputVoiceKey = "output_voice"

// applyMockOutputVoice has a mock provider's realtime sessions report spoken
// replies in the voice its config names, as a provider that speaks does. The
// runtime then plays a guardrail's message; for a session with text replies it
// plays nothing.
func applyMockOutputVoice(prov providers.Provider, additional map[string]any) {
	voice, _ := additional[mockOutputVoiceKey].(string)
	speaker, ok := prov.(mockSpeaker)
	if voice == "" || !ok {
		return
	}
	speaker.WithOutputAudio(providers.OutputAudio{
		Family: providerTypeMock, Voice: voice, SampleRate: mockOutputSampleRate,
	})
}

// mockOutputSampleRate is the rate of the mock's built-in reply audio.
const mockOutputSampleRate = 24000

// configBool reads a bool that YAML may have left as the string "true".
func configBool(m map[string]any, key string) bool {
	switch v := m[key].(type) {
	case bool:
		return v
	case string:
		return v == "true"
	}
	return false
}

// configInt reads an int that YAML may have decoded as float64.
func configInt(m map[string]any, key string) int {
	switch v := m[key].(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	}
	return 0
}
