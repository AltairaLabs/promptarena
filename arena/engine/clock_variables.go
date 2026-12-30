package engine

import (
	"context"
	"maps"
	"time"

	"github.com/AltairaLabs/PromptKit/runtime/v2/variables"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"
)

// clockVariables returns the time variables PromptKit's TimeProvider supplies
// (current_date, current_time, current_year, current_month, current_weekday,
// current_hour), read from the run's clock: the scenario's now, else the
// config's defaults.now, else the wall clock. A fixed clock keeps its own
// offset, so a run renders the same values on any machine.
func clockVariables(cfg *arenaconfig.Config, scenario *arenaconfig.Scenario) map[string]string {
	if now := fixedNow(cfg, scenario); now != nil {
		return clockVariablesAt(*now)
	}
	return clockVariablesAt(time.Now())
}

// clockVariablesAt returns the time variables as they are at now.
func clockVariablesAt(now time.Time) map[string]string {
	provider := variables.NewTimeProvider()
	provider.WithNowFunc(func() time.Time { return now })
	// TimeProvider.Provide never fails; it formats the clock's reading.
	vars, _ := provider.Provide(context.Background())
	return vars
}

// fixedNow returns the time a run's clock is pinned to, or nil for the wall
// clock. A scenario's now wins over the config's defaults.now.
func fixedNow(cfg *arenaconfig.Config, scenario *arenaconfig.Scenario) *time.Time {
	if scenario != nil && scenario.Now != nil {
		return scenario.Now
	}
	if cfg != nil && cfg.Defaults.Now != nil {
		return cfg.Defaults.Now
	}
	return nil
}

// withClockVariables returns vars layered over the run's clock variables, so
// any value the config or scenario sets for a clock key wins over the clock.
// vars is not modified.
func withClockVariables(
	cfg *arenaconfig.Config, scenario *arenaconfig.Scenario, vars map[string]string,
) map[string]string {
	out := clockVariables(cfg, scenario)
	maps.Copy(out, vars)
	return out
}

// withClockAt is withClockVariables for a clock that reads now.
func withClockAt(now time.Time, vars map[string]string) map[string]string {
	out := clockVariablesAt(now)
	maps.Copy(out, vars)
	return out
}
