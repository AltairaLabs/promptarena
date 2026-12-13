package turnexecutors

import (
	"context"

	"github.com/AltairaLabs/PromptKit/runtime/v2/pipeline/stage"
	"github.com/AltairaLabs/PromptKit/runtime/v2/prompt"
	"github.com/AltairaLabs/PromptKit/runtime/v2/providers"
)

// runProvider is the run's own provider: what a call on the default provider
// key runs on.
func (r *TurnRequest) runProvider() providers.Provider {
	if r.RunProvider != nil {
		return r.RunProvider
	}
	return r.Provider
}

// workflowResolver is what the runtime asks of a workflow resolver: the
// handoff, and the tool-call bookkeeping it type-asserts for separately.
type workflowResolver interface {
	stage.WorkflowStateResolver
	stage.ToolCallRecorder
	stage.ToolCallLimiter
	stage.ToolCallReserver
}

// stateProviderResolver makes a mid-turn handoff run the destination state
// on its prompt's provider (RFC 0017: a state inherits its prompt's), as the
// SDK's resolver does. A destination whose prompt names no provider key runs
// on the run's provider, so a turn that started on a state with its own
// provider switches back.
type stateProviderResolver struct {
	workflowResolver
	req    *TurnRequest
	params prompt.CallParams
}

// withStateProviders wraps resolver so its handoffs carry the destination
// prompt's provider, with params, the turn's own sampling parameters. It
// returns resolver unchanged when no prompt names a provider key, or when
// resolver lacks the tool-call bookkeeping a wrapper must pass through.
func withStateProviders(
	resolver stage.WorkflowStateResolver, req *TurnRequest, params prompt.CallParams,
) stage.WorkflowStateResolver {
	inner, ok := resolver.(workflowResolver)
	if !ok || len(req.PromptCallProviders) == 0 {
		return resolver
	}
	return &stateProviderResolver{workflowResolver: inner, req: req, params: params}
}

// ResolveCurrentState implements stage.WorkflowStateResolver.
func (r *stateProviderResolver) ResolveCurrentState(ctx context.Context) (stage.Handoff, error) {
	h, err := r.workflowResolver.ResolveCurrentState(ctx)
	if err != nil || !h.Valid || h.PromptTask == "" || h.Call != nil {
		return h, err
	}
	prov := r.req.PromptCallProviders[h.PromptTask]
	if prov == nil {
		prov = r.req.runProvider()
	}
	h.Call = &stage.HandoffCall{Provider: prov, Params: r.params}
	return h, nil
}
