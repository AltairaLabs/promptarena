// Package clientsim simulates the user's side of a conversation: the browser,
// phone or app that serves the client-mode tools an agent calls. A run has one
// Client, with its own state, reached through a Session.
package clientsim

import (
	"context"
	"encoding/json"

	"github.com/AltairaLabs/PromptKit/runtime/v2/types"
)

// Result is what a client tool call returned.
type Result struct {
	// Content is the result as JSON.
	Content json.RawMessage
	// Parts are images, audio or other content the model sees.
	Parts []types.ContentPart
	// Changed holds the state keys the call set, when the client knows them.
	Changed map[string]any
}

// ToolError is a tool that ran and failed, such as a button that isn't on the
// page. The agent is told, as it would be in production; any other error from
// Call is a fault in the test.
type ToolError struct{ Message string }

func (e *ToolError) Error() string { return e.Message }

// Client is the user's side of one run.
type Client interface {
	// Serves reports whether the client answers calls to the named tool.
	Serves(tool string) bool
	// Call runs a tool on the client.
	Call(ctx context.Context, tool string, args json.RawMessage) (Result, error)
	// State returns a copy of the client's state.
	State(ctx context.Context) (map[string]any, error)
	// SetState replaces the top-level keys of the state that changes names.
	SetState(ctx context.Context, changes map[string]any) error
	// Close ends the client.
	Close() error
}
