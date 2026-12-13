package compiler

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"

	"github.com/AltairaLabs/PromptKit/runtime/v2/evals/handlers"
	"github.com/AltairaLabs/PromptKit/runtime/v2/packspec"
	"github.com/AltairaLabs/PromptKit/runtime/v2/prompt"
)

// evalParamsKey holds a wrapper check's inner params (assertion, guardrail),
// where the provider the inner check calls is named.
const evalParamsKey = "eval_params"

// resolvePackRequires sets the compiled pack's requires.providers (RFC 0012).
//
// A pack names logical providers, never concrete ones: a check's
// params.provider, a prompt's or a composition step's provider. A host has to
// bind each name it is given, so each is a slot the pack requires. The kit
// already says what each slot is, because it binds every name it runs with:
// the slot's role is the role of the provider the kit binds the name to. Only
// the key and role go into the pack, never the provider or model behind them.
//
// cfg.PackRequires is layered on top, by key: its description, capabilities,
// required and role replace the inferred ones, and an entry for a key nothing
// uses is declared as written. A pack whose checks and call sites name no
// provider, and whose config declares none, gets no requires block.
func resolvePackRequires(cfg *arenaconfig.Config, pack *prompt.Pack) error {
	uses := providerNameUses(pack)
	declared, order, err := declaredRequirements(cfg.PackRequires)
	if err != nil {
		return err
	}

	reqs, problems := inferredRequirements(cfg, uses, declared)
	for _, key := range order {
		if msg := applyDeclared(cfg, reqs, declared[key]); msg != "" {
			problems = append(problems, msg)
		}
	}
	if len(problems) > 0 {
		return fmt.Errorf("requires: %s", strings.Join(problems, "; "))
	}
	if len(reqs) == 0 {
		return nil
	}

	providers := make([]*prompt.ProviderRequirement, 0, len(reqs))
	for _, key := range slices.Sorted(maps.Keys(reqs)) {
		providers = append(providers, reqs[key])
	}
	pack.Requires = &prompt.Requires{Providers: providers}
	return nil
}

// inferredRequirements returns a requirement for each used name, with the
// role the config binds it to, or the role a declared entry gives it, and a
// problem for each name that has neither.
func inferredRequirements(
	cfg *arenaconfig.Config, uses map[string][]string, declared map[string]*prompt.ProviderRequirement,
) (map[string]*prompt.ProviderRequirement, []string) {
	var problems []string
	reqs := make(map[string]*prompt.ProviderRequirement, len(uses)+len(declared))
	for _, key := range slices.Sorted(maps.Keys(uses)) {
		role, bound := cfg.BoundProviderRole(key)
		if d, ok := declared[key]; ok && d.Role != "" {
			role = d.Role
		} else if !bound {
			problems = append(problems, fmt.Sprintf(
				"%s %s provider %q, which this config binds nothing to; add a providers: entry with that id, "+
					"a judges: entry by that name, or a pack_requires.providers entry that gives its role",
				strings.Join(uses[key], ", "), nameVerb(uses[key]), key))
			continue
		}
		reqs[key] = &prompt.ProviderRequirement{Key: key, Role: role}
	}
	return reqs, problems
}

// applyDeclared layers one pack_requires entry onto reqs: over the inferred
// requirement for its key, or as a new one, taking its role from the config's
// wiring when the entry gives none. It returns a problem, or "".
func applyDeclared(
	cfg *arenaconfig.Config, reqs map[string]*prompt.ProviderRequirement, d *prompt.ProviderRequirement,
) string {
	if r, ok := reqs[d.Key]; ok {
		overlay(r, d)
		return ""
	}
	if d.Role == "" {
		role, bound := cfg.BoundProviderRole(d.Key)
		if !bound {
			return fmt.Sprintf(
				"pack_requires.providers %q has no role, and this config binds nothing to it to take one from", d.Key)
		}
		d.Role = role
	}
	reqs[d.Key] = d
	return ""
}

