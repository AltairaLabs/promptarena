package engine

import (
	"slices"
	"sort"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"
	"github.com/AltairaLabs/promptarena/v2/arena/selfplay"
)

const (
	// charsPerToken is the usual rule of thumb for English text.
	charsPerToken = 4
	// assumedMaxTokens stands in for a reply's length when neither the arena
	// config nor the provider sets max_tokens.
	assumedMaxTokens = 1024
)

// PlanEstimate is what a run plan is expected to use. Every reply is counted at
// its max_tokens and every self-play turn at its max_turns, so it is on the
// high side for the calls it covers. A client tool the persona answers is
// counted once per exchange. Judges, embeddings, speech and the extra
// calls of a tool loop are not covered.
type PlanEstimate struct {
	// Runs counts the plan's runs, each trial on its own.
	Runs int
	// Exchanges counts the messages sent to agents.
	Exchanges int
	CostUSD   float64
	// Providers has one entry per provider the plan calls, sorted by ID.
	Providers []ProviderEstimate
	// AssumedMaxTokens is set when a reply's length was assumed because no
	// max_tokens is configured.
	AssumedMaxTokens bool
	// Duplex is set when the plan has voice runs, priced here as text.
	Duplex bool
}

// ProviderEstimate is one provider's share of a PlanEstimate.
type ProviderEstimate struct {
	ProviderID   string
	Calls        int
	InputTokens  int
	OutputTokens int
	CostUSD      float64
}

// planEstimator accumulates the calls of a plan's runs.
type planEstimator struct {
	e     *Engine
	est   PlanEstimate
	usage map[string]*ProviderEstimate
}

// EstimatePlan estimates what running plan would use, without calling a
// provider.
func (e *Engine) EstimatePlan(plan *RunPlan) PlanEstimate {
	p := &planEstimator{e: e, usage: map[string]*ProviderEstimate{}}
	p.est.Runs = len(plan.Combinations)
	for i := range plan.Combinations {
		p.addRun(&plan.Combinations[i])
	}
	for id, u := range p.usage {
		if provider, ok := e.providerRegistry.Get(id); ok {
			cost := provider.CalculateCost(u.InputTokens, u.OutputTokens, 0)
			u.CostUSD = cost.TotalCost
		}
		p.est.CostUSD += u.CostUSD
		p.est.Providers = append(p.est.Providers, *u)
	}
	sort.Slice(p.est.Providers, func(i, j int) bool {
		return p.est.Providers[i].ProviderID < p.est.Providers[j].ProviderID
	})
	return p.est
}

// call adds one model call.
func (p *planEstimator) call(providerID string, in, out int) {
	u := p.usage[providerID]
	if u == nil {
		u = &ProviderEstimate{ProviderID: providerID}
		p.usage[providerID] = u
	}
	u.Calls++
	u.InputTokens += in
	u.OutputTokens += out
}

// addRun adds the calls of one run. A recorded eval calls no agent.
func (p *planEstimator) addRun(combo *RunCombination) {
	scenario := p.e.scenarios[combo.ScenarioID]
	if scenario == nil {
		return
	}
	p.est.Duplex = p.est.Duplex || scenario.Duplex != nil
	reply := p.replyTokens(combo.ProviderID)
	system := p.promptTokens(scenario.TaskType)
	history := 0
	for i := range scenario.Turns {
		turn := &scenario.Turns[i]
		if turn.Role == arenaconfig.RoleExternal {
			continue // no message is sent
		}
		if turn.Persona == "" {
			history = p.exchange(combo.ProviderID, system, history, tokensIn(turn.Content), reply)
			continue
		}
		history = p.selfPlay(combo.ProviderID, turn, system, history, reply, personaTools(scenario))
	}
}

// personaTools counts the client tools the scenario has its persona answer.
func personaTools(s *arenaconfig.Scenario) int {
	n := 0
	if s.Client != nil {
		for _, tool := range s.Client.Tools {
			if tool.AnsweredBy == arenaconfig.ClientAnsweredByPersona {
				n++
			}
		}
	}
	return n
}

// exchange adds one message to the agent and its reply, and returns the
// history after them.
func (p *planEstimator) exchange(providerID string, system, history, message, reply int) int {
	p.est.Exchanges++
	p.call(providerID, system+history+message, reply)
	return history + message + reply
}

// selfPlay adds a self-play turn's exchanges. In a tree search each depth
// sends every kept branch's candidates, and the next one goes on from there.
// The persona answers each of its answers tools once per exchange, reading the
// conversation up to its own message.
func (p *planEstimator) selfPlay(
	providerID string, turn *arenaconfig.TurnDefinition, system, history, reply, answers int,
) int {
	_, depth, natural := selfPlayTurnBounds(turn)
	perDepth := func(int) int { return 1 }
	if turn.Objective != nil && turn.Objective.Search != nil {
		s := turn.Objective.Search
		depth = s.DepthOrDefault()
		perDepth = func(d int) int {
			if d == 0 {
				return s.BranchingOrDefault()
			}
			return s.WidthOrDefault() * s.BranchingOrDefault()
		}
	}
	limit := selfplay.UserTurnMaxTokens(p.e.personas[turn.Persona], natural)
	message := selfplay.UserTurnTextTokens(p.e.personas[turn.Persona])
	persona := p.roleProvider(turn.Role)
	for d := range depth {
		next := history
		for range perDepth(d) {
			if persona != "" {
				p.call(persona, history, limit)
				for range answers {
					p.call(persona, history+message, limit)
				}
			}
			next = p.exchange(providerID, system, history, message, reply)
		}
		history = next
	}
	return history
}

// replyTokens is the most tokens the agent may reply with.
func (p *planEstimator) replyTokens(providerID string) int {
	if n := p.e.config.Defaults.MaxTokens; n > 0 {
		return n
	}
	if cfg := p.e.providers[providerID]; cfg != nil && cfg.Defaults.MaxTokens > 0 {
		return cfg.Defaults.MaxTokens
	}
	p.est.AssumedMaxTokens = true
	return assumedMaxTokens
}

// promptTokens is the size of a task's system prompt, before its variables
// are filled in.
func (p *planEstimator) promptTokens(task string) int {
	if p.e.promptRegistry == nil || !slices.Contains(p.e.promptRegistry.ListTaskTypes(), task) {
		return 0
	}
	cfg, err := p.e.promptRegistry.LoadConfig(task)
	if err != nil {
		return 0
	}
	return tokensIn(cfg.Spec.SystemTemplate)
}

// roleProvider is the provider a self-play role generates messages with.
func (p *planEstimator) roleProvider(role string) string {
	if p.e.config.SelfPlay == nil {
		return ""
	}
	for _, r := range p.e.config.SelfPlay.Roles {
		if r.ID == role {
			return r.Provider
		}
	}
	return ""
}

func tokensIn(text string) int {
	return (len(text) + charsPerToken - 1) / charsPerToken
}
