package engine

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/promptarena/v2/arena/clientsim"
	"github.com/AltairaLabs/promptarena/v2/arena/internal/fakemcp"
	"github.com/AltairaLabs/promptarena/v2/arena/statestore"

	"github.com/AltairaLabs/PromptKit/runtime/v2/providers"
	"github.com/AltairaLabs/PromptKit/runtime/v2/providers/mock"
)

const voiceCall = "  voice: caller\n  duplex: {timeout: 20s, resilience: {max_retries: 1, retry_delay_ms: 1}}\n"

// voiceKit is clientKit for a spoken conversation: the agent is a mock
// realtime session and the caller's lines are spoken by a mock TTS.
func voiceKit(t *testing.T, spec, agent string, extra map[string]string) *Engine {
	t.Helper()
	t.Setenv(silenceTailDurationEnv, "0")
	files := map[string]string{
		"agent.provider.yaml": clientKitHead + "Provider\nmetadata: {name: agent}\nspec: {id: agent, type: mock, model: m, " +
			"additional_config: {mock_config: agent-mock.yaml, auto_respond: true}}\n",
		"tts.provider.yaml": clientKitHead + "Provider\nmetadata: {name: tts}\n" +
			"spec: {id: tts, type: mock, role: tts, sample_rate: 24000}\n",
		"buyer.persona.yaml": clientKitHead + "Persona\nmetadata: {name: buyer}\nspec: {id: buyer, voice: caller, " +
			"description: a buyer, system_prompt: You are a buyer., goals: [buy], constraints: [be brief]}\n",
		"+providers": "    - {file: tts.provider.yaml}\n",
	}
	voices := "  voices:\n    - {id: caller, provider: tts}\n"
	for name, body := range extra {
		files[name] = body
	}
	files["+config"] += voices
	return clientKit(t, voiceCall+spec, agent, files)
}

// droppedSession is a provider error that is worth a retry.
type droppedSession struct{}

func (droppedSession) Error() string     { return "the session dropped" }
func (droppedSession) IsRetryable() bool { return true }

// droppingProvider loses a session when the agent's first tool result reaches
// it, for as many sessions as drops says.
type droppingProvider struct {
	*mock.ToolProvider
	drops    int32
	sessions atomic.Int32
	latest   atomic.Pointer[droppingSession]
}

func (p *droppingProvider) CreateStreamSession(
	ctx context.Context, cfg *providers.StreamingInputConfig,
) (providers.StreamInputSession, error) {
	s, err := p.ToolProvider.CreateStreamSession(ctx, cfg)
	if err != nil || p.sessions.Add(1) > p.drops {
		return s, err
	}
	d := &droppingSession{MockStreamSession: s.(*mock.MockStreamSession)}
	p.latest.Store(d)
	return d, nil
}

type droppingSession struct{ *mock.MockStreamSession }

func (s *droppingSession) drop() { s.EmitChunk(&providers.StreamChunk{Error: droppedSession{}}) }

func (s *droppingSession) SendToolResponses(context.Context, []providers.ToolResponse) error {
	s.drop()
	return nil
}

// dropSessions makes the kit's agent lose its first n sessions.
func dropSessions(t *testing.T, eng *Engine, n int32) *droppingProvider {
	t.Helper()
	agent, ok := eng.providerRegistry.Get("agent")
	require.True(t, ok)
	streaming, ok := agent.(*mock.ToolProvider)
	require.True(t, ok, "%T", agent)
	p := &droppingProvider{ToolProvider: streaming, drops: n}
	eng.providerRegistry.Register(p)
	return p
}

