package results_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/promptarena/v2/arena/engine"
	"github.com/AltairaLabs/promptarena/v2/arena/results"

	"github.com/AltairaLabs/PromptKit/runtime/v2/evals"
	"github.com/AltairaLabs/PromptKit/runtime/v2/types"
)

func TestSummaryBuilder_BuildSummary_EmptyResults(t *testing.T) {
	builder := results.NewSummaryBuilder("test-config.yaml")

	summary := builder.BuildSummary([]engine.RunResult{})

	assert.NotNil(t, summary)
	assert.Equal(t, 0, summary.TotalTests)
	assert.Equal(t, 0, summary.Passed)
	assert.Equal(t, 0, summary.Failed)
	assert.Equal(t, "test-config.yaml", summary.ConfigFile)
	assert.Empty(t, summary.RunIDs)
}

func TestSummaryBuilder_BuildSummary_WithResults(t *testing.T) {
	testResults := []engine.RunResult{
		{
			RunID:      "run-001",
			PromptPack: "pack-1",
			ScenarioID: "scenario-1",
			ProviderID: "openai",
			Region:     "us-east-1",
			Cost:       types.CostInfo{TotalCost: 0.001, InputTokens: 100, OutputTokens: 50},
			Duration:   2 * time.Second,
			Error:      "", // Success
		},
		{
			RunID:      "run-002",
			PromptPack: "pack-1",
			ScenarioID: "scenario-1",
			ProviderID: "anthropic",
			Region:     "us-west-2",
			Cost:       types.CostInfo{TotalCost: 0.002, InputTokens: 120, OutputTokens: 60},
			Duration:   3 * time.Second,
			Error:      "test error", // Failure
		},
		{
			RunID:      "run-003",
			PromptPack: "pack-2",
			ScenarioID: "scenario-2",
			ProviderID: "openai",
			Region:     "eu-west-1",
			Cost:       types.CostInfo{TotalCost: 0.0015, InputTokens: 110, OutputTokens: 55},
			Duration:   2500 * time.Millisecond,
			Error:      "",                                                                                      // Success
			Violations: []types.ValidationError{{Type: "test", Tool: "validator", Detail: "validation failed"}}, // But has violations
			Messages: []types.Message{{
				Meta: map[string]interface{}{
					"assertions": map[string]interface{}{
						"passed": false, // Assertions failed, so this should count as a failure
						"total":  1,
					},
				},
			}},
		},
	}

	builder := results.NewSummaryBuilder("test-config.yaml")
	summary := builder.BuildSummary(testResults)

	// Test counts
	assert.Equal(t, 3, summary.TotalTests)
	assert.Equal(t, 1, summary.Passed)  // Only run-001 is truly successful
	assert.Equal(t, 2, summary.Failed)  // run-002 has error, run-003 has violations
	assert.Equal(t, 0, summary.Errors)  // Arena doesn't distinguish errors from failures
	assert.Equal(t, 0, summary.Skipped) // Arena doesn't have skipped tests

	// Test performance metrics
	expectedTotalCost := 0.001 + 0.002 + 0.0015
	assert.InDelta(t, expectedTotalCost, summary.TotalCost, 0.0001)
	assert.InDelta(t, expectedTotalCost/3, summary.AverageCost, 0.0001)
	expectedTotalTokens := (100 + 50) + (120 + 60) + (110 + 55)
	assert.Equal(t, expectedTotalTokens, summary.TotalTokens)
	expectedTotalDuration := 2*time.Second + 3*time.Second + 2500*time.Millisecond
	assert.Equal(t, expectedTotalDuration, summary.TotalDuration)

	// Test metadata extraction
	assert.Equal(t, []string{"run-001", "run-002", "run-003"}, summary.RunIDs)
	assert.ElementsMatch(t, []string{"pack-1", "pack-2"}, summary.PromptPacks)
	assert.ElementsMatch(t, []string{"scenario-1", "scenario-2"}, summary.Scenarios)
	assert.ElementsMatch(t, []string{"openai", "anthropic"}, summary.Providers)
	assert.ElementsMatch(t, []string{"us-east-1", "us-west-2", "eu-west-1"}, summary.Regions)
}

