package engine

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AltairaLabs/PromptKit/runtime/v2/limits"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// personaServer is an OpenAI-compatible model for the persona. reply picks the
// answer to each request; every request's messages are kept.
type personaServer struct {
	mu       sync.Mutex
	requests []personaRequest
}

type personaRequest struct {
	Messages []struct {
		Role    string `json:"role"`
		Content any    `json:"content"`
	} `json:"messages"`
	Stream bool `json:"stream"`
}

// text is the request's messages of one role, joined.
func (r *personaRequest) text(role string) string {
	var out []string
	for _, m := range r.Messages {
		if m.Role == role {
			data, _ := json.Marshal(m.Content)
			out = append(out, string(data))
		}
	}
	return strings.Join(out, "\n")
}

func (r *personaRequest) asksTool() bool {
	return strings.Contains(r.text("user"), "needs you to respond")
}

// startPersona serves reply, which returns the text to answer with, or an HTTP
// status to fail with.
func startPersona(t *testing.T, reply func(r *personaRequest) (string, int)) (*personaServer, map[string]string) {
	t.Helper()
	ps := &personaServer{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, hr *http.Request) {
		body, _ := io.ReadAll(hr.Body)
		var r personaRequest
		_ = json.Unmarshal(body, &r)
		ps.mu.Lock()
		ps.requests = append(ps.requests, r)
		ps.mu.Unlock()
		text, status := reply(&r)
		if status != http.StatusOK {
			http.Error(w, `{"error":{"message":"down"}}`, status)
			return
		}
		usage := map[string]any{"prompt_tokens": 1000, "completion_tokens": 100, "total_tokens": 1100}
		if !r.Stream {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{
				"message": map[string]any{"role": "assistant", "content": text}, "finish_reason": "stop"}}, "usage": usage})
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, chunk := range []map[string]any{
			{"choices": []any{map[string]any{"delta": map[string]any{"content": text}}}},
			{"choices": []any{map[string]any{"delta": map[string]any{}, "finish_reason": "stop"}}, "usage": usage},
		} {
			data, _ := json.Marshal(chunk)
			_, _ = w.Write([]byte("data: " + string(data) + "\n\n"))
		}
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	t.Cleanup(srv.Close)
	return ps, map[string]string{"persona.provider.yaml": clientKitHead + "Provider\nmetadata: {name: persona}\n" +
		"spec:\n  id: persona\n  type: openai\n  model: m\n  base_url: " + srv.URL + "\n  additional_config: {api_mode: completions}\n" +
		"  pricing: {input_cost_per_1k: 0.01, output_cost_per_1k: 0.1}\n"}
}

func politeBuyer(r *personaRequest) (string, int) {
	if r.asksTool() {
		return `{"hours":"9 to 5"}`, http.StatusOK
	}
	return "Please set up my shop.", http.StatusOK
}

const buyerTurn = "  turns:\n    - {role: buyer, persona: buyer, turns: 1}\n"

func TestClientPersona_AnswersMidTurn(t *testing.T) {
	onBothPaths(t, func(t *testing.T, streaming string) {
		ps, files := startPersona(t, politeBuyer)
		eng := clientKit(t, londonClient+streaming+buyerTurn, "      1:\n"+callAsk+"      2: Your shop is open 9 to 5.\n", files)
		r := runClientKit(t, eng, 1)[0]
		require.Empty(t, r.Error)

		got := toolResults(r)
		require.NotEmpty(t, got)
		assert.JSONEq(t, `{"hours":"9 to 5"}`, got[0])
		assert.Equal(t, "Your shop is open 9 to 5.", r.Messages[len(r.Messages)-1].GetContent())

		require.Len(t, ps.requests, 2)
		ask := ps.requests[1]
		assert.Contains(t, ask.text("assistant"), "Please set up my shop.", "it has the message just sent")
		assert.Contains(t, ask.text("user"), "opening hours")
		assert.Contains(t, ask.text("system"), "London", "it sees the client's state")
		for i := range ps.requests {
			for _, role := range []string{"system", "user", "assistant"} {
				assert.NotContains(t, ps.requests[i].text(role), "AGENT-ONLY")
			}
		}
		if streaming != "" {
			return // a streamed self-play turn that calls a tool is stored twice
		}
		var roles []string
		for i := range r.Messages {
			roles = append(roles, r.Messages[i].Role)
		}
		assert.Equal(t, []string{"system", "user", "assistant", "tool", "assistant"}, roles, "one turn")
		// Two calls of 1000 in and 100 out: the message, then the answer.
		assert.InDelta(t, 0.04, r.Cost.TotalCost, 0.005)
	})
}

func TestClientPersona_RemembersItsAnswers(t *testing.T) {
	onBothPaths(t, func(t *testing.T, streaming string) {
		ps, files := startPersona(t, politeBuyer)
		eng := clientKit(t, londonClient+streaming+"  turns:\n    - {role: buyer, persona: buyer, turns: 2}\n",
			"      1:\n"+callAsk+"      2: ok\n      3: ok\n      4: ok\n", files)
		r := runClientKit(t, eng, 1)[0]
		require.Empty(t, r.Error)
		require.Len(t, ps.requests, 3)
		next := ps.requests[2]
		assert.False(t, next.asksTool(), "its second message")
		assert.Contains(t, next.text("system"), "9 to 5")
		assert.NotContains(t, ps.requests[0].text("system"), "9 to 5")
	})
}

