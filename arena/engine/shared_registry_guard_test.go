package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// registrationAllowlist names the engine files permitted to call
// RegisterExecutor.
//
// The engine-wide registry is shared by every concurrent run and keys executors
// by name, holding exactly one per name. An executor registered into it once a
// run is underway silently takes ownership of that tool for every run in
// flight. That is how the memory subsystem came to write one run's memories
// into another run's scope.
//
// builder_integration.go registers at engine-init time only. Executors that
// carry a run's state belong in that run's toolset inputs (run_tools.go), or
// are bound by the runtime capability that owns them.
var registrationAllowlist = map[string]bool{
	"builder_integration.go": true,
}

// descriptorAllowlist names the engine files permitted to call Register( on a
// tools.Registry: the config's tools, MCP and A2A tools, all written while the
// engine is built. mcpsource_scope.go writes only for the engine's run-scoped
// sources, opened in NewEngine; a run's own sources (newSessionMCPSourceScope)
// list their tools for that run's toolset instead.
//
// No file may register a descriptor a run then changes: what a run is offered
// is its toolset's, computed by the runtime (tool_catalog.go).
var descriptorAllowlist = map[string]bool{
	"builder_integration.go": true,
	"mcpsource_scope.go":     true,
}

func TestDescriptorRegistrationIsConfinedToInit(t *testing.T) {
	entries, err := os.ReadDir(".")
	require.NoError(t, err)

	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		if descriptorAllowlist[name] {
			continue
		}

		src, readErr := os.ReadFile(filepath.Clean(name))
		require.NoError(t, readErr)

		assert.NotRegexp(t, `(?i)toolreg(istry)?\.Register\(`, string(src),
			"%s registers a tool descriptor outside engine init; the engine registry is shared by "+
				"every concurrent run, and a run's tools are its toolset's (see tool_catalog.go)", name)
	}
}

func TestExecutorRegistrationIsConfinedToInit(t *testing.T) {
	entries, err := os.ReadDir(".")
	require.NoError(t, err)

	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		if registrationAllowlist[name] {
			continue
		}

		src, readErr := os.ReadFile(filepath.Clean(name))
		require.NoError(t, readErr)

		assert.NotContains(t, string(src), "RegisterExecutor(",
			"%s registers a tool executor outside engine init; the engine registry is shared by "+
				"every concurrent run, so per-run executors belong in the run's toolset inputs "+
				"(see run_tools.go)", name)
	}
}

// The per-run builder registers nothing: a run's own executor (its HTTP
// executor) is an input of its toolset, never a registry entry. A single
// `RegisterExecutor` or `Child()` here would reintroduce per-run state on a
// registry.
func TestRunToolsRegistersNothing(t *testing.T) {
	src, err := os.ReadFile(filepath.Clean("run_tools.go"))
	require.NoError(t, err)

	body, found := functionBody(string(src), "func (e *Engine) buildRunTools(")
	require.True(t, found, "could not locate buildRunTools — update this test if it was renamed")

	assert.NotContains(t, body, "Register",
		"buildRunTools must not register anything; a run's executors are its toolset's inputs")
	assert.NotContains(t, body, "Child()",
		"buildRunTools must not take a child registry")
}

// The run path itself must not register: it delegates to buildRunTools, which
// owns the child. This pins the specific regression — registerMemoryForRun used
// to call RegisterExecutor on the shared registry from inside a run.
func TestPerRunFunctionsDoNotRegisterExecutors(t *testing.T) {
	perRunFunctions := map[string]string{
		"execution.go": "func (e *Engine) executeScenarioRun(",
	}

	for file, signature := range perRunFunctions {
		src, err := os.ReadFile(filepath.Clean(file))
		require.NoError(t, err)

		body, found := functionBody(string(src), signature)
		require.True(t, found, "could not locate %q in %s — update this test if it was renamed", signature, file)

		assert.NotContains(t, body, "RegisterExecutor(",
			"%s registers a tool executor per run; a run's executors are its toolset's inputs", signature)
	}
}

// functionBody returns the source between the given function signature and the
// closing brace in column 0 that ends it.
func functionBody(src, signature string) (string, bool) {
	start := strings.Index(src, signature)
	if start < 0 {
		return "", false
	}
	rest := src[start:]
	if end := strings.Index(rest, "\n}\n"); end >= 0 {
		return rest[:end], true
	}
	return rest, true
}
