package turnexecutors

import (
	"context"

	"github.com/AltairaLabs/PromptKit/runtime/v2/pipeline/stage"
	"github.com/AltairaLabs/PromptKit/runtime/v2/tools"
)

// HeldCalls remembers which step attempt made each call that a conversation's
// composition holds for approval, and the call's own key (RFC 0019). Arena runs
// an approved call itself, and gives it both, so a tool can tell a repeat. The
// turns of a conversation run one after another, so it takes no lock.
type HeldCalls struct {
	origins map[string]tools.CallOrigin // by call ID
}

var _ stage.HoldRecorder = (*HeldCalls)(nil)

// NewHeldCalls returns the held calls of a new conversation.
func NewHeldCalls() *HeldCalls { return &HeldCalls{origins: map[string]tools.CallOrigin{}} }

// RecordHold implements stage.HoldRecorder.
func (h *HeldCalls) RecordHold(_ context.Context, held *tools.PendingToolExecution) error {
	h.origins[held.CallID] = tools.CallOrigin{StepAttempt: held.StepAttempt, CallKey: held.CallKey}
	return nil
}

// WithdrawHold implements stage.HoldRecorder.
func (h *HeldCalls) WithdrawHold(_ context.Context, callID string) { delete(h.origins, callID) }

// origin is caller for the held call callID.
func (h *HeldCalls) origin(callID string, caller tools.CallOrigin) tools.CallOrigin {
	if h != nil {
		caller.StepAttempt, caller.CallKey = h.origins[callID].StepAttempt, h.origins[callID].CallKey
	}
	return caller
}
