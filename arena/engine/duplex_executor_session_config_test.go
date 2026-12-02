package engine

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"

	"github.com/AltairaLabs/PromptKit/runtime/v2/providers"
)

func newStreamingCfg() *providers.StreamingInputConfig {
	return &providers.StreamingInputConfig{Metadata: map[string]interface{}{}}
}

func TestApplyScenarioVADConfig(t *testing.T) {
	de := &DuplexConversationExecutor{}

	t.Run("no-op without duplex VAD", func(t *testing.T) {
		cfg := newStreamingCfg()
		de.applyScenarioVADConfig(cfg, &ConversationRequest{Scenario: &arenaconfig.Scenario{}})
		assert.NotContains(t, cfg.Metadata, "vad_config")
	})

	t.Run("no-op when all thresholds are zero", func(t *testing.T) {
		cfg := newStreamingCfg()
		req := &ConversationRequest{Scenario: &arenaconfig.Scenario{
			Duplex: &arenaconfig.DuplexConfig{
				TurnDetection: &arenaconfig.TurnDetectionConfig{VAD: &arenaconfig.VADConfig{}},
			},
		}}
		de.applyScenarioVADConfig(cfg, req)
		assert.NotContains(t, cfg.Metadata, "vad_config")
	})

	t.Run("populates vad_config from set thresholds", func(t *testing.T) {
		cfg := newStreamingCfg()
		req := &ConversationRequest{Scenario: &arenaconfig.Scenario{
			Duplex: &arenaconfig.DuplexConfig{
				TurnDetection: &arenaconfig.TurnDetectionConfig{VAD: &arenaconfig.VADConfig{
					SilenceThresholdMs: 300,
					MinSpeechMs:        800,
					MaxTurnDurationS:   30,
				}},
			},
		}}
		de.applyScenarioVADConfig(cfg, req)
		vc, ok := cfg.Metadata["vad_config"].(map[string]interface{})
		require.True(t, ok)
		assert.Equal(t, 300, vc["silence_threshold_ms"])
		assert.Equal(t, 800, vc["min_speech_ms"])
		assert.Equal(t, 30, vc["max_turn_duration_s"])
	})
}
