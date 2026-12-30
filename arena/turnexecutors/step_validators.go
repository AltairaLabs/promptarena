package turnexecutors

import (
	"fmt"

	"github.com/AltairaLabs/PromptKit/runtime/v2/composition"
	"github.com/AltairaLabs/PromptKit/runtime/v2/hooks"
	"github.com/AltairaLabs/PromptKit/runtime/v2/logger"
	"github.com/AltairaLabs/PromptKit/runtime/v2/storage"
)

// stepHookRegistries gives each prompt and agent step of the turn's composition
// the hooks it runs, by the same rule as the SDK: the validators of the step's
// own prompt, with the run's tool hooks. A prompt without validators gets nil,
// so its steps run the turn's shared registry. A validator that cannot be
// compiled fails the turn, as an entry prompt's does (see loadGuardrailHooks).
func stepHookRegistries(
	req *TurnRequest, store storage.MediaStorageService,
) (func(promptTask string) *hooks.Registry, error) {
	registries := map[string]*hooks.Registry{}
	if req.PromptRegistry != nil {
		if err := addStepHooks(req, store, req.ActiveComposition.Steps, registries); err != nil {
			return nil, err
		}
	}
	return func(promptTask string) *hooks.Registry { return registries[promptTask] }, nil
}

// addStepHooks adds to registries the hooks of each prompt that steps, and the
// steps nested in them, run and that it does not hold yet.
func addStepHooks(
	req *TurnRequest, store storage.MediaStorageService,
	steps []*composition.Step, registries map[string]*hooks.Registry,
) error {
	for _, step := range steps {
		if step == nil {
			continue
		}
		if err := addStepHooks(req, store, composition.NestedSteps(step), registries); err != nil {
			return err
		}
		if _, done := registries[step.PromptTask]; done || step.PromptTask == "" {
			continue
		}
		// The config, not a rendered template: rendering fails when a required
		// variable comes from the step's input, and the validators would be lost.
		cfg, err := req.PromptRegistry.LoadConfig(step.PromptTask)
		if err != nil {
			logger.Warn("Skipping step guardrails: prompt load failed",
				"step", step.ID, "prompt_task", step.PromptTask, "error", err)
			continue
		}
		validators, err := compileGuardrails(cfg.Spec.Validators, store)
		if err != nil {
			return fmt.Errorf("composition step %q: prompt %q: %w", step.ID, step.PromptTask, err)
		}
		if len(validators) == 0 {
			registries[step.PromptTask] = nil
			continue
		}
		registries[step.PromptTask] = buildHookRegistry(req, validators)
	}
	return nil
}
