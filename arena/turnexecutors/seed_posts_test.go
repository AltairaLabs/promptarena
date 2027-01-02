package turnexecutors

import (
	"context"
	"testing"

	"github.com/AltairaLabs/PromptKit/runtime/v2/composition/team"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"
)

func TestSeededBoard(t *testing.T) {
	ctx := context.Background()
	assert.Nil(t, NewSeededBoard(nil))

	board := NewSeededBoard([]arenaconfig.SeedPost{
		{Step: "solve", Author: "worker-1", Content: "one", Source: "notes"},
		{Step: "other", Author: "nobody-1", Content: "two", Source: "notes"},
	})
	cfg := &team.Config{Roles: []team.Role{{Name: "lead"}, {Name: "worker"}}, Start: []string{"lead", "worker"}}
	require.NoError(t, board.Create(ctx, "run/solve#1", cfg))

	posts, err := board.Read(ctx, "run/solve#1", team.Reader{Host: true}, &team.Query{})
	require.NoError(t, err)
	require.Len(t, posts, 1)
	assert.Equal(t, "worker-1/post-1", posts[0].ID)
	assert.Equal(t, team.Author{Kind: team.ByMember, ID: "worker-1"}, posts[0].Author)
	assert.Equal(t, "one", posts[0].Body)
	assert.Equal(t, []team.Cite{{Kind: team.CiteSource, ID: "notes"}}, posts[0].Cites)

	// The author's own first post is its second.
	_, err = board.Apply(ctx, "run/solve#1", &team.Command{ID: "1", Kind: team.DoStart, Member: "worker-1"})
	require.NoError(t, err)
	res, err := board.Apply(ctx, "run/solve#1", &team.Command{ID: "2", Kind: team.DoPost, Member: "worker-1", Number: 1,
		Post: &team.NewPost{Type: team.Question, Body: "why?"}})
	require.NoError(t, err)
	assert.Equal(t, "worker-1/post-2", res.Post)

	assert.ErrorContains(t, board.Create(ctx, "run/other#1", cfg),
		`seed_posts[1]: step "other" does not start with a member "nobody-1"`)
}
