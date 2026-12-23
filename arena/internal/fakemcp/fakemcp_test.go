package fakemcp

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// serve sends the lines to a server and returns what it wrote, by id.
func serve(t *testing.T, variant string, lines ...string) map[string]string {
	t.Helper()
	var out bytes.Buffer
	Serve(strings.NewReader(strings.Join(lines, "\n")+"\n"), &out, variant)
	replies := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		var m struct {
			ID json.RawMessage `json:"id"`
		}
		require.NoError(t, json.Unmarshal([]byte(line), &m))
		replies[string(m.ID)] = line
	}
	return replies
}

func call(id, name, args string) string {
	return `{"id":` + id + `,"method":"tools/call","params":{"name":"` + name + `","arguments":` + args + `}}`
}

func TestServe(t *testing.T) {
	got := serve(t, Full,
		`{"id":1,"method":"initialize"}`, `{"method":"notifications/initialized"}`, `not json`,
		`{"id":2,"method":"ping"}`, `{"id":3,"method":"tools/list"}`, `{"id":4,"method":"other"}`,
		call("5", "set_client_state", `{"state":{"page":"/a"}}`), call("6", "get_client_state", `{}`),
		call("7", "open_page", `{"path":"/b"}`), call("8", "get_client_state", `{}`),
		call("9", "screenshot", `{}`), call("10", "broken", `{}`),
		call("11", "buy", `{}`), `{"id":"ask-1","result":{"action":"accept","content":{"confirm":true}}}`,
	)
	assert.Contains(t, got["1"], "fake-shop")
	assert.Contains(t, got["2"], `"result":{}`)
	assert.Contains(t, got["3"], "get_client_state")
	assert.Contains(t, got["4"], "method not found")
	assert.Contains(t, got["6"], `/a`)
	assert.Contains(t, got["8"], `/b`)
	assert.Contains(t, got["9"], Pixel)
	assert.Contains(t, got["10"], `"isError":true`)
	assert.Contains(t, got[`"ask-1"`], "Pay 20 pounds?")
	assert.Contains(t, got["11"], `\"paid\":true`)
}

func TestServe_Declined(t *testing.T) {
	got := serve(t, NoState, `{"id":3,"method":"tools/list"}`,
		call("11", "buy", `{}`), `{"id":12,"result":{}}`, `{"id":"ask-1","result":{"action":"decline"}}`)
	assert.NotContains(t, got["3"], "client_state")
	assert.Contains(t, got["11"], `\"paid\":false`)
}
