package engine

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/AltairaLabs/PromptKit/runtime/v2/evals"
	"github.com/AltairaLabs/PromptKit/runtime/v2/prompt"
	"github.com/AltairaLabs/PromptKit/runtime/v2/providers"
)

// initPromptProviders resolves, once, the provider each prompt that names a
// provider key runs on (RFC 0017), and fails the engine before any run starts
// when a key binds to nothing or to something that cannot hold a conversation.
// Every call to such a prompt then runs there: a scripted turn on its task, a
// workflow state that runs it, and a handoff into that state mid-turn. A
// prompt on the default key runs on the run's provider, as before.
//
// The keys come from the config's LoadedPromptProviders, which a pack_file
// fills and a Go caller can set.
func (e *Engine) initPromptProviders() error {
	keys := e.config.LoadedPromptProviders
	var binding evals.ProviderBinding
	if e.evalOrchestrator != nil {
		binding = e.evalOrchestrator.providerBinding
	}

	var problems []string
	resolved := map[string]providers.Provider{}
	for _, task := range slices.Sorted(maps.Keys(keys)) {
		key := keys[task]
		if !prompt.IsNamedProviderKey(key) {
			continue
		}
		site := prompt.CallSite{
			Site: fmt.Sprintf("prompt %q", task), Key: key,
			NeedsTools: e.promptNeedsTools(task),
		}
		if msg := checkCallSite(site, binding); msg != "" {
			problems = append(problems, msg)
			continue
		}
		prov, err := binding.LLM(key)
		if err != nil { // unreachable: checkCallSite has just resolved the same key
			return fmt.Errorf("%s: provider %q: %w", site.Site, key, err)
		}
		resolved[task] = prov
	}
	if len(problems) > 0 {
		return fmt.Errorf("prompts cannot resolve their providers:\n  - %s", strings.Join(problems, "\n  - "))
	}
	if len(resolved) > 0 {
		e.promptCallProviders = resolved
	}
	return nil
}

// promptNeedsTools reports whether a call to task's prompt can be offered
// tools, by PromptKit's rule for a call site (prompt.CallSites): the prompt
// declares allowed tools, or a workflow state runs it, which is offered the
// transition tool and reached by a handoff with that call in its history.
func (e *Engine) promptNeedsTools(task string) bool {
	if spec := e.config.WorkflowSpec; spec != nil {
		for _, state := range spec.States {
			if state != nil && state.PromptTask == task {
				return true
			}
		}
	}
	if e.promptRegistry == nil {
		return false
	}
	cfg, err := e.promptRegistry.LoadConfig(task)
	return err == nil && cfg != nil && len(cfg.Spec.AllowedTools) > 0
}
