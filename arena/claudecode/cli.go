package claudecode

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// DumpDirEnv names a directory that, when set, receives one file per call with
// the system prompt, schema, prompt and raw output, for seeing what the model
// was shown.
const DumpDirEnv = "PROMPTARENA_CLAUDE_CODE_DUMP"

// runner runs bin with args and stdin, returning its stdout and stderr.
type runner func(ctx context.Context, bin string, args []string, stdin string) (stdout, stderr []byte, err error)

// execRunner runs the CLI as a child process, in the temp directory so no
// project's CLAUDE.md is picked up, and with no Anthropic API credential in
// its environment, so it always signs in on the subscription.
func execRunner(ctx context.Context, bin string, args []string, stdin string) (stdout, stderr []byte, err error) {
	// bin is the claude executable exec.LookPath found; args are built by this package.
	cmd := exec.CommandContext(ctx, bin, args...) //nolint:gosec // G204: see above
	cmd.Stdin = strings.NewReader(stdin)
	cmd.Dir = os.TempDir()
	cmd.Env = subscriptionEnv(os.Environ())
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err = cmd.Run()
	return out.Bytes(), errOut.Bytes(), err
}

// strippedEnv are the variables that would make `claude -p` use an API key or
// another endpoint instead of the signed-in subscription.
var strippedEnv = []string{"ANTHROPIC_API_KEY=", "ANTHROPIC_AUTH_TOKEN=", "ANTHROPIC_BASE_URL="}

func subscriptionEnv(environ []string) []string {
	env := make([]string, 0, len(environ))
next:
	for _, kv := range environ {
		for _, prefix := range strippedEnv {
			if strings.HasPrefix(kv, prefix) {
				continue next
			}
		}
		env = append(env, kv)
	}
	return env
}

// args are the CLI flags for one call. Claude Code's tools, settings, hooks
// and MCP servers are all off. Sessions are kept, so the next call of the
// conversation can resume this one (sessionStore); resume names the session
// this call continues. --bare is not used: it skips the keychain, which
// subscription sign-in needs.
func (p *Provider) args(systemFile, schema, resume string) []string {
	args := []string{"-p", "--model", p.model, "--system-prompt-file", systemFile, "--tools", "",
		"--output-format", "json", "--setting-sources", "", "--strict-mcp-config"}
	if resume != "" {
		args = append(args, "--resume", resume)
	}
	if p.effort != "" {
		args = append(args, "--effort", p.effort)
	}
	if schema != "" {
		args = append(args, "--json-schema", schema)
	}
	return args
}

// errNotSignedIn marks a failure that a retry will not fix.
var errNotSignedIn = errors.New("the Claude Code CLI is not signed in: run `claude` and sign in, then retry")

// call runs one prediction through the CLI, retrying a failed process with
// backoff.
func (p *Provider) call(ctx context.Context, system, prompt, schema, resume string) (*output, error) {
	sys, err := os.CreateTemp("", "promptarena-claude-code-*.txt")
	if err != nil {
		return nil, fmt.Errorf("claude-code: system prompt file: %w", err)
	}
	defer func() { _ = os.Remove(sys.Name()) }()
	_, werr := sys.WriteString(system)
	if cerr := sys.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		return nil, fmt.Errorf("claude-code: system prompt file: %w", werr)
	}
	args := p.args(sys.Name(), schema, resume)

	var lastErr error
	for attempt := range p.attempts {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return nil, errors.Join(ctx.Err(), lastErr)
			case <-time.After(p.backoff(attempt)):
			}
		}
		stdout, stderr, runErr := p.run(ctx, p.bin, args, prompt)
		out, err := parseOutput(stdout, stderr, runErr)
		if err == nil {
			dump(system, prompt, schema, resume, stdout)
			return out, nil
		}
		lastErr = err
		if errors.Is(err, errNotSignedIn) {
			return nil, err
		}
		if ctx.Err() != nil {
			return nil, errors.Join(ctx.Err(), lastErr)
		}
	}
	return nil, lastErr
}

const errSnippet = 300

// dumpFileMode keeps dump files private: they hold whole prompts.
const dumpFileMode = 0o600

// parseOutput reads one CLI run's JSON result, or says why it failed.
func parseOutput(stdout, stderr []byte, runErr error) (*output, error) {
	out := &output{raw: stdout}
	if err := json.Unmarshal(stdout, out); err != nil {
		if isSignInFailure(string(stdout) + string(stderr)) {
			return nil, errNotSignedIn
		}
		return nil, fmt.Errorf("claude -p: %v: %s %s", runErr, clip(string(stdout)), clip(string(stderr)))
	}
	if out.IsError || runErr != nil {
		if isSignInFailure(out.Result) {
			return nil, fmt.Errorf("%w (%s)", errNotSignedIn, clip(out.Result))
		}
		return nil, fmt.Errorf("claude -p %s: %s", out.Subtype, clip(out.Result))
	}
	return out, nil
}

func isSignInFailure(s string) bool {
	return strings.Contains(s, "/login") || strings.Contains(s, "Not logged in") ||
		strings.Contains(s, "Invalid API key")
}

func clip(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > errSnippet {
		return s[:errSnippet] + "…"
	}
	return s
}

var dumpMu sync.Mutex
var dumpSeq int

// dump writes one call's inputs and output under DumpDirEnv, when it is set.
func dump(system, prompt, schema, resume string, out []byte) {
	dir := os.Getenv(DumpDirEnv)
	if dir == "" {
		return
	}
	dumpMu.Lock()
	dumpSeq++
	n := dumpSeq
	dumpMu.Unlock()
	body := fmt.Sprintf("=== SYSTEM\n%s\n=== SCHEMA\n%s\n=== RESUME\n%s\n=== PROMPT\n%s\n=== OUTPUT\n%s\n",
		system, schema, resume, prompt, out)
	// dir is the user's own debug directory, from DumpDirEnv.
	path := filepath.Join(dir, fmt.Sprintf("call-%04d.txt", n))
	_ = os.WriteFile(path, []byte(body), dumpFileMode) //nolint:gosec // G703: dir is the user's
}

// heartbeat calls beat every interval until the returned stop is called. A
// `claude -p` call returns nothing until it is done, and under parallel load
// one can outlast the pipeline's idle timeout, which would cancel a step that
// is working; beating the idle timer prevents that.
func heartbeat(every time.Duration, beat func()) (stop func()) {
	done := make(chan struct{})
	var once sync.Once
	go func() {
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				beat()
			}
		}
	}()
	return func() { once.Do(func() { close(done) }) }
}
