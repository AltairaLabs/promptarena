package clientsim

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"
)

func shopConfig() *arenaconfig.ClientConfig {
	return &arenaconfig.ClientConfig{
		State: map[string]any{
			"location": map[string]any{"lat": 51.5, "lng": -0.1},
			"page":     "/home",
			"tabs":     []any{"first", "second"},
		},
		Tools: map[string]arenaconfig.ClientToolConfig{
			"get_location": {Returns: "state.location"},
			"open_page":    {Sets: map[string]any{"page": "args.url"}, Returns: "state.page"},
			"mute":         {Sets: map[string]any{"muted": true}},
			"where": {Returns: map[string]any{
				"at": "state.location.lat", "ok": true, "tab": "state.tabs.1", "via": []any{"args.via", "gps"},
			}},
			"ask_questions": {AnsweredBy: arenaconfig.ClientAnsweredByPersona},
		},
	}
}

func call(t *testing.T, c Client, tool, args string) string {
	t.Helper()
	res, err := c.Call(context.Background(), tool, json.RawMessage(args))
	require.NoError(t, err)
	return string(res.Content)
}

func stateOf(t *testing.T, c Client) map[string]any {
	t.Helper()
	s, err := c.State(context.Background())
	require.NoError(t, err)
	return s
}

func TestLocal_ReturnsState(t *testing.T) {
	c := NewLocal(shopConfig())
	assert.JSONEq(t, `{"lat":51.5,"lng":-0.1}`, call(t, c, "get_location", `{}`))
	assert.JSONEq(t, `{"lat":51.5,"lng":-0.1}`, call(t, c, "get_location", ``), "a call with no arguments")
}

func TestLocal_SetsThenReturns(t *testing.T) {
	c := NewLocal(shopConfig())
	assert.JSONEq(t, `"/cart"`, call(t, c, "open_page", `{"url":"/cart"}`))
	assert.Equal(t, "/cart", stateOf(t, c)["page"])
}

func TestLocal_ResolvesNested(t *testing.T) {
	c := NewLocal(shopConfig())
	assert.JSONEq(t, `{"at":51.5,"ok":true,"tab":"second","via":["wifi","gps"]}`,
		call(t, c, "where", `{"via":"wifi"}`))
}

func TestLocal_KeepsLargeNumbers(t *testing.T) {
	c := NewLocal(shopConfig())
	assert.Equal(t, `12345678901234567890`, call(t, c, "open_page", `{"url":12345678901234567890}`))
}

func TestLocal_MissingPath(t *testing.T) {
	c := NewLocal(shopConfig())
	_, err := c.Call(context.Background(), "open_page", json.RawMessage(`{}`))
	assert.EqualError(t, err, "open_page: args.url: not found")
	assert.Equal(t, "/home", stateOf(t, c)["page"], "a failed call changes nothing")
}

func TestLocal_BadArguments(t *testing.T) {
	_, err := NewLocal(shopConfig()).Call(context.Background(), "open_page", json.RawMessage(`[1]`))
	assert.ErrorContains(t, err, "open_page: arguments")
}

func TestLocal_SetsOnlyReturnsEmptyObject(t *testing.T) {
	c := NewLocal(shopConfig())
	assert.Equal(t, `{}`, call(t, c, "mute", `{}`), "fits a tool whose output_schema is an object")
	assert.Equal(t, true, stateOf(t, c)["muted"])
}

func TestLocal_Serves(t *testing.T) {
	c := NewLocal(shopConfig())
	assert.True(t, c.Serves("get_location"))
	assert.False(t, c.Serves("ask_questions"), "the persona answers it, not the client")
	assert.False(t, c.Serves("other"))
	_, err := c.Call(context.Background(), "other", nil)
	assert.EqualError(t, err, "other: the client has no such tool")
	assert.NoError(t, c.Close())
}

func TestLocal_DoesNotShareConfig(t *testing.T) {
	cfg := shopConfig()
	a, b := NewLocal(cfg), NewLocal(cfg)
	stateOf(t, a)["location"].(map[string]any)["lat"] = 0.0
	change := map[string]any{"location": map[string]any{"lat": 53.8}}
	require.NoError(t, a.SetState(context.Background(), change))
	change["location"].(map[string]any)["lat"] = 0.0

	assert.Equal(t, map[string]any{"lat": 53.8}, stateOf(t, a)["location"], "replaced whole, and kept a copy")
	assert.Equal(t, "/home", stateOf(t, a)["page"], "keys not named stay")
	want := map[string]any{"lat": 51.5, "lng": -0.1}
	assert.Equal(t, want, stateOf(t, b)["location"])
	assert.Equal(t, want, cfg.State["location"])
}

// A config built in Go holds whatever types its author used.
func TestLocal_GoValues(t *testing.T) {
	type place struct {
		City string `json:"city"`
	}
	cfg := &arenaconfig.ClientConfig{
		State: map[string]any{
			"location": map[string]string{"city": "London"}, "shop": place{City: "Leeds"},
			"orders": map[any]any{1: "A-1"}, "tags": []string{"x", "y"},
			"day": time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC),
		},
		Tools: map[string]arenaconfig.ClientToolConfig{
			"get": {Returns: map[string]string{"city": "state.location.city", "shop": "state.shop.city",
				"order": "state.orders.1", "tag": "state.tags.1", "day": "state.day"}},
		},
	}
	c := NewLocal(cfg)
	assert.JSONEq(t, `{"city":"London","shop":"Leeds","order":"A-1","tag":"y","day":"2026-01-05"}`, call(t, c, "get", `{}`))
	require.NoError(t, c.SetState(context.Background(), map[string]any{"location": place{City: "York"}}))
	assert.Equal(t, map[string]any{"city": "York"}, stateOf(t, c)["location"])
}
