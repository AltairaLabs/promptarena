package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/AltairaLabs/promptarena/v2/arena/results/compare"
)

const (
	flagHoldoutLabel  = "holdout-label"
	flagMaxRegression = "max-regression"
)

type compareOptions struct {
	holdoutLabel  string
	maxRegression float64
	out           string
	json          bool
}

func init() {
	rootCmd.AddCommand(newCompareCmd())
}

func newCompareCmd() *cobra.Command {
	var opts compareOptions
	cmd := &cobra.Command{
		Use:   "compare <baseline-dir> <candidate-dir>...",
		Short: "Compare two runs' results, with held-out scenarios apart from the rest",
		Long: `Compares the results directories of two runs, scenario by scenario: pass rate,
trials, changed verdicts, cost and time. All need JSON results. With several
candidates, each is compared with the baseline.

To compare agent setups on an equal budget, run the same scenarios with each and
set tool_policy.max_cost_usd. The report gives each side's pass rate with its 95%
range, the cost per success and the trials stopped at the budget.

--holdout-label names the metadata.labels entry, as key or key=value, of the
scenarios the agent was not tuned on. They are totaled apart from the others, so
a gain on the scenarios it was tuned on can't hide a loss on these.

--max-regression makes it a gate: exit 1 when the held-out pass rate fell by
more than that, and 3 when a held-out scenario has no pass rate on one side.

Examples:
  promptarena compare out/baseline out/candidate
  promptarena compare out/single out/independent out/team
  promptarena compare out/baseline out/candidate --holdout-label split=holdout --max-regression 0.05`,
		Args: cobra.MinimumNArgs(2), //nolint:mnd // baseline and a candidate
		RunE: func(cmd *cobra.Command, args []string) error {
			return runCompare(cmd.OutOrStdout(), args[0], args[1:], &opts, cmd.Flags().Changed(flagMaxRegression))
		},
	}
	f := cmd.Flags()
	f.StringVar(&opts.holdoutLabel, flagHoldoutLabel, "", "Label of the held-out scenarios: key, or key=value")
	f.Float64Var(&opts.maxRegression, flagMaxRegression, 0,
		"Exit non-zero when the held-out pass rate (0-1) fell by more than this")
	f.StringVarP(&opts.out, "out", "o", "", "Directory to write comparison.json and comparison.md to")
	f.BoolVar(&opts.json, "json", false, "Print the comparison as JSON instead of tables")
	return cmd
}

// candidateReport is one candidate's comparison with the baseline.
type candidateReport struct {
	CandidateDir string `json:"candidate_dir"`
	*compare.Report
}

func runCompare(w io.Writer, baselineDir string, candidateDirs []string, opts *compareOptions, gate bool) error {
	if gate && opts.holdoutLabel == "" {
		return fmt.Errorf("--%s needs --%s: it is judged on the held-out scenarios", flagMaxRegression, flagHoldoutLabel)
	}
	if opts.maxRegression < 0 || opts.maxRegression > 1 {
		return fmt.Errorf("--%s must be between 0 and 1, got %g", flagMaxRegression, opts.maxRegression)
	}
	baseline, err := loadResultsDir(baselineDir)
	if err != nil {
		return fmt.Errorf("baseline %w", err)
	}
	reports := make([]candidateReport, 0, len(candidateDirs))
	for _, dir := range candidateDirs {
		candidate, err := loadResultsDir(dir)
		if err != nil {
			return fmt.Errorf("candidate %w", err)
		}
		report := compare.Compare(baseline, candidate, compare.ParseLabel(opts.holdoutLabel))
		if opts.holdoutLabel != "" && report.HeldOut.Scenarios == 0 {
			return fmt.Errorf("--%s: no scenario carries the label %q", flagHoldoutLabel, opts.holdoutLabel)
		}
		reports = append(reports, candidateReport{CandidateDir: dir, Report: report})
	}
	if err := writeComparison(w, reports, opts); err != nil {
		return err
	}
	if !gate {
		return nil
	}
	return regressionGates(reports, opts.maxRegression)
}

// render gives both forms of the comparison. One candidate is a report on its
// own; several are a list, with a section each.
func render(reports []candidateReport) (data, md []byte, err error) {
	if len(reports) == 1 {
		data, err = json.MarshalIndent(reports[0].Report, "", "  ")
		return append(data, '\n'), []byte(compare.Markdown(reports[0].Report)), err
	}
	sections := make([]string, len(reports))
	for i, r := range reports {
		sections[i] = fmt.Sprintf("## %s\n\n%s", r.CandidateDir, compare.Markdown(r.Report))
	}
	data, err = json.MarshalIndent(map[string]any{"comparisons": reports}, "", "  ")
	return append(data, '\n'), []byte(strings.Join(sections, "\n")), err
}

// writeComparison prints the reports, and writes both forms of them when an
// output directory was given.
func writeComparison(w io.Writer, reports []candidateReport, opts *compareOptions) error {
	data, md, err := render(reports)
	if err != nil {
		return err
	}
	if opts.out != "" {
		if err = os.MkdirAll(opts.out, 0o750); err != nil { //nolint:mnd // directory permission
			return fmt.Errorf("create output dir: %w", err)
		}
		for name, content := range map[string][]byte{"comparison.json": data, "comparison.md": md} {
			if err = os.WriteFile(filepath.Join(opts.out, name), content, 0o600); err != nil { //nolint:mnd // perm
				return fmt.Errorf("write %s: %w", name, err)
			}
		}
	}
	if opts.json {
		md = data
	}
	_, err = w.Write(md)
	return err
}

// regressionGates applies the gate to every candidate. A regression outranks a
// candidate that could not be compared.
func regressionGates(reports []candidateReport, limit float64) error {
	var unsure error
	for _, r := range reports {
		err := regressionGate(&r.HeldOut, limit)
		if err != nil && len(reports) > 1 {
			err = fmt.Errorf("%s: %w", r.CandidateDir, err)
		}
		switch {
		case err == nil:
		case !errors.Is(err, errInconclusive):
			return err
		case unsure == nil:
			unsure = err
		}
	}
	return unsure
}

// regressionGate fails when the held-out pass rate fell by more than limit,
// and is inconclusive when a held-out scenario could not be compared.
func regressionGate(heldOut *compare.Total, limit float64) error {
	const percent, rounding = 100, 1e-9
	if c := heldOut.Change; c != nil && -*c > limit+rounding {
		return fmt.Errorf("the held-out pass rate fell %.0f points, more than --%s %g",
			math.Abs(*c)*percent, flagMaxRegression, limit)
	}
	if n := len(heldOut.NotCompared); n > 0 {
		return fmt.Errorf("%w: %d held-out scenarios have no pass rate on both sides: %s",
			errInconclusive, n, strings.Join(heldOut.NotCompared, ", "))
	}
	return nil
}
