package clientsim

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/AltairaLabs/PromptKit/runtime/v2/mcp"
	"github.com/AltairaLabs/PromptKit/runtime/v2/tools"
)

// The tools an MCP server offers the test, not the agent, to read and change
// its state. Both are optional.
const (
	// ToolGetState takes no arguments and returns the state as an object.
	ToolGetState = "get_client_state"
	// ToolSetState takes {"state": {...}} and replaces those top-level keys.
	ToolSetState = "set_client_state"
)

// MCP is a client that is an MCP server, such as a browser in a container.
type MCP struct {
	name    string
	conn    mcp.Client
	tools   map[string]bool
	closeFn func() error
}

var _ Client = (*MCP)(nil)

// ConfigureMCP returns the registry option (mcp.RegistryOptions.ConfigureClient)
// a connection to a client needs. ask answers what the server asks the user.
func ConfigureMCP(ask mcp.ElicitationHandler) func(mcp.ServerConfig, *mcp.ClientOptions) {
	return func(_ mcp.ServerConfig, o *mcp.ClientOptions) {
		o.ElicitationHandler = ask
		// A restarted server would have lost its state, and the run would
		// carry on with an empty client.
		o.MaxReconnectAttempts = 0
		// A server whose tools can't be listed would seem to have none, and
		// every call would get its mock result.
		o.EnableGracefulDegradation = false
	}
}

// NewMCP returns the client served over conn. filter, when set, limits the
// tools it answers; closeFn ends the server.
func NewMCP(
	ctx context.Context, name string, conn mcp.Client, filter *mcp.ToolFilter, closeFn func() error,
) (*MCP, error) {
	listed, err := conn.ListTools(ctx)
	if err != nil {
		return nil, fmt.Errorf("client %s: listing its tools: %w", name, err)
	}
	if len(listed) == 0 {
		return nil, Misuse(fmt.Errorf("client %s has no tools", name))
	}
	c := &MCP{name: name, conn: conn, tools: make(map[string]bool, len(listed)), closeFn: closeFn}
	for i := range listed {
		tool := listed[i].Name
		c.tools[tool] = tool == ToolGetState || tool == ToolSetState || filter == nil || filter.Includes(tool)
	}
	return c, nil
}

// Serves reports whether the server has the tool. Its state tools are not the
// agent's to call.
func (c *MCP) Serves(tool string) bool {
	return tool != ToolGetState && tool != ToolSetState && c.tools[tool]
}

// HasState reports whether the server lets the test read its state.
func (c *MCP) HasState() bool { return c.tools[ToolGetState] }

// Call runs a tool on the server.
func (c *MCP) Call(ctx context.Context, tool string, args json.RawMessage) (Result, error) {
	resp, err := c.conn.CallTool(ctx, tool, objectArgs(args))
	var refused *mcp.RPCError
	if errors.As(err, &refused) {
		// The server is up and turned the call down, as for bad arguments.
		return Result{}, &ToolError{Message: refused.Message}
	}
	if err != nil {
		return Result{}, fmt.Errorf("%s: client %s: %w", tool, c.name, err)
	}
	return readResult(ctx, tool, resp)
}

// State reads the server's state; empty when it has no get_client_state.
func (c *MCP) State(ctx context.Context) (map[string]any, error) {
	if !c.HasState() {
		return map[string]any{}, nil
	}
	res, err := c.Call(ctx, ToolGetState, nil)
	if err != nil {
		return nil, err
	}
	if inner := jsonInText(res.Content); inner != nil {
		res.Content = inner
	}
	state, err := decodeArgs(res.Content)
	if err != nil {
		return nil, fmt.Errorf("client %s: %s did not return an object: %w", c.name, ToolGetState, err)
	}
	return cloneMap(state), nil
}

// SetState changes the server's state.
func (c *MCP) SetState(ctx context.Context, changes map[string]any) error {
	if !c.tools[ToolSetState] {
		return fmt.Errorf("client %s has no %s tool, which client.state and client_state need", c.name, ToolSetState)
	}
	args, err := json.Marshal(map[string]any{"state": cloneMap(changes)})
	if err != nil {
		return err
	}
	_, err = c.Call(ctx, ToolSetState, args)
	return err
}

// Close ends the server.
func (c *MCP) Close() error {
	if c.closeFn == nil {
		return nil
	}
	return c.closeFn()
}

func objectArgs(args json.RawMessage) json.RawMessage {
	if len(args) == 0 {
		return json.RawMessage(`{}`)
	}
	return args
}

