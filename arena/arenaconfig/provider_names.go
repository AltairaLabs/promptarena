package arenaconfig

import "github.com/AltairaLabs/PromptKit/pkg/v2/config"

// BoundProviderRole returns the role of the provider this config binds a
// logical provider name to, as a check's params.provider or a prompt's
// provider uses it, and false when the config binds nothing to the name.
//
// It follows the order Arena's provider binding resolves a name in: a
// role: inference provider by its id, then a judges: entry (an alias for the
// provider it names), then a provider by its id.
func (c *Config) BoundProviderRole(name string) (string, bool) {
	if c == nil || name == "" {
		return "", false
	}
	if _, ok := c.LoadedInferenceProviders[name]; ok {
		return config.RoleInference, true
	}
	if jt, ok := c.LoadedJudges[name]; ok && jt != nil && jt.Provider != nil {
		return jt.Provider.GetRole(), true
	}
	if p, ok := c.LoadedProviders[name]; ok {
		return p.GetRole(), true
	}
	for role, loaded := range map[string]map[string]*config.Provider{
		config.RoleImage:     c.LoadedImageProviders,
		config.RoleEmbedding: c.LoadedEmbeddingProviders,
		config.RoleTTS:       c.LoadedTTSProviders,
		config.RoleSTT:       c.LoadedSTTProviders,
	} {
		if _, ok := loaded[name]; ok {
			return role, true
		}
	}
	return "", false
}
