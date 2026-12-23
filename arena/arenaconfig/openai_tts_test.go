package arenaconfig

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/AltairaLabs/PromptKit/pkg/v2/config"
)

func TestOpenAITTS_AVoiceThatUsesItDoesNotLoad(t *testing.T) {
	cfg := &Config{
		LoadedTTSProviders: map[string]*config.Provider{
			"nova": {ID: "nova", Type: "openai"}, "rachel": {ID: "rachel", Type: "elevenlabs"},
		},
		Voices: []config.VoiceBinding{{ID: "a", Provider: "rachel"}},
	}
	assert.NoError(t, cfg.validateVoiceBindings())

	cfg.Voices = append(cfg.Voices, config.VoiceBinding{ID: "b", Provider: "nova"})
	err := cfg.validateVoiceBindings()
	assert.ErrorContains(t, err, "voices[b]: provider nova: OpenAI text-to-speech is not supported")
	assert.ErrorContains(t, err, "elevenlabs or cartesia")
}

func TestOpenAITTS_AnUnusedProviderIsAWarning(t *testing.T) {
	cfg := &Config{LoadedTTSProviders: map[string]*config.Provider{
		"nova": {ID: "nova", Type: "openai"}, "echo": {ID: "echo", Type: "openai"}, "m": {ID: "m", Type: "mock"},
	}}
	v := NewConfigValidatorWithPath(cfg, "")
	v.validateTTSProviders()
	assert.Empty(t, v.errors)
	assert.Equal(t, []string{"provider echo: " + OpenAITTSDropped, "provider nova: " + OpenAITTSDropped}, v.warns)

	cfg.Voices = []config.VoiceBinding{{ID: "a", Provider: "echo"}, {ID: "b", Provider: "nova"}}
	v = NewConfigValidatorWithPath(cfg, "")
	v.validateTTSProviders()
	assert.Empty(t, v.warns, "loading reports a used one")
}
