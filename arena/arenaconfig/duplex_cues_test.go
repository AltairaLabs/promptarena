package arenaconfig

import (
	"strings"
	"testing"

	"github.com/AltairaLabs/PromptKit/pkg/v2/config"
)

func TestDuplexConfig_ReadOnlyCuesNeedADirectory(t *testing.T) {
	err := (&DuplexConfig{Cues: &DuplexCuesConfig{ReadOnly: true}}).Validate()
	if err == nil || !strings.Contains(err.Error(), "read_only needs clips_dir") {
		t.Fatalf("err = %v, want read_only needs clips_dir", err)
	}
	if err := (&DuplexConfig{Cues: &DuplexCuesConfig{ReadOnly: true, ClipsDir: "clips"}}).Validate(); err != nil {
		t.Fatalf("read_only with a directory: %v", err)
	}
}

func TestValidateScenarioVoices_CueVoice(t *testing.T) {
	cfg := &Config{
		Voices:             []config.VoiceBinding{{ID: "guard", Provider: "tts"}},
		LoadedTTSProviders: map[string]*config.Provider{"tts": {ID: "tts"}},
		LoadedScenarios: map[string]*Scenario{
			"call": {Duplex: &DuplexConfig{Cues: &DuplexCuesConfig{Voice: "gaurd"}}},
		},
	}
	err := cfg.validateScenarioVoices()
	if err == nil || !strings.Contains(err.Error(), `scenario call: voice id "gaurd" not found`) {
		t.Fatalf("err = %v, want the unknown cue voice named", err)
	}
	cfg.LoadedScenarios["call"].Duplex.Cues.Voice = "guard"
	if err := cfg.validateScenarioVoices(); err != nil {
		t.Fatalf("a known cue voice: %v", err)
	}
}