func TestCountResultsByStatus(t *testing.T) {
	testResults := []engine.RunResult{
		{Error: "", Violations: []types.ValidationError{}},           // Success - no error, no violations
		{Error: "test error", Violations: []types.ValidationError{}}, // Failure - error
		{
			// Failure - violations with failing assertions
			Error:      "",
			Violations: []types.ValidationError{{Type: "test"}},
			Messages: []types.Message{{
				Meta: map[string]interface{}{
					"assertions": map[string]interface{}{
						"passed": false,
						"total":  1,
					},
				},
			}},
		},
		{Error: "another error", Violations: []types.ValidationError{{Type: "test"}}}, // Failure - both
		{Error: "", Violations: []types.ValidationError{}},                            // Success - no error, no violations
	}

	passed, failed := results.CountResultsByStatus(testResults)

	assert.Equal(t, 2, passed)
	assert.Equal(t, 3, failed)
}

func TestCountResultsByStatus_SkippedNotCountedAsPassed(t *testing.T) {
	// A skipped run (e.g. a transient provider error that was deliberately
	// skipped) produced no result. It must NOT be counted as a clean pass —
	// that is the false-green that hides aborted runs. It is also not a hard
	// failure; it belongs in its own skipped bucket.
	testResults := []engine.RunResult{
		{Error: "", Skipped: true, SkipReason: "provider returned 503"},
	}

	passed, failed := results.CountResultsByStatus(testResults)

	assert.Equal(t, 0, passed, "a skipped run must not be counted as passed")
	assert.Equal(t, 0, failed, "a transient skip is not a hard failure")
}

func TestSummaryBuilder_BuildSummary_SkippedSurfaced(t *testing.T) {
	testResults := []engine.RunResult{
		{RunID: "r1", ScenarioID: "s1", ProviderID: "openai", Error: ""},                        // pass
		{RunID: "r2", ScenarioID: "s1", ProviderID: "openai", Skipped: true, SkipReason: "503"}, // skipped
	}

	summary := results.NewSummaryBuilder("c.yaml").BuildSummary(testResults)

	assert.Equal(t, 1, summary.Passed, "only the non-skipped run passed")
	assert.Equal(t, 0, summary.Failed)
	assert.Equal(t, 1, summary.Skipped, "the skipped run must be surfaced as skipped, not passed")
}

func TestCountResultsByStatus_ViolationsWithPassingAssertions(t *testing.T) {
	// Tests the guardrail scenario: violations exist but assertions passed (guardrail_triggered)
	testResults := []engine.RunResult{
		{
			// Success - violations exist but all assertions passed (expected guardrail trigger)
			Error:      "",
			Violations: []types.ValidationError{{Type: "banned_words"}},
			Messages: []types.Message{{
				Meta: map[string]interface{}{
					"assertions": map[string]interface{}{
						"passed": true,
						"total":  1,
					},
				},
			}},
		},
		{
			// Success - violations with passing conversation-level assertions
			Error:      "",
			Violations: []types.ValidationError{{Type: "length"}},
			ConversationAssertions: engine.AssertionsSummary{
				Passed: true,
				Total:  1,
			},
		},
	}

	passed, failed := results.CountResultsByStatus(testResults)

	assert.Equal(t, 2, passed)
	assert.Equal(t, 0, failed)
}

func TestCountResultsByStatus_ConversationAssertionFailureWithoutViolations(t *testing.T) {
	// Regression for #39: a run that completes cleanly (no Error, no
	// Violations) but whose conversation-level assertions FAILED must count as
	// failed, not passed. Previously the len(Violations)==0 short-circuit
	// returned "passed" without ever consulting the assertion outcome, producing
	// a false green (e.g. "100% Success" over two failed assertions).
	testResults := []engine.RunResult{
		{
			Error:      "",
			Violations: nil,
			ConversationAssertions: engine.AssertionsSummary{
				Passed: false,
				Failed: 2,
				Total:  2,
			},
		},
	}

	passed, failed := results.CountResultsByStatus(testResults)

	assert.Equal(t, 0, passed, "a clean-completing run with failed conversation assertions must not pass")
	assert.Equal(t, 1, failed)
}

func TestRunPassed(t *testing.T) {
	tests := []struct {
		name   string
		result engine.RunResult
		want   bool
	}{
		{
			name:   "clean completion, no assertions",
			result: engine.RunResult{Error: "", Violations: nil},
			want:   true,
		},
		{
			name:   "provider error",
			result: engine.RunResult{Error: "boom"},
			want:   false,
		},
		{
			name: "failed conversation assertions, no violations (#39)",
			result: engine.RunResult{
				ConversationAssertions: engine.AssertionsSummary{Total: 2, Failed: 2, Passed: false},
			},
			want: false,
		},
		{
			name: "passing conversation assertions",
			result: engine.RunResult{
				ConversationAssertions: engine.AssertionsSummary{Total: 2, Passed: true},
			},
			want: true,
		},
		{
			name: "violations with no assertions are unexpected",
			result: engine.RunResult{
				Violations: []types.ValidationError{{Type: "banned_words"}},
			},
			want: false,
		},
		{
			name: "violations accounted for by passing assertions (expected guardrail)",
			result: engine.RunResult{
				Violations:             []types.ValidationError{{Type: "banned_words"}},
				ConversationAssertions: engine.AssertionsSummary{Total: 1, Passed: true},
			},
			want: true,
		},
		{
			name: "failing turn-level assertion in message meta",
			result: engine.RunResult{
				Messages: []types.Message{{
					Meta: map[string]interface{}{
						"assertions": map[string]interface{}{"passed": false, "total": 1},
					},
				}},
			},
			want: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, results.RunPassed(&tt.result))
		})
	}
}

