package engine

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/AltairaLabs/PromptKit/runtime/v2/tools"
)

// Execute runs a workflow__transition call on the TransitionExecutor of the
// run the context names, as that run's toolset entry does: the workflow
// capability binds each run's tool to its own TransitionExecutor. Tests of the
// executor's per-run bookkeeping drive it through here.
func (e *workflowTransitionExecutor) Execute(
	ctx context.Context, desc *tools.ToolDescriptor, args json.RawMessage,
) (json.RawMessage, error) {
	runID := runIDFromContext(ctx)
	te := e.TransitionExecutor(runID)
	if te == nil {
		return nil, fmt.Errorf("no active workflow run for scenario %q", runID)
	}
	return te.Execute(ctx, desc, args)
}
