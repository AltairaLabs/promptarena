package engine

import (
	"errors"

	"github.com/AltairaLabs/PromptKit/runtime/v2/limits"
)

// StopReasonBudgetExhausted marks a run that stopped at a runtime limit (RFC
// 0020): the tool loop's round limit, a workflow's visit, tool-call or
// wall-time budget, or the cost cap. RunResult.StopLimit names which one.
const StopReasonBudgetExhausted = limits.KindBudgetExhausted

// StopReasonMaxRounds is the round limit's name.
//
// Deprecated: a run stopped at the round limit now reports StopReason
// StopReasonBudgetExhausted with StopLimit "max_rounds" (limits.LimitMaxRounds),
// the value this constant holds.
const StopReasonMaxRounds = limits.LimitMaxRounds

// stopFor classifies a turn error into a machine-readable stop reason and the
// limit it stopped at, so results can separate a run cut off by a limit from
// one that broke. Both are empty when the error is not a stop at a limit.
func stopFor(err error) (reason, limit string) {
	if errors.Is(err, limits.ErrBudgetExhausted) {
		return StopReasonBudgetExhausted, limits.ExhaustedLimit(err)
	}
	return "", ""
}
