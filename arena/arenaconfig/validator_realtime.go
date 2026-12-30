package arenaconfig

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/AltairaLabs/PromptKit/runtime/v2/skills"
)

// fixedSessionProviderTypes are the provider types whose realtime session
// keeps the instructions and tools it was opened with. A session shows what it
// can do only once it is open (providers.StreamSessionUpdater), so the types
// are listed here.
var fixedSessionProviderTypes = map[string]bool{"gemini": true}

// validateRealtimeSessions reports duplex scenarios that need a live session to
// change on a provider whose session can't: a workflow that moves between
// states, and a skill that grants tools when it is activated. The model would
// go on with the first state's prompt, or have the skill's tool calls refused.
func (v *ConfigValidator) validateRealtimeSessions() {
	fixed := map[string][]string{} // scenario -> its fixed-session providers
	for id, s := range v.config.LoadedScenarios {
		if s == nil || s.Duplex == nil {
			continue
		}
		for _, p := range v.scenarioProviderIDs(s) {
			if provider := v.config.LoadedProviders[p]; provider != nil && fixedSessionProviderTypes[provider.Type] {
				fixed[id] = append(fixed[id], p)
			}
		}
	}
	if len(fixed) == 0 {
		return
	}
	grants := v.onDemandSkillGrants()
	for _, id := range slices.Sorted(maps.Keys(fixed)) {
		for _, p := range fixed[id] {
			if w := v.config.WorkflowSpec; w != nil && len(w.States) > 1 {
				v.errors = append(v.errors, fmt.Errorf(
					"scenario %q runs a workflow with %d states on provider %q, whose realtime session can't take a new "+
						"state's prompt and tools; set the scenario's providers to ones that can, such as OpenAI Realtime",
					id, len(w.States), p))
			}
			for _, skill := range slices.Sorted(maps.Keys(grants)) {
				v.errors = append(v.errors, fmt.Errorf(
					"scenario %q: skill %q grants %s when it is activated, but the realtime session of provider %q can't "+
						"take new tools; set preload: true on its skills entry",
					id, skill, strings.Join(grants[skill], ", "), p))
			}
		}
	}
}

// scenarioProviderIDs returns the providers a run without a --provider filter
// gives the scenario, sorted. It follows Engine.resolveProvidersForScenario.
func (v *ConfigValidator) scenarioProviderIDs(s *Scenario) []string {
	if len(s.Providers) > 0 {
		return s.Providers
	}
	group := func(g string) string {
		if g == "" {
			return defaultProviderGroup
		}
		return g
	}
	all := slices.Sorted(maps.Keys(v.config.LoadedProviders))
	ids := slices.DeleteFunc(slices.Clone(all), func(id string) bool {
		return group(v.config.ProviderGroups[id]) != group(s.ProviderGroup)
	})
	if len(ids) == 0 {
		ids = all
	}
	return slices.DeleteFunc(ids, func(id string) bool {
		return slices.ContainsFunc(s.RequiredCapabilities, func(c string) bool {
			return !slices.Contains(v.config.ProviderCapabilities[id], c)
		})
	})
}

// onDemandSkillGrants returns, by skill, the tools that skills without preload
// add to what the prompts offer. Skills that can't be read are reported by
// validateSkillAllowedTools.
func (v *ConfigValidator) onDemandSkillGrants() map[string][]string {
	grants := map[string][]string{}
	reg := skills.NewRegistry()
	if err := reg.Discover(v.config.SkillSources()); err != nil {
		return grants
	}
	preloaded := map[string]bool{}
	for _, sk := range reg.PreloadedSkills() {
		preloaded[sk.Name] = true
	}
	offered := v.getAllowedToolNames()
	for _, sk := range reg.List() {
		if preloaded[sk.Name] {
			continue
		}
		for _, tool := range sk.AllowedTools {
			if !offered[tool] {
				grants[sk.Name] = append(grants[sk.Name], tool)
			}
		}
	}
	return grants
}
