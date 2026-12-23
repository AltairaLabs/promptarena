package engine

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/PromptKit/runtime/v2/composition"
)

// Streaming changes how a reply arrives, not what a turn does. It used to
// build a pipeline of its own, which had fallen behind.

func messageRoles(eng *Engine, t *testing.T) (roles []string, errText string) {
	t.Helper()
	r := runClientKit(t, eng, 1)[0]
	for i := range r.Messages {
		roles = append(roles, r.Messages[i].Role)
	}
	return roles, r.Error
}

func TestStreaming_SelfPlayChecksItsAssertions(t *testing.T) {
	onBothPaths(t, func(t *testing.T, streaming string) {
		_, files := startPersona(t, politeBuyer)
		eng := clientKit(t, streaming+"  turns:\n    - {role: buyer, persona: buyer, turns: 1, "+
			"assertions: [{type: content_includes, params: {patterns: [NEVER]}}]}\n", "      1: hello\n", files)
		r := runClientKit(t, eng, 1)[0]
		assert.Contains(t, r.Error, "missing patterns: NEVER")
		assert.False(t, r.Inconclusive)
		require.NotEmpty(t, r.Messages, "the failed turn is still stored")
		assert.Contains(t, r.Messages[len(r.Messages)-1].Meta, "assertions")
	})
}

func TestStreaming_ToolCallingTurnIsStoredOnce(t *testing.T) {
	onBothPaths(t, func(t *testing.T, streaming string) {
		_, files := startPersona(t, politeBuyer)
		eng := clientKit(t, streaming+"  turns:\n    - {role: buyer, persona: buyer, turns: 2}\n",
			"      1:\n"+callLocation+"      2: ok\n      3: ok\n      4: ok\n", files)
		roles, errText := messageRoles(eng, t)
		assert.Empty(t, errText)
		assert.Equal(t, []string{"system", "user", "assistant", "tool", "assistant", "user", "assistant"}, roles)
	})
}

func TestStreaming_ConsentAndChaosApply(t *testing.T) {
	onBothPaths(t, func(t *testing.T, streaming string) {
		for turn, want := range map[string]string{
			"consent_overrides: {get_location: deny}":                                           "user declined consent",
			"chaos: {tool_failures: [{tool: get_location, mode: error, message: GPS is down}]}": "GPS is down",
		} {
			eng := clientKit(t, streaming+"  turns:\n    - {role: user, content: hello, "+turn+"}\n",
				"      1:\n"+callLocation+"      2: ok\n      3: ok\n", nil)
			got := toolResults(runClientKit(t, eng, 1)[0])
			require.NotEmpty(t, got, turn)
			assert.Contains(t, got[0], want)
		}
	})
}

func TestStreaming_RunsCompositions(t *testing.T) {
	onBothPaths(t, func(t *testing.T, streaming string) {
		eng := clientKit(t, streaming+"  turns:\n    - {role: user, content: hello}\n", "      1: from the model\n", nil)
		eng.config.WorkflowSpec = compositionWorkflow("flow")
		eng.config.WorkflowSpec.States["start"].PromptTask = "shop"
		comp := toolComposition("where")
		comp.Steps[0].Tool = "get_location"
		eng.config.CompositionSpecs = map[string]*composition.Composition{"flow": comp}
		eng, err := NewEngineFromConfig(eng.config)
		require.NoError(t, err)
		t.Cleanup(func() { _ = eng.Close() })
		r := runClientKit(t, eng, 1)[0]
		require.Empty(t, r.Error)
		assert.Contains(t, r.Messages[len(r.Messages)-1].GetContent(), "Mockville")
	})
}

// A persona that is done says only the marker. An empty message used to be
// sent, which some providers reject.
func TestSelfPlay_EndingWithoutAMessage(t *testing.T) {
	onBothPaths(t, func(t *testing.T, streaming string) {
		calls := 0
		ps, files := startPersona(t, func(*personaRequest) (string, int) {
			if calls++; calls > 1 {
				return "[CONVERSATION_COMPLETE]", http.StatusOK
			}
			return "Please set up my shop.", http.StatusOK
		})
		eng := clientKit(t, streaming+"  turns:\n    - {role: buyer, persona: buyer, turns: 1, max_turns: 4}\n",
			"      1: Done.\n      2: SENT AN EMPTY MESSAGE\n", files)
		roles, errText := messageRoles(eng, t)
		assert.Empty(t, errText)
		assert.Equal(t, []string{"system", "user", "assistant"}, roles)
		assert.Len(t, ps.requests, 2)
	})
}
