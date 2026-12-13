package engine

import (
	"maps"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"
)

// clockKit is the handoff kit with prompts that read the clock: intake renders
// the date, the specialist (reached by a mid-turn handoff) the weekday and the
// full time.
func clockKit(t *testing.T) string {
	t.Helper()
	dir := writeHandoffKit(t, `  system_template: "Specialist. {{current_weekday}} {{current_time}}"
`)
	replaceInKitFile(t, dir, "prompts/intake.yaml",
		`"You are intake for {{company}}."`, `"You are intake for {{company}} on {{current_date}}."`)
	return dir
}

// pinDefaultsNow sets spec.defaults.now in the kit's arena config.
func pinDefaultsNow(t *testing.T, dir, now string) {
	t.Helper()
	replaceInKitFile(t, dir, "config.arena.yaml", "spec:\n  prompt_configs:",
		"spec:\n  defaults:\n    now: "+now+"\n  prompt_configs:")
}

// spec.defaults.now pins the clock every prompt reads: the scripted turn's
// prompt and the workflow state the turn hands off to. The values keep the
// timestamp's own offset, so the run renders the same on any machine.
func TestClockVariables_DefaultsNowPinsRenderedPrompts(t *testing.T) {
	dir := clockKit(t)
	pinDefaultsNow(t, dir, `"2025-03-14T09:30:00+02:00"`)

	prompts, result := runHandoffKit(t, dir)
	require.Empty(t, result.Error)
	assert.Equal(t, []string{
		"You are intake for Acme on 2025-03-14.",
		"Specialist. Friday 2025-03-14T09:30:00+02:00",
	}, prompts)
}

// A scenario's now wins over spec.defaults.now.
func TestClockVariables_ScenarioNowOverridesDefaults(t *testing.T) {
	dir := clockKit(t)
	pinDefaultsNow(t, dir, `"2025-03-14T09:30:00+02:00"`)
	replaceInKitFile(t, dir, "scenarios/escalate.scenario.yaml", "  task_type: intake\n",
		"  task_type: intake\n  now: 2024-02-29T23:15:00Z\n")

	prompts, result := runHandoffKit(t, dir)
	require.Empty(t, result.Error)
	assert.Equal(t, []string{
		"You are intake for Acme on 2024-02-29.",
		"Specialist. Thursday 2024-02-29T23:15:00Z",
	}, prompts)
}

// A variable the scenario sets wins over the clock.
func TestClockVariables_ScenarioVariableOutranksClock(t *testing.T) {
	dir := clockKit(t)
	pinDefaultsNow(t, dir, `"2025-03-14T09:30:00+02:00"`)
	replaceInKitFile(t, dir, "scenarios/escalate.scenario.yaml", "    company: Acme\n",
		"    company: Acme\n    current_date: the first day of spring\n")

	prompts, result := runHandoffKit(t, dir)
	require.Empty(t, result.Error)
	require.NotEmpty(t, prompts)
	assert.Equal(t, "You are intake for Acme on the first day of spring.", prompts[0])
}

// Without an override the prompt gets the wall clock's date: a real date, not
// an empty value or the literal placeholder.
func TestClockVariables_WallClockWithoutOverride(t *testing.T) {
	dir := clockKit(t)
	before := time.Now()

	prompts, result := runHandoffKit(t, dir)
	require.Empty(t, result.Error)
	require.NotEmpty(t, prompts)

	const prefix = "You are intake for Acme on "
	require.Contains(t, prompts[0], prefix)
	date := prompts[0][len(prefix) : len(prompts[0])-1]
	got, err := time.ParseInLocation("2006-01-02", date, time.Local)
	require.NoError(t, err, "rendered %q", prompts[0])
	after := time.Now()
	day := func(t time.Time) string { return t.Format("2006-01-02") }
	assert.Contains(t, []string{day(before), day(after)}, day(got))
}

