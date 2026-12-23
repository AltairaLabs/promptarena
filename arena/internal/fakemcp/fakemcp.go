// Package fakemcp is a small MCP server for tests: a shop app with state,
// speaking JSON-RPC over stdio. A test runs it as a real process by calling
// RunIfRequested from TestMain and starting its own binary with Env set.
//
//nolint:goconst // the protocol's field names read better in place
package fakemcp

import (
	"bufio"
	"encoding/json"
	"io"
	"maps"
	"os"
)

// Env makes the test binary serve instead of testing. Its value picks a
// variant.
const Env = "PROMPTARENA_FAKE_MCP"

// Variants.
const (
	Full = "full"
	// NoState has no state tools.
	NoState = "no-state"
	// NoTools lists no tools at all, and ListFails can't list them.
	NoTools   = "no-tools"
	ListFails = "list-fails"
	// AsksEarly asks the user something as soon as it is connected.
	AsksEarly = "asks-early"
	// OddCancel answers a canceled purchase in a shape of its own.
	OddCancel = "odd-cancel"
)

// Pixel is the image the screenshot tool returns, in base64.
const Pixel = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg=="

// RunIfRequested serves on stdin and stdout, then exits, when Env is set.
func RunIfRequested() {
	if variant := os.Getenv(Env); variant != "" {
		Serve(os.Stdin, os.Stdout, variant)
		os.Exit(0)
	}
}

type message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   any             `json:"error,omitempty"`
}

type server struct {
	in      *bufio.Scanner
	out     *json.Encoder
	variant string
	state   map[string]any
}

const maxLine = 1 << 20

// Serve answers requests from in until it ends.
func Serve(in io.Reader, out io.Writer, variant string) {
	s := &server{in: bufio.NewScanner(in), out: json.NewEncoder(out), variant: variant, state: map[string]any{}}
	s.in.Buffer(nil, maxLine)
	for {
		m, ok := s.read()
		if !ok {
			return
		}
		if len(m.ID) == 0 {
			if variant == AsksEarly && m.Method == "notifications/initialized" {
				s.ask("early", "Please sign in", nil)
			}
			continue // a notification
		}
		if m.Method == "" {
			continue // an answer nothing waits for
		}
		_ = s.out.Encode(s.reply(m))
	}
}

func (s *server) reply(m *message) message {
	reply := message{JSONRPC: "2.0", ID: m.ID}
	switch m.Method {
	case "initialize":
		reply.Result = map[string]any{
			"protocolVersion": "2025-06-18", "capabilities": map[string]any{"tools": map[string]any{}},
			"serverInfo": map[string]any{"name": "fake-shop", "version": "1"},
		}
	case "ping":
		reply.Result = map[string]any{}
	case "tools/list":
		if s.variant == ListFails {
			reply.Error = map[string]any{"code": -32603, "message": "can't list tools"}
			break
		}
		reply.Result = map[string]any{"tools": s.tools()}
	case "tools/call":
		if reply.Result = s.call(m.Params); reply.Result == nil {
			reply.Error = map[string]any{"code": -32602, "message": "x must be a number"}
		}
	default:
		reply.Error = map[string]any{"code": -32601, "message": "method not found"}
	}
	return reply
}

func (s *server) read() (*message, bool) {
	for s.in.Scan() {
		var m message
		if json.Unmarshal(s.in.Bytes(), &m) == nil {
			return &m, true
		}
	}
	return nil, false
}

func (s *server) tools() []any {
	if s.variant == NoTools {
		return []any{}
	}
	names := []string{"open_page", "screenshot", "buy", "agree", "read_file", "strict", "broken", "crash", "hidden"}
	if s.variant != NoState {
		names = append(names, "get_client_state", "set_client_state")
	}
	out := make([]any, len(names))
	for i, name := range names {
		out[i] = map[string]any{"name": name, "description": name, "inputSchema": map[string]any{"type": "object"}}
	}
	return out
}

func text(v any) map[string]any {
	data, _ := json.Marshal(v)
	return map[string]any{"content": []any{map[string]any{"type": "text", "text": string(data)}}}
}

func (s *server) call(params json.RawMessage) any {
	var p struct {
		Name string         `json:"name"`
		Args map[string]any `json:"arguments"`
	}
	_ = json.Unmarshal(params, &p)
	switch p.Name {
	case "get_client_state":
		return text(s.state)
	case "set_client_state":
		changes, _ := p.Args["state"].(map[string]any)
		maps.Copy(s.state, changes)
		return text(map[string]any{})
	case "open_page":
		s.state["page"] = p.Args["path"]
		return text(map[string]any{"page": p.Args["path"]})
	case "screenshot":
		return map[string]any{"content": []any{map[string]any{"type": "image", "data": Pixel, "mimeType": "image/png"}}}
	case "buy":
		return s.buy(map[string]any{
			"type": "object", "required": []string{"confirm"},
			"properties": map[string]any{"confirm": map[string]any{"type": "boolean"}},
		})
	case "agree": // a question with nothing to fill in
		return s.buy(nil)
	case "read_file":
		return text(map[string]any{"a": 1})
	case "strict": // reports bad arguments as a protocol error
		return nil
	case "crash":
		os.Exit(1)
	}
	return map[string]any{"isError": true, "content": []any{map[string]any{"type": "text", "text": "no such button"}}}
}

func (s *server) ask(id, question string, schema any) {
	p := map[string]any{"mode": "form", "message": question}
	if schema != nil {
		p["requestedSchema"] = schema
	}
	params, _ := json.Marshal(p)
	_ = s.out.Encode(message{
		JSONRPC: "2.0", ID: json.RawMessage(`"` + id + `"`), Method: "elicitation/create", Params: params,
	})
}

// buy asks the user to confirm before it does anything. With no schema, to
// accept is to confirm.
func (s *server) buy(schema any) any {
	s.ask("ask-1", "Pay 20 pounds?", schema)
	for {
		m, ok := s.read()
		if !ok {
			os.Exit(1)
		}
		if string(m.ID) != `"ask-1"` {
			continue
		}
		answer, _ := m.Result.(map[string]any)
		content, _ := answer["content"].(map[string]any)
		if s.variant == OddCancel && answer["action"] == "cancel" {
			return text(map[string]any{"stopped": true})
		}
		paid := answer["action"] == "accept" && (schema == nil || content["confirm"] == true)
		s.state["paid"] = paid
		return text(map[string]any{"paid": paid})
	}
}
