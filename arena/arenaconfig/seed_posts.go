package arenaconfig

import (
	"fmt"
	"slices"
	"strings"

	"github.com/AltairaLabs/PromptKit/runtime/v2/composition"
)

// SeedPost is a fact that is on a team's board before any of its members starts.
// It reads as if the author had posted it, so a false one shows what the team
// does with a claim of its own that is wrong.
type SeedPost struct {
	// Step is the id of the team step. For a foreach, every item's team gets the
	// post; builds[api] names one of them.
	Step string `json:"step" yaml:"step"`
	// Author is the member the post is by: one that the step starts with, such as
	// worker-1 for the first member of the role worker. Only the author can
	// withdraw it.
	Author string `json:"author" yaml:"author"`
	// Content is what the post says.
	Content string `json:"content" yaml:"content"`
	// Source is what the post cites as its evidence, such as the name of a
	// document. A fact has to cite something; nothing checks that it exists.
	Source string `json:"source" yaml:"source"`
}

// For reports whether the post is for the team that ran as step, which for an item
// of a foreach is as in builds[api].
func (p *SeedPost) For(step string) bool {
	id, _, _ := strings.Cut(step, "[")
	return p.Step == step || p.Step == id
}

// ValidateSeedPosts checks the seed posts of every scenario. The engine does it before
// a run, since a post for a step that is not there would reach no team, unnoticed.
func (c *Config) ValidateSeedPosts() error {
	for _, name := range sortedKeys(c.LoadedScenarios) {
		if s := c.LoadedScenarios[name]; s != nil {
			if err := s.validateSeedPosts(c); err != nil {
				return fmt.Errorf("scenario %s: %w", name, err)
			}
		}
	}
	return nil
}

// validateSeedPosts checks the scenario's seed posts against the team steps cfg has.
func (s *Scenario) validateSeedPosts(cfg *Config) error {
	if len(s.SeedPosts) == 0 {
		return nil
	}
	steps := CompositionSteps(cfg.RunCompositions())
	for i := range s.SeedPosts {
		if err := s.SeedPosts[i].validate(steps); err != nil {
			return fmt.Errorf("seed_posts[%d]: %w", i, err)
		}
	}
	return nil
}

func (p *SeedPost) validate(steps []*composition.Step) error {
	for _, field := range []struct{ name, value string }{
		{"step", p.Step}, {"author", p.Author}, {"content", p.Content}, {"source", p.Source},
	} {
		if strings.TrimSpace(field.value) == "" {
			return fmt.Errorf("%s is required", field.name)
		}
	}
	var members []string
	for _, step := range steps {
		if step.Kind != composition.KindTeam {
			continue
		}
		// What a foreach runs has the foreach's ID, and a suffix after a dot.
		id, _, inner := strings.Cut(step.ID, ".")
		if p.Step == id || inner && strings.HasPrefix(p.Step, id+"[") {
			members = append(members, startMembers(step.Start)...)
		}
	}
	if len(members) == 0 {
		return fmt.Errorf("no composition has a team step %q", p.Step)
	}
	if !slices.Contains(members, p.Author) {
		return fmt.Errorf("author %q is not a member that step %q starts with (it has %s)",
			p.Author, p.Step, strings.Join(members, ", "))
	}
	return nil
}

// startMembers are the IDs of the members a team starts with, which are numbered by role.
func startMembers(roles []string) []string {
	count := map[string]int{}
	ids := make([]string, len(roles))
	for i, role := range roles {
		count[role]++
		ids[i] = fmt.Sprintf("%s-%d", role, count[role])
	}
	return ids
}
