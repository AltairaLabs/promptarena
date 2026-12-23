// Package clientstate provides the client_state eval: what the run's simulated
// client holds, such as the page a browser is on or what is in a cart. It
// reads the client itself, not the transcript, so it catches an agent that
// only says it did something. It has no arena dependencies, so any package
// can register it with a blank import; the host binds the client's state with
// WithState.
package clientstate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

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
			if equal(Plain(value), Plain(want)) {
				return ""
			}
			return ", want " + jsonText(Plain(want))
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

// Plain returns a copy of v made only of what JSON holds: objects as
// map[string]any, lists as []any, text, numbers, booleans and nil. A time that
// is a whole day, which is what YAML makes of an unquoted date, becomes the
// date. A value JSON can't hold is returned as it is.
func Plain(v any) any {
	switch v := v.(type) {
	case nil, bool, string, json.Number, int, float64:
		return v
	case time.Time:
		if v.Equal(v.Truncate(day)) {
			return v.Format(time.DateOnly)
		}
		return v.Format(time.RFC3339Nano)
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, item := range v {
			out[key] = Plain(item)
		}
		return out
	case map[any]any:
		out := make(map[string]any, len(v))
		for key, item := range v {
			out[fmt.Sprint(key)] = Plain(item)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = Plain(item)
		}
		return out
	}
	data, err := json.Marshal(v)
	if err != nil {
		return v
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var out any
	if dec.Decode(&out) != nil {
		return v
	}
	return out
}

const day = 24 * time.Hour

// equal compares two plain values, numbers by value, so 1 equals 1.0.
func equal(a, b any) bool {
	switch a := a.(type) {
	case map[string]any:
		b, ok := b.(map[string]any)
		return ok && maps.EqualFunc(a, b, equal)
	case []any:
		b, ok := b.([]any)
		return ok && slices.EqualFunc(a, b, equal)
	}
	x, xIsNumber := number(a)
	y, yIsNumber := number(b)
	if xIsNumber || yIsNumber {
		return xIsNumber && yIsNumber && x.Cmp(y) == 0
	}
	return reflect.DeepEqual(a, b)
}

// numberPrecision holds any integer or decimal a tool is likely to use.
const numberPrecision = 256

func number(v any) (*big.Float, bool) {
	switch v.(type) {
	case int, float64, json.Number:
	default:
		return nil, false
	}
	f, ok := new(big.Float).SetPrec(numberPrecision).SetString(fmt.Sprint(v))
	return f, ok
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
