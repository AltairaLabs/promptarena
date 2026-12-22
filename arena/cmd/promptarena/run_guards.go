package main

import (
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"github.com/AltairaLabs/promptarena/v2/arena/engine"
)

const (
	flagMaxCost    = "max-cost"
	flagMaxErrored = "max-errored"
	flagMinSample  = "min-sample"
	flagEstimate   = "estimate"
)

// registerGuardFlags adds the flags that bound a run.
func registerGuardFlags(cmd *cobra.Command) {
	cmd.Flags().Float64(flagMaxCost, 0, "Start no more runs once the finished ones have cost this much, in USD")
	cmd.Flags().Float64(flagMaxErrored, 0,
		"Start no more runs once this share (0 to 1) of the finished ones errored before a verdict")
	cmd.Flags().Int(flagMinSample, engine.DefaultGuardMinSample,
		"Runs that must finish before --max-errored is checked")
	cmd.Flags().Bool(flagEstimate, false, "Print the planned runs and their approximate cost, then exit")
}

// extractGuardFlags reads the guard flags. A limit given as 0 would never
// apply, so it is an error rather than a guard that silently isn't there.
func extractGuardFlags(cmd *cobra.Command, params *RunParameters) error {
	flags := cmd.Flags()
	if flags.Lookup(flagMaxCost) == nil {
		return nil
	}
	params.Guards.MaxCostUSD, _ = flags.GetFloat64(flagMaxCost)
	params.Guards.MaxErrored, _ = flags.GetFloat64(flagMaxErrored)
	params.Guards.MinSample, _ = flags.GetInt(flagMinSample)
	params.Estimate, _ = flags.GetBool(flagEstimate)
	for name, zero := range map[string]bool{
		flagMaxCost:    params.Guards.MaxCostUSD == 0,
		flagMaxErrored: params.Guards.MaxErrored == 0,
		flagMinSample:  params.Guards.MinSample == 0,
	} {
		if zero && flags.Changed(name) {
			return fmt.Errorf("--%s must be more than 0", name)
		}
	}
	return params.Guards.Validate()
}

// printEstimate writes what a run would use.
func printEstimate(out io.Writer, est engine.PlanEstimate) {
	var b strings.Builder
	fmt.Fprintf(&b, "Planned runs:     %d (each trial counted)\n", est.Runs)
	fmt.Fprintf(&b, "Messages sent:    up to %d\n", est.Exchanges)
	fmt.Fprintf(&b, "Approximate cost: up to $%.4f\n", est.CostUSD)
	if len(est.Providers) > 0 {
		fmt.Fprintln(&b, "\nBy provider:")
	}
	for i := range est.Providers {
		p := &est.Providers[i]
		price := fmt.Sprintf("$%.4f", p.CostUSD)
		if p.CostUSD == 0 {
			price = "free, or no price known"
		}
		fmt.Fprintf(&b, "  %s: %d calls, %d input and %d output tokens, %s\n",
			p.ProviderID, p.Calls, p.InputTokens, p.OutputTokens, price)
	}
	fmt.Fprintln(&b, "\nCounts every reply at its max_tokens and every self-play turn at its max_turns.")
	fmt.Fprintln(&b, "Not counted: judges, embeddings, speech, tool definitions and the extra calls of a tool loop.")
	if est.AssumedMaxTokens {
		fmt.Fprintln(&b, "No max_tokens is set for some agents, so their replies are counted at 1024 tokens.")
	}
	if est.Duplex {
		fmt.Fprintln(&b, "Voice scenarios are priced as text, so their real cost is likely higher.")
	}
	_, _ = io.WriteString(out, b.String())
}