func TestClientPersona_OutageIsInconclusive(t *testing.T) {
	onBothPaths(t, func(t *testing.T, streaming string) {
		_, files := startPersona(t, func(r *personaRequest) (string, int) {
			if r.asksTool() {
				return "", http.StatusBadRequest // not retried, so the test is quick
			}
			return politeBuyer(r)
		})
		eng := clientKit(t, londonClient+streaming+buyerTurn, "      1:\n"+callAsk+"      2: ok\n", files)
		r := runClientKit(t, eng, 1)[0]
		assert.Contains(t, r.Error, "ask_questions: the persona's answer")
		assert.True(t, r.Inconclusive)
		assert.Empty(t, r.StopReason)
	})
}

func TestClientPersona_WrongShapeFails(t *testing.T) {
	onBothPaths(t, func(t *testing.T, streaming string) {
		_, files := startPersona(t, func(r *personaRequest) (string, int) {
			if r.asksTool() {
				return "whenever", http.StatusOK
			}
			return politeBuyer(r)
		})
		eng := clientKit(t, londonClient+streaming+buyerTurn, "      1:\n"+callAsk+"      2: ok\n", files)
		r := runClientKit(t, eng, 1)[0]
		assert.Contains(t, r.Error, "does not match the tool's output_schema")
		assert.Equal(t, StopReasonClient, r.StopReason)
		assert.False(t, r.Inconclusive)
		if streaming == "" {
			assert.InDelta(t, 0.06, r.Cost.TotalCost, 0.005, "both tries are counted")
		}
	})
}

const factualBuyer = clientKitHead + `Persona
metadata: {name: buyer}
spec:
  id: buyer
  description: a buyer
  system_template: "You are a buyer. {{facts}}"
  goals: [buy]
  constraints: [be brief]
  facts: [{id: name, value: Sam}]
  fact_policy: {on_violation: %s}
`

// What the app shows the persona, and what it entered there, is not invented.
func TestClientPersona_StateCountsAsGiven(t *testing.T) {
	for _, policy := range []string{"flag", "regenerate"} {
		t.Run(policy, func(t *testing.T) {
			ps, files := startPersona(t, func(r *personaRequest) (string, int) {
				switch {
				case r.asksTool():
					return `{"hours":"0930 to 1745"}`, http.StatusOK
				case strings.Contains(r.text("system"), "0930"):
					return "As I said, 0930 to 1745, for order A-7731.", http.StatusOK
				}
				return "It's about order A-7731.", http.StatusOK
			})
			files["buyer.persona.yaml"] = fmt.Sprintf(factualBuyer, policy)
			eng := clientKit(t, strings.Replace(londonClient, "state: {", "state: {order: A-7731, ", 1)+
				"  turns:\n    - {role: buyer, persona: buyer, turns: 2}\n",
				"      1:\n"+callAsk+"      2: ok\n      3: ok\n", files)
			r := runClientKit(t, eng, 1)[0]
			require.Empty(t, r.Error)
			require.Len(t, r.ConversationAssertions.Results, 1)
			fidelity := r.ConversationAssertions.Results[0]
			assert.Equal(t, true, fidelity.Details["reliable"], fidelity.Message)
			assert.Len(t, ps.requests, 3, "nothing was regenerated")
		})
	}
}

// Something the app never showed is still invented.
func TestClientPersona_InventionIsStillFlagged(t *testing.T) {
	_, files := startPersona(t, func(*personaRequest) (string, int) { return "It's about order B-1234.", http.StatusOK })
	files["buyer.persona.yaml"] = fmt.Sprintf(factualBuyer, "flag")
	eng := clientKit(t, strings.Replace(londonClient, "state: {", "state: {order: A-7731, ", 1)+buyerTurn, "      1: ok\n", files)
	r := runClientKit(t, eng, 1)[0]
	require.Len(t, r.ConversationAssertions.Results, 1)
	assert.Contains(t, r.ConversationAssertions.Results[0].Message, `"B-1234"`)
}

// The run's timeout, not the persona, is what ended the run.
func TestClientPersona_RunTimeoutIsReportedAsOne(t *testing.T) {
	_, files := startPersona(t, func(r *personaRequest) (string, int) {
		if r.asksTool() {
			time.Sleep(1500 * time.Millisecond)
		}
		return politeBuyer(r)
	})
	eng := clientKit(t, londonClient+"  turns:\n    - {role: buyer, persona: buyer, turns: 2}\n"+
		"  conversation_assertions: [{type: content_includes_any, params: {patterns: [ok]}}]\n",
		"      1: ok\n      2:\n"+callAsk+"      3: ok\n", files)
	eng.config.Defaults.RunTimeout = "1s"
	r := runClientKit(t, eng, 1)[0]
	t.Log(r.Error, r.StopReason, r.StopLimit)
	assert.Contains(t, r.Error, "run timed out after 1s")
	assert.Equal(t, limits.LimitMaxExecutionTime, r.StopLimit)
	assert.Len(t, r.ConversationAssertions.Results, 1, "what happened before it is still checked")
	assert.True(t, r.Inconclusive)
}
