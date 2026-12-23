package engine

import (
	"os"
	"testing"

	"github.com/AltairaLabs/promptarena/v2/arena/internal/fakemcp"
)

// TestMain lets the test binary stand in for an MCP server.
func TestMain(m *testing.M) {
	fakemcp.RunIfRequested()
	os.Exit(m.Run())
}
