package arenaconfig

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestScenarioValidate_ExpectFailure(t *testing.T) {
	const user = "{role: user, content: hi, expect_failure: too many}"
	for name, tc := range map[string]struct{ body, want string }{
		"last message":  {"turns: [{role: user, content: hi}, " + user + "]", ""},
		"external turn": {"turns: [{role: user, content: hi}, {role: external, after: 1h, expect_failure: late}]", ""},
		"not last": {"turns: [" + user + ", {role: user, content: more}]",
			"turns[0].expect_failure: only on the last turn"},
		"judged": {"turns: [{role: user, content: hi, expect_failure: no, assertions: [{type: contains}]}]",
			"turns[0].expect_failure: the turn's assertions would not run"},
		"simulated user": {"turns: [{role: customer, persona: p, expect_failure: no}]",
			"turns[0].expect_failure: only on a user or external turn"},
		"ends waiting": {"ends_waiting: true\nturns: [" + user + "]",
			"turns[0].expect_failure: not with ends_waiting"},
		"duplex": {"duplex: {timeout: 1m}\nturns: [" + user + "]",
			"turns[0].expect_failure: not supported in duplex scenarios"},
		"twice": {"approvals: {tools: [pay]}\nturns: [{role: user, content: hi}, " +
			"{role: external, reject: {tool: pay, expect_failure: no}, expect_failure: no}]",
			"turns[1].expect_failure: reject.expect_failure says it already"},
	} {
		t.Run(name, func(t *testing.T) {
			err := waitingScenario(t, tc.body).Validate()
			if tc.want == "" {
				assert.NoError(t, err)
				return
			}
			assert.ErrorContains(t, err, tc.want)
		})
	}
}

func TestMapExternalStrings_FillsExpectFailure(t *testing.T) {
	s := waitingScenario(t, "turns: [{role: user, content: hi, expect_failure: '{who}'}]")
	require.Len(t, s.Turns, 1)
	s.Turns[0].MapExternalStrings(func(string) string { return "sam" })
	assert.Equal(t, "sam", s.Turns[0].ExpectFailure)
}