func TestCalculatePerformanceMetrics(t *testing.T) {
	testResults := []engine.RunResult{
		{
			Cost:     types.CostInfo{TotalCost: 0.001, InputTokens: 100, OutputTokens: 50},
			Duration: 2 * time.Second,
		},
		{
			Cost:     types.CostInfo{TotalCost: 0.002, InputTokens: 120, OutputTokens: 60},
			Duration: 3 * time.Second,
		},
		{
			Cost:     types.CostInfo{TotalCost: 0.0015, InputTokens: 110, OutputTokens: 55},
			Duration: 2500 * time.Millisecond,
		},
	}

	totalCost, totalTokens, totalDuration := results.CalculatePerformanceMetrics(testResults)

	expectedCost := 0.001 + 0.002 + 0.0015
	expectedTokens := (100 + 50) + (120 + 60) + (110 + 55)
	expectedDuration := 2*time.Second + 3*time.Second + 2500*time.Millisecond

	assert.InDelta(t, expectedCost, totalCost, 0.0001)
	assert.Equal(t, expectedTokens, totalTokens)
	assert.Equal(t, expectedDuration, totalDuration)
}

func TestExtractRunIDs(t *testing.T) {
	testResults := []engine.RunResult{
		{RunID: "run-001"},
		{RunID: "run-002"},
		{RunID: "run-003"},
	}

	runIDs := results.ExtractRunIDs(testResults)

	expected := []string{"run-001", "run-002", "run-003"}
	assert.Equal(t, expected, runIDs)
}

func TestExtractUniqueValues(t *testing.T) {
	testResults := []engine.RunResult{
		{ScenarioID: "scenario-1"},
		{ScenarioID: "scenario-2"},
		{ScenarioID: "scenario-1"}, // Duplicate
		{ScenarioID: "scenario-3"},
		{ScenarioID: ""}, // Empty should be filtered out
	}

	extractor := func(r engine.RunResult) string { return r.ScenarioID }
	scenarios := results.ExtractUniqueValues(testResults, extractor)

	expected := []string{"scenario-1", "scenario-2", "scenario-3"}
	assert.ElementsMatch(t, expected, scenarios)
}

func TestValidateResults(t *testing.T) {
	t.Run("nil results", func(t *testing.T) {
		err := results.ValidateResults(nil)

		assert.Error(t, err)
		var validationErr *results.ValidationError
		require.ErrorAs(t, err, &validationErr)
		assert.Equal(t, "results", validationErr.Field)
	})

	t.Run("valid results", func(t *testing.T) {
		testResults := []engine.RunResult{
			{RunID: "run-001", ScenarioID: "scenario-1", ProviderID: "openai"},
			{RunID: "run-002", ScenarioID: "scenario-2", ProviderID: "anthropic"},
		}

		err := results.ValidateResults(testResults)
		assert.NoError(t, err)
	})

	t.Run("empty RunID", func(t *testing.T) {
		testResults := []engine.RunResult{
			{RunID: "", ScenarioID: "scenario-1", ProviderID: "openai"},
		}

		err := results.ValidateResults(testResults)

		assert.Error(t, err)
		var validationErr *results.ValidationError
		require.ErrorAs(t, err, &validationErr)
		assert.Equal(t, "RunID", validationErr.Field)
		assert.Contains(t, validationErr.Message, "result 0")
	})

	t.Run("empty ScenarioID", func(t *testing.T) {
		testResults := []engine.RunResult{
			{RunID: "run-001", ScenarioID: "", ProviderID: "openai"},
		}

		err := results.ValidateResults(testResults)

		assert.Error(t, err)
		var validationErr *results.ValidationError
		require.ErrorAs(t, err, &validationErr)
		assert.Equal(t, "ScenarioID", validationErr.Field)
	})

	t.Run("empty ProviderID", func(t *testing.T) {
		testResults := []engine.RunResult{
			{RunID: "run-001", ScenarioID: "scenario-1", ProviderID: ""},
		}

		err := results.ValidateResults(testResults)

		assert.Error(t, err)
		var validationErr *results.ValidationError
		require.ErrorAs(t, err, &validationErr)
		assert.Equal(t, "ProviderID", validationErr.Field)
	})
}