func TestFixedNow_Precedence(t *testing.T) {
	defaults := time.Date(2025, 3, 14, 9, 30, 0, 0, time.UTC)
	scenario := time.Date(2024, 2, 29, 0, 0, 0, 0, time.UTC)
	cfg := &arenaconfig.Config{Defaults: arenaconfig.Defaults{Now: &defaults}}

	assert.Nil(t, fixedNow(nil, nil))
	assert.Nil(t, fixedNow(&arenaconfig.Config{}, &arenaconfig.Scenario{}))
	assert.Equal(t, defaults, *fixedNow(cfg, &arenaconfig.Scenario{}))
	assert.Equal(t, scenario, *fixedNow(cfg, &arenaconfig.Scenario{Now: &scenario}))
	assert.Equal(t, scenario, *fixedNow(nil, &arenaconfig.Scenario{Now: &scenario}))
}

// The duplex pipeline's variables carry the clock beneath region and metadata.
func TestDuplexMergedVariables_IncludeClock(t *testing.T) {
	now := time.Date(2025, 3, 14, 9, 30, 0, 0, time.UTC)
	de := &DuplexConversationExecutor{}
	vars := de.buildMergedVariables(&ConversationRequest{
		Config:   &arenaconfig.Config{Defaults: arenaconfig.Defaults{Now: &now}},
		Scenario: &arenaconfig.Scenario{},
		Region:   "eu",
		Metadata: map[string]string{"current_year": "1999"},
	})
	assert.Equal(t, "2025-03-14", vars["current_date"])
	assert.Equal(t, "March", vars["current_month"])
	assert.Equal(t, "eu", vars["region"])
	assert.Equal(t, "1999", vars["current_year"], "request metadata outranks the clock")
}

// An interactive session's turns and its early system prompt read the same
// clock, under the session's own variables.
func TestInteractiveSession_TurnVarsIncludeClock(t *testing.T) {
	now := time.Date(2025, 3, 14, 9, 30, 0, 0, time.UTC)
	s := &InteractiveSession{
		engine:     &Engine{config: &arenaconfig.Config{Defaults: arenaconfig.Defaults{Now: &now}}},
		scenario:   &arenaconfig.Scenario{ID: "interactive"},
		promptVars: map[string]string{"current_hour": "noon", "tone": "warm"},
	}
	vars := s.turnVars()
	assert.Equal(t, "2025-03-14", vars["current_date"])
	assert.Equal(t, "Friday", vars["current_weekday"])
	assert.Equal(t, "noon", vars["current_hour"], "a session variable outranks the clock")
	assert.Equal(t, "warm", vars["tone"])
	assert.NotContains(t, s.promptVars, "current_date", "the session's own variables are not modified")
}

// A now that is not an RFC 3339 timestamp fails the load rather than running
// on the wall clock.
func TestClockVariables_InvalidNowFailsTheLoad(t *testing.T) {
	dir := clockKit(t)
	pinDefaultsNow(t, dir, `"next tuesday"`)

	_, err := NewEngineFromConfigFile(filepath.Join(dir, "config.arena.yaml"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "next tuesday")
}

// clockVarNames are the variables PromptKit's TimeProvider supplies.
var clockVarNames = []string{
	"current_time", "current_date", "current_year", "current_month", "current_weekday", "current_hour",
}

// withoutClockVars returns vars without the clock variables, or nil when
// nothing else is left, for tests about the other variables a turn has.
func withoutClockVars(vars map[string]string) map[string]string {
	out := maps.Clone(vars)
	for _, name := range clockVarNames {
		delete(out, name)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// clockVariables supplies exactly the TimeProvider's variables, so a run sees
// every one PromptKit documents.
func TestClockVariables_SuppliesEveryTimeProviderVariable(t *testing.T) {
	now := time.Date(2025, 3, 14, 9, 30, 0, 0, time.UTC)
	vars := clockVariables(&arenaconfig.Config{Defaults: arenaconfig.Defaults{Now: &now}}, nil)
	assert.Equal(t, map[string]string{
		"current_time":    "2025-03-14T09:30:00Z",
		"current_date":    "2025-03-14",
		"current_year":    "2025",
		"current_month":   "March",
		"current_weekday": "Friday",
		"current_hour":    "09",
	}, vars)
}
