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
		for _, task := range composition.PromptTasks(step) {
			if err := addTaskHooks(req, store, step.ID, task, registries); err != nil {
				return err
			}
		}
	}
	return nil
}

// addTaskHooks adds to registries the hooks of a prompt that a step runs,
// unless it holds them already.
func addTaskHooks(
	req *TurnRequest, store storage.MediaStorageService,
	stepID, task string, registries map[string]*hooks.Registry,
) error {
	if _, done := registries[task]; done {
		return nil
	}
	// The config, not a rendered template: rendering fails when a required
	// variable comes from the step's input, and the validators would be lost.
	cfg, err := req.PromptRegistry.LoadConfig(task)
	if err != nil {
		logger.Warn("Skipping step guardrails: prompt load failed", "step", stepID, "prompt_task", task, "error", err)
		return nil
	}
	validators, err := compileGuardrails(cfg.Spec.Validators, store)
	if err != nil {
		return fmt.Errorf("composition step %q: prompt %q: %w", stepID, task, err)
	}
	if len(validators) == 0 {
		registries[task] = nil
		return nil
	}
	registries[task] = buildHookRegistry(req, validators)
	return nil
}
