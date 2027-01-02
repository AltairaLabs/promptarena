package turnexecutors

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/AltairaLabs/PromptKit/runtime/v2/composition/engine"
	"github.com/AltairaLabs/PromptKit/runtime/v2/composition/team"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"
)

// NewSeededBoard returns a board for the teams of one conversation, which has posts
// on it from the start, or nil when there are none: each team then has a board of
// its own. It lasts as long as the conversation, since a team that waits for an
// approval goes on in a later turn.
func NewSeededBoard(posts []arenaconfig.SeedPost) team.Board {
	if len(posts) == 0 {
		return nil
	}
	return team.NewBoard(&seededJournal{Journal: team.NewMemoryJournal(), posts: posts})
}

// seededJournal writes the posts right after the entries that make a team, before a
// member can read the board. The rules of the board stay PromptKit's.
type seededJournal struct {
	team.Journal
	posts []arenaconfig.SeedPost
}

// Append implements team.Journal.
func (j *seededJournal) Append(ctx context.Context, id string, after int, batch []team.Entry) error {
	if after == 0 {
		seeds, err := j.seeds(stepOfTeam(id), batch)
		if err != nil {
			return err
		}
		batch = slices.Concat(batch, seeds)
	}
	return j.Journal.Append(ctx, id, after, batch)
}

// seeds are the entries of the posts for a step's team, which made has made.
func (j *seededJournal) seeds(step string, made []team.Entry) ([]team.Entry, error) {
	var seeds []team.Entry
	by := map[string]int{} // how many posts a member has
	for i := range j.posts {
		p := &j.posts[i]
		if !p.For(step) {
			continue
		}
		joined := func(e team.Entry) bool { return e.Kind == team.EntryAdded && e.Member == p.Author }
		if !slices.ContainsFunc(made, joined) {
			return nil, fmt.Errorf("seed_posts[%d]: step %q does not start with a member %q", i, step, p.Author)
		}
		by[p.Author]++
		at := made[0].At
		seeds = append(seeds, team.Entry{
			Format: team.EntryFormat, Position: len(made) + len(seeds) + 1, At: at, Kind: team.EntryPosted,
			Post: &team.Post{
				ID: fmt.Sprintf("%s/post-%d", p.Author, by[p.Author]), Position: len(seeds) + 1, At: at,
				Author: team.Author{Kind: team.ByMember, ID: p.Author}, Type: team.Fact, Body: p.Content,
				Cites: []team.Cite{{Kind: team.CiteSource, ID: p.Source}},
			},
		})
	}
	return seeds, nil
}

// stepOfTeam is the step a team runs as. Its ID is the run's, a slash, and the key of
// the step's attempt.
func stepOfTeam(id string) string {
	_, key, _ := strings.Cut(id, "/")
	return engine.StepOfKey(key)
}
