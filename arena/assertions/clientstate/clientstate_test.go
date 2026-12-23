package clientstate

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/PromptKit/runtime/v2/evals"
)

func eval(t *testing.T, ctx context.Context, params map[string]any) *evals.EvalResult { //nolint:revive // t first, as helpers have it
	t.Helper()
	res, err := (&Handler{}).Eval(ctx, nil, params)
	require.NoError(t, err)
	return res
}

func withShop() context.Context {
	return WithState(context.Background(), func(context.Context) (map[string]any, error) {
		return map[string]any{
			"page": "/order-confirmed", "count": 2.0, "cart": []any{map[string]any{"sku": "A-1"}}, "paid": nil,
		}, nil
	})
}

func TestClientState_Scores(t *testing.T) {
	for name, tc := range map[string]struct {
		params map[string]any
		score  float64
		says   string
	}{
		"equal":          {map[string]any{"path": "page", "equals": "/order-confirmed"}, 1, `page is "/order-confirmed"`},
		"not equal":      {map[string]any{"path": "page", "equals": "/cart"}, 0, `page is "/order-confirmed", want "/cart"`},
		"int and float":  {map[string]any{"path": "count", "equals": 2}, 1, "count is 2"},
		"into a list":    {map[string]any{"path": "cart.0.sku", "equals": "A-1"}, 1, `cart.0.sku is "A-1"`},
		"whole object":   {map[string]any{"path": "cart", "equals": []any{map[string]any{"sku": "A-1"}}}, 1, "cart is"},
		"null":           {map[string]any{"path": "paid", "equals": nil}, 1, "paid is null"},
		"regex":          {map[string]any{"path": "page", "regex": "^/order"}, 1, `page is "/order-confirmed"`},
		"regex no match": {map[string]any{"path": "page", "regex": "^/cart"}, 0, "does not match ^/cart"},
		"regex on json":  {map[string]any{"path": "cart", "regex": `"sku":"A-1"`}, 1, "cart is"},
		"missing":        {map[string]any{"path": "pag", "equals": "/order-confirmed"}, 0, "pag: not found"},
	} {
		t.Run(name, func(t *testing.T) {
			res := eval(t, withShop(), tc.params)
			assert.Empty(t, res.Error)
			require.NotNil(t, res.Score)
			assert.InDelta(t, tc.score, *res.Score, 0)
			assert.Contains(t, res.Explanation, tc.says)
		})
	}
}

func TestClientState_Errors(t *testing.T) {
	broken := WithState(context.Background(), func(context.Context) (map[string]any, error) { return nil, assert.AnError })
	for name, tc := range map[string]struct {
		ctx    context.Context
		params map[string]any
		want   string
	}{
		"no client": {context.Background(), map[string]any{"path": "page", "equals": 1}, "the scenario has no client block"},
		"no path":   {withShop(), map[string]any{"equals": 1}, "path is required"},
		"neither":   {withShop(), map[string]any{"path": "page"}, "set one of equals and regex"},
		"both":      {withShop(), map[string]any{"path": "page", "equals": 1, "regex": "a"}, "set one of equals and regex"},
		"bad regex": {withShop(), map[string]any{"path": "page", "regex": "("}, "invalid regex"},
		"no state":  {broken, map[string]any{"path": "page", "equals": 1}, assert.AnError.Error()},
	} {
		t.Run(name, func(t *testing.T) {
			res := eval(t, tc.ctx, tc.params)
			assert.Contains(t, res.Error, tc.want)
			assert.Nil(t, res.Score, "a check that could not be made has no score")
		})
	}
}

func TestClientState_Registered(t *testing.T) {
	assert.Equal(t, "client_state", (&Handler{}).Type())
	h, err := evals.NewEvalTypeRegistry().Get(TypeName)
	require.NoError(t, err)
	assert.Equal(t, TypeName, h.Type())
}

func TestClientState_DatesAndLargeNumbers(t *testing.T) {
	ctx := WithState(context.Background(), func(context.Context) (map[string]any, error) {
		return map[string]any{"day": "2026-01-05", "id": json.Number("9007199254740993"), "n": 1}, nil
	})
	day := time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		path  string
		want  any
		score float64
	}{
		"date from yaml":   {"day", day, 1},
		"another date":     {"day", day.AddDate(0, 0, 1), 0},
		"large number":     {"id", 9007199254740993, 1},
		"one less":         {"id", 9007199254740992, 0},
		"int equals float": {"n", 1.0, 1},
	} {
		t.Run(name, func(t *testing.T) {
			res := eval(t, ctx, map[string]any{"path": tc.path, "equals": tc.want})
			require.NotNil(t, res.Score)
			assert.InDelta(t, tc.score, *res.Score, 0, res.Explanation)
		})
	}
}
