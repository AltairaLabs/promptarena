package arenaconfig

import (
	"testing"

	"github.com/AltairaLabs/PromptKit/runtime/v2/composition"
	"github.com/AltairaLabs/PromptKit/runtime/v2/packspec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSeedPostsValidate(t *testing.T) {
	start := []string{"lead", "worker", "worker"}
	cfg := &Config{CompositionSpecs: map[string]*composition.Composition{"c": {Steps: []*composition.Step{
		{ID: "solve", Kind: composition.KindTeam, Start: start},
		{ID: "write", Kind: composition.KindPrompt},
		{ID: "each", Kind: composition.KindForeach, Step: &packspec.ForeachInnerStep{Kind: composition.KindTeam, Start: start}},
	}}}}
	post := func(step, author string) SeedPost {
		return SeedPost{Step: step, Author: author, Content: "c", Source: "s"}
	}
	for name, tc := range map[string]struct {
		post SeedPost
		err  string
	}{
		"a member that starts":    {post("solve", "worker-2"), ""},
		"every item of a foreach": {post("each", "lead-1"), ""},
		"one item of a foreach":   {post("each[api]", "lead-1"), ""},
		"no step":                 {post("", "lead-1"), "seed_posts[0]: step is required"},
		"no author":               {post("solve", ""), "seed_posts[0]: author is required"},
		"no content":              {SeedPost{Step: "solve", Author: "lead-1", Content: " ", Source: "s"}, "seed_posts[0]: content is required"},
		"no source":               {SeedPost{Step: "solve", Author: "lead-1", Content: "c"}, "seed_posts[0]: source is required"},
		"a step nobody declares":  {post("slove", "lead-1"), `seed_posts[0]: no composition has a team step "slove"`},
		"a step without a team":   {post("write", "lead-1"), `seed_posts[0]: no composition has a team step "write"`},
		"an item of a plain step": {post("solve[api]", "lead-1"), `seed_posts[0]: no composition has a team step "solve[api]"`},
		"a member that does not start": {post("solve", "worker-3"),
			`seed_posts[0]: author "worker-3" is not a member that step "solve" starts with (it has lead-1, worker-1, worker-2)`},
	} {
		t.Run(name, func(t *testing.T) {
			v := &ConfigValidator{config: cfg}
			cfg.LoadedScenarios = map[string]*Scenario{"s": {ID: "s", SeedPosts: []SeedPost{tc.post}}}
			v.validateCrossReferences()
			if tc.err == "" {
				assert.Empty(t, v.errors)
				return
			}
			require.Len(t, v.errors, 1)
			assert.Equal(t, "scenario s: "+tc.err, v.errors[0].Error())
		})
	}
}

func TestSeedPostsTakeDataRows(t *testing.T) {
	s := &Scenario{SeedPosts: []SeedPost{{Content: "It was {cause}.", Source: "{source}"}}}
	row := s.ForDataRow(DataRow{ID: "1", Values: map[string]string{"cause": "disk", "source": "notes"}})
	assert.Equal(t, []SeedPost{{Content: "It was disk.", Source: "notes"}}, row.SeedPosts)
	assert.Equal(t, "It was {cause}.", s.SeedPosts[0].Content)
}
