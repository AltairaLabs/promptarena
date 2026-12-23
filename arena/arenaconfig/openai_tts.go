package arenaconfig

import (
	"fmt"
	"sort"
)

// TTSTypeOpenAI is the provider type of OpenAI's text-to-speech, which Arena
// no longer supports.
const TTSTypeOpenAI = "openai"

// OpenAITTSDropped says why an OpenAI voice can't be used, and what to do.
const OpenAITTSDropped = "OpenAI text-to-speech is not supported: OpenAI shuts its speech models down " +
	"on 2027-01-06, and the replacement may not say the exact text it is given; " +
	"use a provider of type elevenlabs or cartesia, or type mock for runs without a key"

// validateTTSProviders warns about OpenAI speech providers that no voice uses.
// Loading already refuses a voice that uses one (validateVoiceBindings).
func (v *ConfigValidator) validateTTSProviders() {
	bound := map[string]bool{}
	for i := range v.config.Voices {
		bound[v.config.Voices[i].Provider] = true
	}
	var ids []string
	for id, p := range v.config.LoadedTTSProviders {
		if p != nil && p.Type == TTSTypeOpenAI && !bound[id] {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	for _, id := range ids {
		v.warns = append(v.warns, fmt.Sprintf("provider %s: %s", id, OpenAITTSDropped))
	}
}
