package results_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/promptarena/v2/arena/engine"
	"github.com/AltairaLabs/promptarena/v2/arena/results"
	"github.com/AltairaLabs/promptarena/v2/arena/results/csv"
	jsonrepo "github.com/AltairaLabs/promptarena/v2/arena/results/json"
	"github.com/AltairaLabs/promptarena/v2/arena/results/junit"
	"github.com/AltairaLabs/promptarena/v2/arena/results/markdown"
)

// Every report tells an inconclusive run from a failed one.
func TestReports_InconclusiveIsNotAFailure(t *testing.T) {
	pass := engine.RunResult{RunID: "r1", ScenarioID: "ok", ProviderID: "p", Region: "default",
		ConversationAssertions: engine.AssertionsSummary{Passed: true}}
	timeout := pass
	timeout.RunID, timeout.ScenarioID, timeout.Error, timeout.Inconclusive = "r2", "timeout", "provider 503", true
	judge := pass
	judge.RunID, judge.ScenarioID, judge.Inconclusive = "r3", "judge", true
	judge.ConversationAssertions = engine.AssertionsSummary{Failed: 1, Total: 1}
	fail := judge
	fail.RunID, fail.ScenarioID, fail.Inconclusive = "r4", "bad", false
	runs := []engine.RunResult{pass, timeout, judge, fail}

	summary := results.NewSummaryBuilder("c").BuildSummary(runs)
	assert.Equal(t, []int{1, 1, 2}, []int{summary.Passed, summary.Failed, summary.Inconclusive})

	dir := t.TempDir()
	repo := jsonrepo.NewJSONResultRepository(dir)
	require.NoError(t, repo.SaveResults(runs))
	require.NoError(t, repo.SaveSummary(summary))
	index, err := repo.GetSummary()
	require.NoError(t, err)
	assert.EqualValues(t, 2, index["inconclusive"])
	assert.EqualValues(t, 3, index["errors"], "errors still counts every run that did not pass")
	var saved map[string]interface{}
	raw, err := os.ReadFile(filepath.Join(dir, "r2.json"))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, &saved))
	assert.Equal(t, true, saved["inconclusive"])

	xmlPath := filepath.Join(dir, "junit.xml")
	require.NoError(t, junit.NewJUnitResultRepository(xmlPath).SaveResults(runs))
	xml, err := os.ReadFile(xmlPath)
	require.NoError(t, err)
	assert.Contains(t, string(xml), `tests="4" failures="1" errors="2"`)
	assert.Contains(t, string(xml), `type="Inconclusive"`)

	mdRepo := markdown.NewMarkdownResultRepositoryWithConfig(dir, markdown.CreateMarkdownConfigFromDefaults(nil))
	mdPath := filepath.Join(dir, "results.md")
	mdRepo.SetOutputFile(mdPath)
	require.NoError(t, mdRepo.SaveResults(runs))
	md, err := os.ReadFile(mdPath)
	require.NoError(t, err)
	for _, want := range []string{
		"| Failed | 1 ❌ |", "| Inconclusive | 2 ⚠️ |", "| p | timeout | default | ⚠️ Inconclusive |",
		"### ⚠️ timeout → p (default)", "### ❌ bad → p (default)",
	} {
		assert.Contains(t, string(md), want)
	}
	assert.NotContains(t, string(md), "### ❌ timeout")

	require.NoError(t, csv.NewRepository(dir).SaveResults(runs))
	table, err := os.ReadFile(filepath.Join(dir, csv.FileName))
	require.NoError(t, err)
	assert.Contains(t, string(table), "passed,skipped,inconclusive,stop_reason")
	assert.Contains(t, string(table), "r2,timeout,p,default,false,false,true,")
}
