package arenaconfig

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/AltairaLabs/PromptKit/pkg/v2/config"
)

func TestBoundProviderRole(t *testing.T) {
	p := func(id, role string) map[string]*config.Provider {
		return map[string]*config.Provider{id: {ID: id, Role: role}}
	}
	c := &Config{
		LoadedProviders:          p("agent", ""),
		LoadedInferenceProviders: p("screener", "inference"),
		LoadedImageProviders:     p("painter", "image"),
		LoadedEmbeddingProviders: p("vectors", ""),
		LoadedTTSProviders:       p("voice", ""),
		LoadedSTTProviders:       p("ears", ""),
		LoadedJudges: map[string]*JudgeTarget{
			"judge":  {Provider: &config.Provider{ID: "agent"}},
			"broken": nil,
		},
	}

	cases := map[string]string{
		"agent":    "llm",
		"judge":    "llm",
		"screener": "inference",
		"painter":  "image",
		// The dedicated slots carry their role even when the file sets none.
		"vectors": "embedding",
		"voice":   "tts",
		"ears":    "stt",
	}
	for name, want := range cases {
		role, ok := c.BoundProviderRole(name)
		assert.True(t, ok, name)
		assert.Equal(t, want, role, name)
	}

	for _, name := range []string{"", "missing", "broken"} {
		role, ok := c.BoundProviderRole(name)
		assert.False(t, ok, name)
		assert.Empty(t, role, name)
	}

	var nilCfg *Config
	_, ok := nilCfg.BoundProviderRole("agent")
	assert.False(t, ok)
}
