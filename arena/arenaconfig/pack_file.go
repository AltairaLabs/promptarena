package arenaconfig

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/AltairaLabs/PromptKit/pkg/v2/config"
	"github.com/AltairaLabs/PromptKit/runtime/v2/composition"
	"github.com/AltairaLabs/PromptKit/runtime/v2/evals"
	"github.com/AltairaLabs/PromptKit/runtime/v2/prompt"
)

// A pack is one way to write a configuration, not a thing the engine runs.
// loadPackFile reads one, and applyLoadedPack copies what a run takes from it
// into the config's Loaded* fields, the same fields a Go caller sets. Nothing
// past this file reads LoadedPack to run.

// loadPackFile loads a .pack.json file into LoadedPack and applies it.
func (c *Config) loadPackFile(configPath string) error {
	fullPath := config.ResolveFilePath(configPath, c.PackFile)
	pack, err := prompt.LoadPack(fullPath)
	if err != nil {
		return fmt.Errorf("failed to load pack file %s: %w", c.PackFile, err)
	}
	c.LoadedPack = pack
	return c.applyLoadedPack()
}

// applyLoadedPack sets LoadedCompositions, LoadedEvalDefs, LoadedPackID and
// LoadedPromptProviders from LoadedPack, after checking the pack declares
// every provider key its own prompts and composition steps name.
func (c *Config) applyLoadedPack() error {
	p := c.LoadedPack
	if p == nil {
		return nil
	}
	if err := checkPackCallSites(p); err != nil {
		return fmt.Errorf("pack file %s: %w", c.PackFile, err)
	}
	c.LoadedPackID = p.ID
	c.LoadedCompositions = p.Compositions

	// Prompt-level evals override pack-level ones by id. Prompts are taken in
	// task order so two prompts sharing an id resolve the same way every run.
	defs := evals.Values(p.Evals)
	tasks := slices.Sorted(maps.Keys(p.Prompts))
	for _, task := range tasks {
		if pp := p.Prompts[task]; pp != nil && len(pp.Evals) > 0 {
			defs = evals.ResolveEvals(defs, evals.Values(pp.Evals))
		}
	}
	c.LoadedEvalDefs = defs

	// The config's own prompt configs win: a task they set keeps its key.
	for _, task := range tasks {
		if pp := p.Prompts[task]; pp != nil && pp.Provider != "" {
			if c.LoadedPromptProviders == nil {
				c.LoadedPromptProviders = map[string]string{}
			}
			if _, own := c.LoadedPromptProviders[task]; !own {
				c.LoadedPromptProviders[task] = pp.Provider
			}
		}
	}
	return nil
}

// checkPackCallSites reports a prompt or composition step in p that names a
// provider key p does not declare in requires.providers, or declares with a
// role other than llm. That is the pack contradicting itself, whatever host
// runs it; whether this config binds each key is the engine's check.
func checkPackCallSites(p *prompt.Pack) error {
	sites := prompt.CallSites(p)
	if len(sites) == 0 {
		return nil
	}
	reqs, err := prompt.ResolveRequirements(p)
	if err != nil {
		return err
	}
	declared := make(map[string]string, len(reqs))
	for _, r := range reqs {
		declared[r.Key] = r.Role
	}
	var problems []string
	for _, site := range sites {
		role, ok := declared[site.Key]
		switch {
		case !ok:
			problems = append(problems, fmt.Sprintf(
				"%s names provider %q, which the pack does not declare in requires.providers", site.Site, site.Key))
		case role != prompt.RequirementRoleLLM:
			problems = append(problems, fmt.Sprintf(
				"%s names provider %q, which the pack declares with role %q; a prompt or step runs on an llm provider",
				site.Site, site.Key, role))
		}
	}
	if len(problems) > 0 {
		return fmt.Errorf("call sites name undeclared providers:\n  - %s", strings.Join(problems, "\n  - "))
	}
	return nil
}

// RunEvalDefs returns the eval definitions a run uses: LoadedEvalDefs, with
// the config's own pack_evals over them by id.
func (c *Config) RunEvalDefs() []evals.EvalDef {
	defs := slices.Clone(c.LoadedEvalDefs)
	if len(c.PackEvals) > 0 {
		defs = evals.ResolveEvals(defs, c.PackEvals)
	}
	return defs
}

// RunCompositions returns the compositions a run can use: LoadedCompositions,
// with the config's own CompositionSpecs over them by name.
func (c *Config) RunCompositions() map[string]*composition.Composition {
	if c == nil {
		return nil
	}
	if len(c.LoadedCompositions) == 0 {
		return c.CompositionSpecs
	}
	out := make(map[string]*composition.Composition, len(c.LoadedCompositions)+len(c.CompositionSpecs))
	maps.Copy(out, c.LoadedCompositions)
	maps.Copy(out, c.CompositionSpecs)
	return out
}
