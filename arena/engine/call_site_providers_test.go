package engine

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"

	"github.com/AltairaLabs/PromptKit/runtime/v2/composition"
	"github.com/AltairaLabs/PromptKit/runtime/v2/evals"
	"github.com/AltairaLabs/PromptKit/runtime/v2/providers"
	"github.com/AltairaLabs/PromptKit/runtime/v2/providers/mock"
	"github.com/AltairaLabs/PromptKit/runtime/v2/workflow"
)

// callSiteBinding binds keys to providers; wrong names a key bound to an
// inference provider.
type callSiteBinding struct {
	llm   map[string]providers.Provider
	wrong string
}

func (b callSiteBinding) LLM(key string) (providers.Provider, error) {
	if key == b.wrong {
		return nil, evals.ErrWrongKind
	}
	if p, ok := b.llm[key]; ok {
		return p, nil
	}
	return nil, evals.ErrUnboundKey
}

func (b callSiteBinding) Classifier(string) (any, error) { return nil, evals.ErrUnboundKey }

// callSiteEngine is an engine whose config has one composition "c" with one
// step "s" of the given kind naming key, and no pack at all.
func callSiteEngine(kind composition.StepKind, key string, binding evals.ProviderBinding) *Engine {
	return &Engine{
		config: &arenaconfig.Config{CompositionSpecs: map[string]*composition.Composition{
			"c": {Version: 1, Steps: []*composition.Step{{ID: "s", Kind: kind, PromptTask: "q", Provider: key}}},
		}},
		evalOrchestrator: &EvalOrchestrator{providerBinding: binding},
	}
}

// A composition step whose key this config binds nothing to, or binds to the
// wrong kind, fails the run before it starts, as sdk.Open does
// (promptarena#298). The config's wiring is the whole check: a kit declares
// no requires block, and needs none to run a step on a provider it wires.
func TestCheckCallSiteProviders(t *testing.T) {
	textOnly := mock.NewProvider("judge-model", "m", false)
	tools := mock.NewToolProvider("tool-model", "m", false, nil)
	binding := callSiteBinding{llm: map[string]providers.Provider{"judge": textOnly, "agentic": tools}, wrong: "wrongkind"}

	cases := []struct {
		kind composition.StepKind
		key  string
		want string // "" passes
	}{
		{composition.KindPrompt, "judge", ""},
		{composition.KindAgent, "agentic", ""},
		{composition.KindPrompt, "unbound", "binds nothing to"},
		{composition.KindPrompt, "wrongkind", "inference provider"},
		{composition.KindAgent, "judge", "without tool support"},
	}
	for _, tc := range cases {
		t.Run(string(tc.kind)+"/"+tc.key, func(t *testing.T) {
			err := callSiteEngine(tc.kind, tc.key, binding).checkCallSiteProviders()
			if tc.want == "" {
				assert.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
			assert.Contains(t, err.Error(), `composition "c" step "s"`)
		})
	}

	assert.ErrorContains(t, callSiteEngine(composition.KindPrompt, "judge", nil).checkCallSiteProviders(),
		"wires no providers")
	assert.NoError(t, callSiteEngine(composition.KindPrompt, "", nil).checkCallSiteProviders(),
		"a step naming no key runs on the default and needs no binding")
}

// A step that names no key of its own takes its prompt task's key from
// LoadedPromptProviders, and is checked against the binding on that key.
func TestCheckCallSiteProviders_PromptProviderKey(t *testing.T) {
	e := callSiteEngine(composition.KindPrompt, "", callSiteBinding{})
	e.config.LoadedPromptProviders = map[string]string{"q": "writer"}

	err := e.checkCallSiteProviders()
	require.Error(t, err)
	assert.Contains(t, err.Error(), `composition "c" step "s" names provider "writer"`)
}

// A prompt that a workflow state runs needs a provider with tool support, by
// PromptKit's call-site rule: the state is offered the transition tool. A
// prompt no state runs, declaring no tools, does not.
func TestInitPromptProviders_StatePromptNeedsTools(t *testing.T) {
	textOnly := mock.NewProvider("text-model", "m", false)
	binding := callSiteBinding{llm: map[string]providers.Provider{"drafter": textOnly}}
	engine := func(states map[string]*workflow.State) *Engine {
		cfg := &arenaconfig.Config{LoadedPromptProviders: map[string]string{"reply": "drafter"}}
		if states != nil {
			cfg.WorkflowSpec = &workflow.Spec{Version: 1, Entry: "s", States: states}
		}
		return &Engine{config: cfg, evalOrchestrator: &EvalOrchestrator{providerBinding: binding}}
	}

	plain := engine(nil)
	require.NoError(t, plain.initPromptProviders())
	assert.Same(t, textOnly, plain.promptCallProviders["reply"])

	err := engine(map[string]*workflow.State{"s": {PromptTask: "reply"}}).initPromptProviders()
	require.Error(t, err)
	assert.Contains(t, err.Error(), `prompt "reply" uses tools and names provider "drafter"`)
}