func TestAllAssertionsPassed_WithEvalResults(t *testing.T) {
	t.Run("all eval results pass", func(t *testing.T) {
		result := &engine.RunResult{
			Messages: []types.Message{{
				Meta: map[string]interface{}{
					"eval_results": []evals.EvalResult{
						{EvalID: "e1", Value: true},
						{EvalID: "e2", Value: true},
					},
				},
			}},
		}
		assert.True(t, results.AllAssertionsPassed(result))
	})

	t.Run("one eval result fails", func(t *testing.T) {
		result := &engine.RunResult{
			Messages: []types.Message{{
				Meta: map[string]interface{}{
					"eval_results": []evals.EvalResult{
						{EvalID: "e1", Value: true},
						{EvalID: "e2", Value: false},
					},
				},
			}},
		}
		assert.False(t, results.AllAssertionsPassed(result))
	})

	t.Run("a when-skipped eval does not fail the run", func(t *testing.T) {
		// PromptKit skips an eval whose `when` precondition is unmet, leaving
		// Passed/Score/Value zero. Reading that as a failure meant a `when`
		// gate failed the run it was written to exempt (PromptKit #1931).
		result := &engine.RunResult{
			Messages: []types.Message{{
				Meta: map[string]interface{}{
					"eval_results": []evals.EvalResult{
						{EvalID: "e1", Value: true},
						{EvalID: "e2", Skipped: true, SkipReason: "tool not called"},
					},
				},
			}},
		}
		assert.True(t, results.AllAssertionsPassed(result))
	})

	t.Run("a skipped eval alongside a real failure still fails", func(t *testing.T) {
		result := &engine.RunResult{
			Messages: []types.Message{{
				Meta: map[string]interface{}{
					"eval_results": []evals.EvalResult{
						{EvalID: "e1", Skipped: true, SkipReason: "tool not called"},
						{EvalID: "e2", Value: false},
					},
				},
			}},
		}
		assert.False(t, results.AllAssertionsPassed(result))
	})
}

func TestHasAssertions_WithEvalResults(t *testing.T) {
	t.Run("has eval_results in meta", func(t *testing.T) {
		result := &engine.RunResult{
			Messages: []types.Message{{
				Meta: map[string]interface{}{
					"eval_results": []evals.EvalResult{
						{EvalID: "e1", Value: true},
					},
				},
			}},
		}
		assert.True(t, results.HasAssertions(result))
	})

	t.Run("no assertions or eval_results", func(t *testing.T) {
		result := &engine.RunResult{
			Messages: []types.Message{{
				Meta: map[string]interface{}{
					"some_other_key": "value",
				},
			}},
		}
		assert.False(t, results.HasAssertions(result))
	})
}

func TestCountResultsByStatus_ViolationsWithPassingEvalResults(t *testing.T) {
	// Violations with passing eval results (guardrail expected) should pass
	testResults := []engine.RunResult{
		{
			Error:      "",
			Violations: []types.ValidationError{{Type: "banned_words"}},
			Messages: []types.Message{{
				Meta: map[string]interface{}{
					"eval_results": []evals.EvalResult{
						{EvalID: "e1", Value: true},
					},
				},
			}},
		},
	}

	passed, failed := results.CountResultsByStatus(testResults)
	assert.Equal(t, 1, passed)
	assert.Equal(t, 0, failed)
}

// The summary's tokens count each run's whole prompt, and say how many went
// through the providers' prompt caches.
func TestBuildSummary_CountsCachedPrompt(t *testing.T) {
	runs := []engine.RunResult{
		{RunID: "claude", Cost: types.CostInfo{InputTokens: 6, CachedTokens: 547, OutputTokens: 143,
			Quantities: map[string]float64{"cache_write_token": 663}}},
		{RunID: "openai", Cost: types.CostInfo{InputTokens: 347, OutputTokens: 67}},
	}
	summary := results.NewSummaryBuilder("c.yaml").BuildSummary(runs)

	assert.Equal(t, (6+547+663+143)+(347+67), summary.TotalTokens)
	assert.Equal(t, 547, summary.CacheReadTokens)
	assert.Equal(t, 663, summary.CacheWriteTokens)
}