// nameVerb agrees "name" with the number of sites using it.
func nameVerb(sites []string) string {
	if len(sites) == 1 {
		return "names"
	}
	return "name"
}

// declaredRequirements expands cfg's pack_requires entries into object form,
// keyed by key, with the keys in the order they were written. A bare string
// is the spec's shorthand for an llm requirement.
func declaredRequirements(
	r *prompt.Requires,
) (byKey map[string]*prompt.ProviderRequirement, order []string, err error) {
	byKey = map[string]*prompt.ProviderRequirement{}
	if r == nil {
		return byKey, nil, nil
	}
	for i, raw := range r.Providers {
		if raw == nil {
			return nil, nil, fmt.Errorf("pack_requires.providers[%d]: empty entry", i)
		}
		d := *raw
		if d.Shorthand != "" {
			d = prompt.ProviderRequirement{Key: d.Shorthand, Role: prompt.RequirementRoleLLM}
		}
		if d.Key == "" {
			return nil, nil, fmt.Errorf("pack_requires.providers[%d]: key is required", i)
		}
		if _, dup := byKey[d.Key]; dup {
			return nil, nil, fmt.Errorf("pack_requires.providers: key %q is declared twice", d.Key)
		}
		byKey[d.Key] = &d
		order = append(order, d.Key)
	}
	return byKey, order, nil
}

// overlay copies every field d sets onto r.
func overlay(r, d *prompt.ProviderRequirement) {
	if d.Role != "" {
		r.Role = d.Role
	}
	if d.Description != "" {
		r.Description = d.Description
	}
	if d.Required != nil {
		r.Required = d.Required
	}
	if d.Capabilities != nil {
		r.Capabilities = d.Capabilities
	}
}

// providerNameUses returns every logical provider name pack uses, each with
// the places that use it, for error messages.
func providerNameUses(pack *prompt.Pack) map[string][]string {
	uses := map[string][]string{}
	addCheck := func(params map[string]any, site string) {
		for _, key := range checkProviderNames(params) {
			uses[key] = append(uses[key], site)
		}
	}
	for _, site := range prompt.CallSites(pack) {
		uses[site.Key] = append(uses[site.Key], site.Site)
	}
	addEvals(addCheck, pack.Evals, func(id string) string { return fmt.Sprintf("pack eval %q", id) })
	for _, task := range slices.Sorted(maps.Keys(pack.Prompts)) {
		p := pack.Prompts[task]
		if p == nil {
			continue
		}
		for i, v := range p.Validators {
			if v != nil {
				addCheck(v.Params, fmt.Sprintf("prompt %q validator %s", task, validatorLabel(v, i)))
			}
		}
		addEvals(addCheck, p.Evals, func(id string) string { return fmt.Sprintf("prompt %q eval %q", task, id) })
	}
	return uses
}

// addEvals passes each eval's params to addCheck, with the site label makes
// of its id.
func addEvals(addCheck func(map[string]any, string), list []*packspec.Eval, label func(id string) string) {
	for _, ev := range list {
		if ev != nil {
			addCheck(ev.Params, label(ev.ID))
		}
	}
}

// validatorLabel names a validator by its id, or by its type and position
// when it has none.
func validatorLabel(v *packspec.Validator, i int) string {
	if v.ID != "" {
		return fmt.Sprintf("%q", v.ID)
	}
	return fmt.Sprintf("%d (%s)", i, v.Type)
}

// checkProviderNames returns the provider names a check's params use: its own
// params.provider, and that of the check a wrapper runs (eval_params.provider).
func checkProviderNames(params map[string]any) []string {
	var keys []string
	if k, ok := params[handlers.ProviderParam].(string); ok && k != "" {
		keys = append(keys, k)
	}
	if inner, ok := params[evalParamsKey].(map[string]any); ok {
		if k, ok := inner[handlers.ProviderParam].(string); ok && k != "" {
			keys = append(keys, k)
		}
	}
	return keys
}
