package generate

import (
	"github.com/AltairaLabs/PromptKit/runtime/v2/evals"
	"github.com/AltairaLabs/PromptKit/runtime/v2/packspec"
)

// deprecatedPack is the type of Request.Pack, a field kept for API
// compatibility with v2.10. This file is the pack guard's one allowance in
// this package: Generate reads a pack nowhere else.
type deprecatedPack = packspec.Pack

// evalDefsOf returns the request's eval definitions: EvalDefs, else the
// deprecated Pack's pack-level evals, as v2.10 read them.
func (r *Request) evalDefsOf() []evals.EvalDef {
	if len(r.EvalDefs) > 0 || r.Pack == nil {
		return r.EvalDefs
	}
	return evals.Values(r.Pack.Evals)
}
