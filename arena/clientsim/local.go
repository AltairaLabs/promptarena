package clientsim

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"sync"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"
)

// Local is the built-in client: state held in memory, and tools that read and
// set it as the scenario's client block says.
type Local struct {
	tools map[string]arenaconfig.ClientToolConfig

	mu    sync.Mutex
	state map[string]any
}

var _ Client = (*Local)(nil)

// NewLocal returns a client that starts from cfg's state. It never writes to
// cfg, which every run of the scenario shares.
func NewLocal(cfg *arenaconfig.ClientConfig) *Local {
	return &Local{tools: cfg.Tools, state: cloneMap(cfg.State)}
}

// Serves reports whether the scenario says what the tool returns or sets.
func (l *Local) Serves(tool string) bool {
	tc, ok := l.tools[tool]
	return ok && tc.AnsweredBy == ""
}

// Call applies the tool's sets, then resolves its returns. A call that fails
// changes nothing.
func (l *Local) Call(_ context.Context, tool string, args json.RawMessage) (Result, error) {
	if !l.Serves(tool) {
		return Result{}, fmt.Errorf("%s: the client has no such tool", tool)
	}
	argMap, err := decodeArgs(args)
	if err != nil {
		return Result{}, fmt.Errorf("%s: arguments: %w", tool, err)
	}
	tc := l.tools[tool]

	l.mu.Lock()
	defer l.mu.Unlock()
	next := maps.Clone(l.state)
	for key, v := range tc.Sets {
		// Every value reads the state as it was before the call.
		if next[key], err = resolve(v, l.state, argMap); err != nil {
			return Result{}, fmt.Errorf("%s: %w", tool, err)
		}
	}
	returns := tc.Returns
	if returns == nil {
		returns = map[string]any{}
	}
	value, err := resolve(returns, next, argMap)
	if err != nil {
		return Result{}, fmt.Errorf("%s: %w", tool, err)
	}
	content, err := json.Marshal(value)
	if err != nil {
		return Result{}, fmt.Errorf("%s: result: %w", tool, err)
	}
	l.state = next
	res := Result{Content: content}
	for key := range tc.Sets {
		if res.Changed == nil {
			res.Changed = make(map[string]any, len(tc.Sets))
		}
		res.Changed[key] = clone(next[key])
	}
	return res, nil
}

// State returns a copy of the state.
func (l *Local) State(context.Context) (map[string]any, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return cloneMap(l.state), nil
}

// SetState replaces the named top-level keys.
func (l *Local) SetState(_ context.Context, changes map[string]any) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	maps.Copy(l.state, cloneMap(changes))
	return nil
}

// Close does nothing: the client holds only memory.
func (l *Local) Close() error { return nil }

// decodeArgs reads a call's arguments, keeping numbers as written.
func decodeArgs(args json.RawMessage) (map[string]any, error) {
	if len(bytes.TrimSpace(args)) == 0 {
		return nil, nil
	}
	dec := json.NewDecoder(bytes.NewReader(args))
	dec.UseNumber()
	var out map[string]any
	if err := dec.Decode(&out); err != nil {
		return nil, err
	}
	return out, nil
}

// resolve returns a copy of v with every "state." and "args." string replaced
// by the value it names.
func resolve(v any, state, args map[string]any) (any, error) {
	switch v := v.(type) {
	case string:
		return resolveString(v, state, args)
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, item := range v {
			r, err := resolve(item, state, args)
			if err != nil {
				return nil, err
			}
			out[key] = r
		}
		return out, nil
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			r, err := resolve(item, state, args)
			if err != nil {
				return nil, err
			}
			out[i] = r
		}
		return out, nil
	}
	return v, nil
}

func resolveString(s string, state, args map[string]any) (any, error) {
	if path, ok := strings.CutPrefix(s, arenaconfig.ClientStatePrefix); ok {
		return lookup(s, path, state)
	}
	if path, ok := strings.CutPrefix(s, arenaconfig.ClientArgsPrefix); ok {
		return lookup(s, path, args)
	}
	return s, nil
}

func lookup(ref, path string, in map[string]any) (any, error) {
	v, ok := Lookup(in, path)
	if !ok {
		return nil, fmt.Errorf("%s: not found", ref)
	}
	return clone(v), nil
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

func cloneMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for key, v := range m {
		out[key] = clone(v)
	}
	return out
}

func clone(v any) any {
	switch v := v.(type) {
	case map[string]any:
		return cloneMap(v)
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = clone(item)
		}
		return out
	}
	return v
}
