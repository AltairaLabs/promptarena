// Package clientstate provides the client_state eval: what the run's simulated
// client holds, such as the page a browser is on or what is in a cart. It
// reads the client itself, not the transcript, so it catches an agent that
// only says it did something. It has no arena dependencies, so any package
// can register it with a blank import; the host binds the client's state with
// WithState.
package clientstate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"strconv"
	"strings"

	"github.com/AltairaLabs/PromptKit/runtime/v2/evals"
)

// TypeName is the eval type.
const TypeName = "client_state"

// Params.
const (
	paramPath   = "path"
	paramEquals = "equals"
	paramRegex  = "regex"
)

// StateFunc reads the client's current state.
type StateFunc func(context.Context) (map[string]any, error)

type stateKey struct{}

// WithState binds the run's client state to ctx, where the eval reads it.
func WithState(ctx context.Context, read StateFunc) context.Context {
	return context.WithValue(ctx, stateKey{}, read)
}

// Handler is the client_state eval.
//
// Params:
//   - path (string): the value to check, as a dotted path into the state:
//     page, or cart.0.sku for a key of a list's first item.
//   - equals (any JSON value): the value must equal this.
//   - regex (string): the value must match this Go regular expression. A value
//     that isn't text is matched as JSON.
//
// path and one of equals and regex are required.
type Handler struct{}

// Type returns the eval type.
func (h *Handler) Type() string { return TypeName }

// Eval scores 1 when the value matches, and 0 when it does not or is absent.
func (h *Handler) Eval(ctx context.Context, _ *evals.EvalContext, params map[string]any) (*evals.EvalResult, error) {
	path, matches, err := parse(params)
	if err != nil {
		return failed(err), nil
	}
	read, _ := ctx.Value(stateKey{}).(StateFunc)
	if read == nil {
		return failed(errors.New("the scenario has no client block")), nil
	}
	state, err := read(ctx)
	if err != nil {
		return failed(err), nil
	}

	score, explanation := 0.0, path+": not found in the client's state"
	value, found := Lookup(state, path)
	if found {
		text := jsonText(value)
		explanation = fmt.Sprintf("%s is %s", path, text)
		if problem := matches(value, text); problem != "" {
			explanation += problem
		} else {
			score = 1
		}
	}
	return &evals.EvalResult{
		Type: TypeName, Score: &score, MetricValue: &score, Explanation: explanation,
		Details: map[string]any{"path": path, "found": found, "value": value},
	}, nil
}

// parse reads the params. The function it returns says what is wrong with a
// value, or nothing when it matches.
func parse(params map[string]any) (string, func(value any, text string) string, error) {
	path, _ := params[paramPath].(string)
	if path == "" {
		return "", nil, errors.New("path is required")
	}
	want, hasEquals := params[paramEquals]
	expr, hasRegex := params[paramRegex].(string)
	if hasEquals == hasRegex {
		return "", nil, errors.New("set one of equals and regex")
	}
	if hasEquals {
		return path, func(value any, _ string) string {
			if reflect.DeepEqual(normalize(value), normalize(want)) {
				return ""
			}
			return ", want " + jsonText(want)
		}, nil
	}
	re, err := regexp.Compile(expr)
	if err != nil {
		return "", nil, fmt.Errorf("invalid regex: %w", err)
	}
	return path, func(value any, text string) string {
		if s, ok := value.(string); ok {
			text = s
		}
		if re.MatchString(text) {
			return ""
		}
		return ", which does not match " + expr
	}, nil
}

// Lookup returns the value at a dotted path: a key of an object, or an index
// into a list, at each step.
func Lookup(in map[string]any, path string) (any, bool) {
	var v any = in
	for _, key := range strings.Split(path, ".") {
		switch at := v.(type) {
		case map[string]any:
			next, ok := at[key]
			if !ok {
				return nil, false
			}
			v = next
		case []any:
			i, err := strconv.Atoi(key)
			if err != nil || i < 0 || i >= len(at) {
				return nil, false
			}
			v = at[i]
		default:
			return nil, false
		}
	}
	return v, true
}

// normalize gives numbers and maps from YAML, JSON and Go one form to compare.
func normalize(v any) any {
	data, err := json.Marshal(v)
	if err != nil {
		return v
	}
	var out any
	if json.Unmarshal(data, &out) != nil {
		return v
	}
	return out
}

func jsonText(v any) string {
	data, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(data)
}

func failed(err error) *evals.EvalResult {
	return &evals.EvalResult{Type: TypeName, Error: TypeName + ": " + err.Error()}
}

func init() { //nolint:gochecknoinits // handler self-registration, as PromptKit's handlers do
	evals.RegisterDefault(&Handler{})
}