func TestVoiceClient_TurnChangesTheState(t *testing.T) {
	eng := voiceKit(t, strings.Replace(londonClient, "      ask_questions: {answered_by: persona}\n", "", 1)+`  turns:
    - {role: user, content: "where am I?"}
    - {role: user, content: "and now?", client_state: {location: {city: Leeds}}}
  conversation_assertions:
    - {type: client_state, params: {path: location.city, equals: Leeds}}
    - {type: client_state, params: {path: location.city, equals: London}}
`, "      1:\n"+callLocation+"      2: London, then\n      3:\n"+callLocation+"      4: Leeds, then\n", nil)
	r := runClientKit(t, eng, 1)[0]
	got := toolResults(r)
	require.Len(t, got, 2, r.Error)
	assert.JSONEq(t, `{"city":"London"}`, got[0])
	assert.JSONEq(t, `{"city":"Leeds"}`, got[1])
	require.Len(t, r.ConversationAssertions.Results, 2)
	assert.True(t, r.ConversationAssertions.Results[0].Passed, r.ConversationAssertions.Results[0].Message)
	assert.False(t, r.ConversationAssertions.Results[1].Passed)
	require.NotNil(t, r.Client)
	assert.Len(t, r.Client.Events, 3, "two calls and the turn's change")
}

func TestVoiceClient_PersonaAnswersMidTurnAndRemembers(t *testing.T) {
	ps, files := startPersona(t, politeBuyer)
	eng := voiceKit(t, londonClient+"  turns:\n    - {role: buyer, persona: buyer, turns: 2, client_state: {page: /new}}\n",
		"      1:\n"+callAsk+"      2: Your shop is open 9 to 5.\n      3: bye\n", files)
	r := runClientKit(t, eng, 1)[0]
	require.Empty(t, r.Error)
	got := toolResults(r)
	require.Len(t, got, 1)
	assert.JSONEq(t, `{"hours":"9 to 5"}`, got[0])

	require.Len(t, ps.requests, 3)
	first, ask, next := ps.requests[0], ps.requests[1], ps.requests[2]
	assert.Contains(t, first.text("system"), "London", "it sees the client's state")
	assert.True(t, ask.asksTool())
	assert.Contains(t, ask.text("assistant"), "Please set up my shop.", "it has the message just spoken")
	assert.Contains(t, ask.text("system"), "London")
	assert.NotContains(t, first.text("system"), "9 to 5")
	assert.Contains(t, next.text("system"), "9 to 5", "its next line is written with its answer in view")
	// Three calls of 1000 in and 100 out: two lines and one answer.
	assert.InDelta(t, 0.06, r.Cost.TotalCost, 0.005)

	changes := 0
	for _, e := range r.Client.Events {
		if e.AnsweredBy == clientsim.AnsweredByTurn {
			changes++
		}
	}
	assert.Equal(t, 1, changes, "client_state applies once, not once per exchange")
}

// Recorded and scripted turns have no persona to answer.
func TestVoiceClient_PersonaToolInATurnWithoutOne(t *testing.T) {
	pcm := mustAbs(t, "testdata/test.pcm")
	for name, turn := range map[string]string{
		"recorded": "{role: user, parts: [{type: audio, media: {file_path: " + pcm + ", mime_type: audio/L16}}]}",
		"scripted": "{role: user, content: set it up}",
	} {
		t.Run(name, func(t *testing.T) {
			_, files := startPersona(t, politeBuyer)
			// The persona's turn comes first, so that it must be told it is over.
			eng := voiceKit(t, londonClient+"  turns:\n    - {role: buyer, persona: buyer, turns: 1}\n    - "+turn+"\n",
				"      1: hello\n      2:\n"+callAsk+"      3: ok\n", files)
			r := runClientKit(t, eng, 1)[0]
			assert.Contains(t, r.Error, "the turn is scripted, so there is no persona to answer")
			assert.Equal(t, StopReasonClient, r.StopReason)
			assert.False(t, r.Inconclusive)
		})
	}
}

