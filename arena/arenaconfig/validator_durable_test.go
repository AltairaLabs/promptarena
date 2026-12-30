package arenaconfig

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/AltairaLabs/PromptKit/runtime/v2/composition"
)

func TestValidateDurable_WarnsThatRunRefuses(t *testing.T) {
	yes, no := true, false
	v := NewConfigValidatorWithPath(&Config{CompositionSpecs: map[string]*composition.Composition{
		"release": {Durable: &yes}, "audit": {Durable: &yes}, "triage": {Durable: &no}, "plain": {},
	}}, "")
	v.validateDurable()

	assert.Equal(t, []string{
		`compositions["audit"]: durable: true is valid, but promptarena run refuses it, because it keeps runs in memory`,
		`compositions["release"]: durable: true is valid, but promptarena run refuses it, because it keeps runs in memory`,
	}, v.GetWarnings())
}
