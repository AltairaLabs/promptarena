package main

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/AltairaLabs/PromptKit/runtime/v2/evals"
	"github.com/AltairaLabs/PromptKit/runtime/v2/types"

	"github.com/AltairaLabs/promptarena/v2/arena/agentkb"
	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"
	asrt "github.com/AltairaLabs/promptarena/v2/arena/assertions"
	"github.com/AltairaLabs/promptarena/v2/arena/engine"
	"github.com/AltairaLabs/promptarena/v2/arena/selftest"
)

// stageCounterexamples runs the turns' assertions over their counterexamples.
const stageCounterexamples = "counterexamples"

const selfTestSession = "assertion-self-test"

// addCounterexampleStage checks that each turn's assertions fail its
// counterexamples. A config that is already invalid can't be built, so it is
// left alone.
func (r *validateJSONReport) addCounterexampleStage(ctx context.Context, filePath string) {
	if len(r.Errors) > 0 {
		r.Notes = append(r.Notes, "counterexamples not checked: fix the problems above first")
		return
	}
	r.Stages = append(r.Stages, stageCounterexamples)
	fail := func(format string, args ...any) {
		r.addError(validateFinding{Stage: stageCounterexamples, Description: fmt.Sprintf(format, args...)})
	}
	cfg, err := arenaconfig.LoadConfig(filePath)
	if err != nil {
		fail("config loading failed: %v", err)
		return
	}
	eng, err := engine.NewEngineFromConfig(cfg)
	if err != nil {
		fail("could not build the engine the assertions run on: %v", err)
		return
	}
	defer func() { _ = eng.Close() }()

	r.SelfTest = runSelfTest(ctx, cfg.LoadedScenarios, newEngineChecker(eng))
	if len(r.SelfTest.Outcomes) == 0 {
		fail("no turn has counterexamples, so nothing shows that the assertions can fail")
		return
	}
	for i := range r.SelfTest.Outcomes {
		o := &r.SelfTest.Outcomes[i]
		switch o.Status {
		case selftest.StatusCaught:
		case selftest.StatusMissed:
			fail("%s: no assertion catches %q", o.Where(), o.Name)
		case selftest.StatusUnchecked:
			fail("%s: no assertion could judge %q: %s", o.Where(), o.Name, strings.Join(o.Reasons, "; "))
		}
	}
	for _, name := range r.SelfTest.NeverFailed {
		r.addWarning(validateFinding{Stage: stageCounterexamples,
			Description: name + " passed every counterexample it judged, so nothing shows that it can fail"})
	}
}

// runSelfTest checks every scenario, in ID order. A scenario with a dataset is
// checked with its first row's values.
func runSelfTest(
	ctx context.Context, scenarios map[string]*arenaconfig.Scenario, checker selftest.Checker,
) *selftest.Report {
	ids := make([]string, 0, len(scenarios))
	for id := range scenarios {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	report := &selftest.Report{Outcomes: []selftest.Outcome{}}
	for _, id := range ids {
		scenario := scenarios[id]
		if scenario.Data != nil && len(scenario.Data.Rows) > 0 {
			scenario = scenario.ForDataRow(scenario.Data.Rows[0])
		}
		report.Run(ctx, scenario, checker)
	}
	return report
}

// engineChecker runs assertions with an engine's judges and providers.
type engineChecker struct {
	eng      *engine.Engine
	registry *evals.EvalTypeRegistry
}

func newEngineChecker(eng *engine.Engine) *engineChecker {
	return &engineChecker{eng: eng, registry: evals.NewEvalTypeRegistry()}
}

// Reads looks the assertion's type up in the eval catalog, through an alias
// and the assertion wrapper.
func (c *engineChecker) Reads(check asrt.AssertionConfig) selftest.Reads {
	evalType := selftest.EvalType(&check)
	if handler, err := c.registry.Get(evalType); err == nil {
		evalType = handler.Type()
	}
	switch reads, _ := agentkb.AssertionReads(evalType); reads {
	case agentkb.ReadsTools:
		return selftest.ReadsTools
	case agentkb.ReadsRun:
		return selftest.ReadsRun
	default:
		return selftest.ReadsReply
	}
}

func (c *engineChecker) Check(
	ctx context.Context, check asrt.AssertionConfig, messages []types.Message,
) asrt.ConversationValidationResult {
	return c.eng.RunTurnCheck(ctx, check, messages, selfTestSession)
}

// printSelfTest lists what caught each counterexample, so an author can see
// whether it was caught for the right reason.
func printSelfTest(r *validateJSONReport) {
	if r.SelfTest == nil || !slices.Contains(r.Stages, stageCounterexamples) {
		return
	}
	fmt.Println("\nCounterexamples:")
	for i := range r.SelfTest.Outcomes {
		o := &r.SelfTest.Outcomes[i]
		switch o.Status {
		case selftest.StatusCaught:
			fmt.Printf("  ✅ %s, %q: caught by %s\n", o.Where(), o.Name, strings.Join(o.CaughtBy, "; "))
		case selftest.StatusMissed:
			fmt.Printf("  ❌ %s, %q: not caught\n", o.Where(), o.Name)
		case selftest.StatusUnchecked:
			fmt.Printf("  ❌ %s, %q: not checked\n", o.Where(), o.Name)
		}
	}
}
