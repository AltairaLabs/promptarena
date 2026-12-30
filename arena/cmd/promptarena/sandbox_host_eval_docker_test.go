//go:build integration_docker

package main

import (
	"encoding/csv"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/promptarena/v2/arena/engine"
	"github.com/AltairaLabs/promptarena/v2/arena/results"
	jsonrepo "github.com/AltairaLabs/promptarena/v2/arena/results/json"
)

// These tests run examples/sandbox-host-eval on the built CLI against real
// Docker: a mock model whose tools run in a sandbox container, scored by a
// program on the host.
//
//	docker pull ghcr.io/altairalabs/codegen-sandbox:latest
//	go test -tags=integration_docker ./arena/cmd/promptarena -run SandboxHostEval -count=1

// runSandboxKit runs a copy of the example that edit may change first. It
// returns the results by scenario, the CSV rows by scenario, and the exit code.
func runSandboxKit(t *testing.T, edit func(dir string)) (map[string]*engine.RunResult, map[string]map[string]string, int) {
	t.Helper()
	tmp := t.TempDir()
	bin, kit, out := filepath.Join(tmp, "promptarena"), filepath.Join(tmp, "kit"), filepath.Join(tmp, "out")
	build, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput()
	require.NoError(t, err, string(build))
	require.NoError(t, os.CopyFS(kit, os.DirFS(filepath.Join("..", "..", "..", "examples", "sandbox-host-eval"))))
	if edit != nil {
		edit(kit)
	}

	cmd := exec.Command(bin, "run", "-c", "config.arena.yaml", "--ci", "--formats", "json,csv", "--out", out)
	cmd.Dir = kit
	log, err := cmd.CombinedOutput()
	t.Logf("%s", log)
	code := 0
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		code = exit.ExitCode()
	} else {
		require.NoError(t, err)
	}

	runs, err := jsonrepo.NewJSONResultRepository(out).LoadResults()
	require.NoError(t, err)
	byScenario := map[string]*engine.RunResult{}
	for i := range runs {
		byScenario[runs[i].ScenarioID] = &runs[i]
	}

	f, err := os.Open(filepath.Join(out, "results.csv"))
	require.NoError(t, err)
	defer func() { _ = f.Close() }()
	records, err := csv.NewReader(f).ReadAll()
	require.NoError(t, err)
	rows := map[string]map[string]string{}
	for _, record := range records[1:] {
		row := map[string]string{}
		for i, column := range records[0] {
			row[column] = record[i]
		}
		rows[row["scenario_id"]] = row
	}
	return byScenario, rows, code
}

// Both runs are scored by a program that reaches into their live container,
// however the run ended, and the containers are gone afterwards.
func TestSandboxHostEval_ScoresEverySessionsContainer(t *testing.T) {
	runs, rows, code := runSandboxKit(t, nil)
	assert.Equal(t, exitCodeFailure, code, "hits-max-rounds is a failed run")
	require.Len(t, runs, 2)

	assert.Empty(t, runs["finishes"].Error)
	assert.Equal(t, "max_rounds", runs["hits-max-rounds"].StopLimit)

	hostPorts := map[string]bool{}
	for id, run := range runs {
		require.Len(t, run.EvalResults, 1, id)
		probe := run.EvalResults[0]
		require.NotNil(t, probe.Score, "%s: %s", id, probe.Error)
		assert.InDelta(t, 1.0, *probe.Score, 1e-9, "%s: %v", id, probe.Details)
		assert.Equal(t, true, probe.Details["container_alive"], "%s: the container is up when the eval starts", id)
		assert.Equal(t, "hello from the agent", probe.Details["file_contents"], id)
		assert.Equal(t, "app-ok", probe.Details["http_body"], id)

		row := rows[id]
		assert.Equal(t, "1", row["eval.sandbox_probe.score"], id)
		assert.Equal(t, "3", row["eval.sandbox_probe.checks_passed"], "%s: metrics are CSV columns", id)
		hostPorts[row["eval.sandbox_probe.host_port"]] = true

		cid, _ := probe.Details["container_id"].(string)
		require.NotEmpty(t, cid, id)
		assert.Eventually(t, func() bool {
			return exec.Command("docker", "inspect", cid).Run() != nil
		}, 20*time.Second, 200*time.Millisecond, "%s: container %s is still there", id, cid)
	}
	assert.Len(t, hostPorts, 2, "parallel runs get their own host ports")
}

// An eval program that can't measure is not a score of 0: a gate that wants a
// low score must not pass.
func TestSandboxHostEval_BrokenProgramDoesNotPassAMaxScoreGate(t *testing.T) {
	for name, script := range map[string]string{
		"exits non-zero":   "#!/bin/sh\necho 'the app never started' >&2\nexit 1\n",
		"returns an error": "#!/bin/sh\necho '{\"error\": \"the app never started\"}'\n",
	} {
		t.Run(name, func(t *testing.T) {
			runs, _, code := runSandboxKit(t, func(dir string) {
				require.NoError(t, os.WriteFile(filepath.Join(dir, "evals", "broken.sh"), []byte(script), 0o755))
				replaceIn(t, filepath.Join(dir, "config.arena.yaml"),
					"    - file: scenarios/hits-max-rounds.scenario.yaml\n", "",
					"      sandbox_probe:\n        command", "      broken_probe:\n        command: evals/broken.sh\n      sandbox_probe:\n        command")
				replaceIn(t, filepath.Join(dir, "scenarios", "finishes.scenario.yaml"), "  turns:\n", `  conversation_assertions:
    - type: assertion
      params:
        eval_type: broken_probe
        max_score: 0.5
  turns:
`)
			})
			assert.NotZero(t, code)
			run := runs["finishes"]
			require.NotNil(t, run)
			assert.False(t, results.RunPassed(run))
			require.Len(t, run.ConversationAssertions.Results, 1)
			assert.False(t, run.ConversationAssertions.Results[0].Passed)
			assert.Contains(t, run.ConversationAssertions.Results[0].Message, "the app never started")
		})
	}
}

// replaceIn replaces each old, new pair in the file, which must hold it once.
func replaceIn(t *testing.T, path string, pairs ...string) {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	for i := 0; i < len(pairs); i += 2 {
		require.Equal(t, 1, strings.Count(string(data), pairs[i]), "%s: %q", path, pairs[i])
	}
	require.NoError(t, os.WriteFile(path, []byte(strings.NewReplacer(pairs...).Replace(string(data))), 0o600))
}