func TestVoiceClient_FailedTurnStateFailsTheRun(t *testing.T) {
	eng := voiceKit(t, "  client: {use: shop}\n  turns:\n    - {role: user, content: hi, client_state: {page: /cart}}\n",
		"      1: ok\n", shopFiles(fakemcp.NoState, ""))
	r := runClientKit(t, eng, 1)[0]
	assert.Contains(t, r.Error, "client_state: client shop has no set_client_state tool")
	assert.Equal(t, StopReasonClient, r.StopReason)
}

func TestVoiceClient_RetryStartsTheClientAgain(t *testing.T) {
	ps, files := startPersona(t, politeBuyer)
	eng := voiceKit(t, londonClient+"  turns:\n    - {role: buyer, persona: buyer, turns: 1}\n"+
		"    - {role: user, content: \"and now?\", client_state: {location: {city: Leeds}}}\n",
		"      1:\n"+callAsk+"      2: ok\n      3: bye\n", files)
	p := dropSessions(t, eng, 1)
	r := runClientKit(t, eng, 1)[0]
	require.Empty(t, r.Error)
	require.EqualValues(t, 2, p.sessions.Load(), "it was retried")

	// Each attempt is one line and one answer.
	require.Len(t, ps.requests, 4)
	second := ps.requests[2]
	assert.False(t, second.asksTool())
	assert.Contains(t, second.text("system"), "London")
	assert.NotContains(t, second.text("system"), "9 to 5", "the first attempt's answer is forgotten")
	require.Len(t, r.Client.Events, 2, "the second attempt's answer and state change")
	assert.Equal(t, clientsim.AnsweredByPersona, r.Client.Events[0].AnsweredBy)
	// The first attempt's line is gone with its transcript, and its answer's cost is kept.
	answers, err := eng.GetStateStore().(*statestore.ArenaStateStore).Load(context.Background(), r.RunID)
	require.NoError(t, err)
	assert.Contains(t, fmt.Sprint(answers.Metadata[clientCostMetaKey]), "0.04", "two answers at 0.02")
}

func TestVoiceClient_UsedMCPClientIsNotRetried(t *testing.T) {
	for name, tc := range map[string]struct {
		agent, turn string
		sessions    int32
	}{
		"called":       {"      1:\n" + callOpen + "      2: done\n", "{role: user, content: open my cart}", 1},
		"never called": {"      1:\n        tool_calls: [{name: other, arguments: {}}]\n      2: done\n", "{role: user, content: hi}", 2},
	} {
		t.Run(name, func(t *testing.T) {
			eng := voiceKit(t, useShop+"  turns:\n    - "+tc.turn+"\n", tc.agent, shopFiles(fakemcp.Full, ""))
			p := dropSessions(t, eng, 1)
			r := runClientKit(t, eng, 1)[0]
			assert.Equal(t, tc.sessions, p.sessions.Load())
			if tc.sessions == 1 {
				assert.Contains(t, r.Error, "the session dropped")
				return
			}
			assert.Empty(t, r.Error)
		})
	}
}

// The session drops while the persona is still filling in the card.
func TestVoiceClient_DropWhileThePersonaAnswers(t *testing.T) {
	for name, drops := range map[string]int32{"retried": 1, "no retry left": 2} {
		t.Run(name, func(t *testing.T) {
			var p *droppingProvider
			_, files := startPersona(t, func(r *personaRequest) (string, int) {
				if r.asksTool() && p.sessions.Load() <= drops {
					p.latest.Load().drop()
					time.Sleep(200 * time.Millisecond)
				}
				return politeBuyer(r)
			})
			eng := voiceKit(t, londonClient+buyerTurn, "      1:\n"+callAsk+"      2: ok\n", files)
			p = dropSessions(t, eng, drops)
			r := runClientKit(t, eng, 1)[0]
			assert.EqualValues(t, 2, p.sessions.Load())
			if drops == 1 {
				require.Empty(t, r.Error)
				assert.Len(t, r.Client.Events, 1, "only the second attempt's answer")
				return
			}
			assert.Contains(t, r.Error, "the session dropped")
			assert.True(t, r.Inconclusive)
		})
	}
}
