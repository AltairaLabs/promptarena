package arenaconfig

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/AltairaLabs/PromptKit/runtime/v2/composition"
	"github.com/AltairaLabs/PromptKit/runtime/v2/prompt"
)

// StepProviderKey returns the provider key a composition prompt or agent step
// runs on (RFC 0017), by the rule prompt.CallProviderKey applies to a pack:
// the step's own provider, else the provider promptProviders gives its prompt
// task, else prompt.RequirementKeyDefault.
func StepProviderKey(promptProviders map[string]string, step *composition.Step) string {
	if step == nil {
		return prompt.RequirementKeyDefault
	}
	if step.Provider != "" {
		return step.Provider
	}
	if key := promptProviders[step.PromptTask]; key != "" {
		return key
	}
	return prompt.RequirementKeyDefault
}

// CompositionSteps lists, in a stable order, every step compositions declare: also
// the branches of a parallel, and what a foreach runs for each item.
func CompositionSteps(compositions map[string]*composition.Composition) []*composition.Step {
	var all []*composition.Step
	var add func(steps []*composition.Step)
	add = func(steps []*composition.Step) {
		for _, step := range steps {
			if step != nil {
				all = append(all, step)
				add(composition.NestedSteps(step))
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(compositions)) {
		if comp := compositions[name]; comp != nil {
			add(comp.Steps)
		}
	}
	return all
}

// CompositionStepIDs lists the IDs of the steps compositions declare. What a
// foreach runs has none: it goes by the ID of the foreach and the item.
func CompositionStepIDs(compositions map[string]*composition.Composition) []string {
	var ids []string
	for _, step := range CompositionSteps(compositions) {
		if !strings.Contains(step.ID, ".") && !slices.Contains(ids, step.ID) {
			ids = append(ids, step.ID)
		}
	}
	return ids
}

// CompositionCallSites lists, in a stable order, every prompt and agent step in
// compositions, and every role of a team step, that runs on a named provider key rather than the default, for
// a host to check against what it binds before a run starts. An agent step and
// a role need a provider with tool support.
func CompositionCallSites(
	compositions map[string]*composition.Composition, promptProviders map[string]string,
) []prompt.CallSite {
	var sites []prompt.CallSite
	for _, name := range slices.Sorted(maps.Keys(compositions)) {
		if comp := compositions[name]; comp != nil {
			sites = appendStepSites(sites, name, comp.Steps, promptProviders)
		}
	}
	return sites
}

func appendStepSites(
	sites []prompt.CallSite, compName string, steps []*composition.Step, promptProviders map[string]string,
) []prompt.CallSite {
	for _, step := range steps {
		if step == nil {
			continue
		}
		sites = appendStepSites(sites, compName, composition.NestedSteps(step), promptProviders)
		if step.Kind == composition.KindTeam {
			sites = appendRoleSites(sites, compName, step, promptProviders)
			continue
		}
		isAgent := step.Kind == composition.KindAgent
		if !isAgent && step.Kind != composition.KindPrompt {
			continue
		}
		key := StepProviderKey(promptProviders, step)
		if !prompt.IsNamedProviderKey(key) {
			continue
		}
		sites = append(sites, prompt.CallSite{
			Site:       fmt.Sprintf("composition %q step %q", compName, step.ID),
			Key:        key,
			NeedsTools: isAgent,
		})
	}
	return sites
}

// appendRoleSites adds the roles of a team step. Every member gets the team's
// tools, whatever its prompt lists.
func appendRoleSites(
	sites []prompt.CallSite, compName string, step *composition.Step, promptProviders map[string]string,
) []prompt.CallSite {
	for _, role := range step.Roles {
		if key := promptProviders[role]; prompt.IsNamedProviderKey(key) {
			sites = append(sites, prompt.CallSite{
				Site: fmt.Sprintf("composition %q step %q role %q", compName, step.ID, role), Key: key, NeedsTools: true,
			})
		}
	}
	return sites
}