// readResult reads a server's response as the runtime does for the MCP tools
// an agent calls itself, so images and structured results reach the model the
// same way.
func readResult(ctx context.Context, tool string, resp *mcp.ToolCallResponse) (Result, error) {
	if resp.IsError {
		return Result{}, &ToolError{Message: errorText(resp)}
	}
	reader := tools.NewMCPExecutor(answeredRegistry{resp: resp})
	content, parts, err := reader.ExecuteMultimodal(ctx, &tools.ToolDescriptor{Name: tool, Mode: "mcp"}, nil)
	if err != nil {
		return Result{}, fmt.Errorf("%s: %w", tool, err)
	}
	return Result{Content: content, Parts: parts}, nil
}

// jsonInText returns the JSON a JSON string holds, or nil when content is
// anything else.
func jsonInText(content json.RawMessage) json.RawMessage {
	var text string
	if json.Unmarshal(content, &text) != nil || !json.Valid([]byte(text)) {
		return nil
	}
	return json.RawMessage(text)
}

func errorText(resp *mcp.ToolCallResponse) string {
	var lines []string
	for i := range resp.Content {
		if resp.Content[i].Text != "" {
			lines = append(lines, resp.Content[i].Text)
		}
	}
	switch {
	case len(lines) > 0:
		return strings.Join(lines, "; ")
	case resp.HasStructuredContent():
		return string(resp.StructuredContent)
	}
	return "the tool failed"
}

// answeredRegistry is a registry whose one server has already answered.
type answeredRegistry struct {
	mcp.Registry
	resp *mcp.ToolCallResponse
}

// GetClientForTool returns the client holding the answer.
func (r answeredRegistry) GetClientForTool(context.Context, string) (mcp.Client, error) {
	return answeredClient{resp: r.resp}, nil
}

type answeredClient struct {
	mcp.Client
	resp *mcp.ToolCallResponse
}

// CallTool returns the answer already given.
func (c answeredClient) CallTool(context.Context, string, json.RawMessage) (*mcp.ToolCallResponse, error) {
	return c.resp, nil
}

// Elicit has the persona playing the user answer what the client's server asks
// (mcp.ElicitationHandler). In a scripted turn nobody can, so it declines and
// the run fails.
//
// The server asks while a tool call is running, so this must not wait for
// calls, nor call the server. The tool's timeout waits for the answer.
//
// It may also ask when no tool is running, such as while it starts. With no
// persona to answer, that is declined and the run carries on.
func (s *Session) Elicit(_ context.Context, server string, req mcp.ElicitRequest) (mcp.ElicitResult, error) {
	s.mu.Lock()
	answer, tool, clock := s.answer, s.calling, s.clock
	q := Question{
		Tool: tool, Message: req.Message, CanDecline: true, Schema: req.RequestedSchema, Earlier: slices.Clone(s.earlier),
	}
	s.mu.Unlock()
	clock.pause()
	defer clock.resume()
	if len(q.Schema) == 0 {
		q.Schema = json.RawMessage(`{"type":"object"}`) // nothing to fill in
	}

	asked, err := json.Marshal(map[string]string{"asked": req.Message})
	if err != nil {
		return mcp.ElicitResult{}, err
	}
	e := &Event{Tool: tool, AnsweredBy: AnsweredByPersona, Args: asked}
	defer s.record(e)
	if answer == nil && tool == "" {
		e.Error = "declined: no turn was running"
		return mcp.ElicitResult{Action: mcp.ElicitActionDecline}, nil
	}
	if answer == nil {
		err = s.fail(Misuse(fmt.Errorf(
			"%s: client %s asked the user something, but the turn is scripted, so there is no persona to answer: %q",
			tool, server, req.Message)))
		e.Error = err.Error()
		return mcp.ElicitResult{Action: mcp.ElicitActionDecline}, nil
	}
	reply, err := s.put(answer, &q, asked)
	if errors.Is(err, ErrDeclined) {
		e.Result = declinedAnswer
		return mcp.ElicitResult{Action: mcp.ElicitActionDecline}, nil
	}
	if err != nil {
		e.Error = err.Error()
		return mcp.ElicitResult{Action: mcp.ElicitActionCancel}, nil
	}
	e.Result = reply
	return mcp.ElicitResult{Action: mcp.ElicitActionAccept, Content: reply}, nil
}

// Start gives the client its starting state.
func (s *Session) Start(ctx context.Context, state map[string]any) error {
	if len(state) == 0 {
		return nil
	}
	if err := s.client.SetState(ctx, state); err != nil {
		var toolErr *ToolError
		if errors.As(err, &toolErr) {
			err = fmt.Errorf("client.state: %s", toolErr.Message)
		}
		return Misuse(err)
	}
	return nil
}
