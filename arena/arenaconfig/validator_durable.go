package arenaconfig

import (
	"fmt"
	"slices"
)

// DurableCompositions returns the names, sorted, of the run's compositions that
// set `durable: true`. Arena keeps a run in memory, so it cannot run them.
func (c *Config) DurableCompositions() []string {
	var names []string
	for name, comp := range c.RunCompositions() {
		if comp != nil && comp.Durable != nil && *comp.Durable {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

// validateDurable warns about compositions that are valid but that a run
// refuses, so that an author hears it before the first run.
func (v *ConfigValidator) validateDurable() {
	for _, name := range v.config.DurableCompositions() {
		v.warns = append(v.warns, fmt.Sprintf(
			"compositions[%q]: durable: true is valid, but promptarena run refuses it, because it keeps runs in memory",
			name))
	}
}
