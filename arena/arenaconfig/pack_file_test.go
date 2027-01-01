package arenaconfig

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/PromptKit/runtime/v2/composition"
	"github.com/AltairaLabs/PromptKit/runtime/v2/prompt"
)

func writePack(t *testing.T, dir, body string) string {
	t.Helper()
	path := filepath.Join(dir, "p.pack.json")
	require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
	return path
}

// loadPackFile copies what a run uses into the config's own fields: the
// pack's evals (a prompt's over the pack's, by id), its id, its compositions
// and its prompts' provider keys.
func TestLoadPackFile_AppliesToConfigFields(t *testing.T) {
	dir := t.TempDir()
	writePack(t, dir, `{"id":"shop","name":"shop","version":"1.0.0",
		"requires":{"providers":["writer"]},
		"evals":[{"id":"tone","type":"contains","trigger":"every_turn","params":{"patterns":["pack"]}},
		         {"id":"len","type":"contains","trigger":"every_turn"}],
		"prompts":{
		  "draft":{"id":"draft","name":"d","version":"1.0.0","system_template":"d","provider":"writer",
		    "evals":[{"id":"tone","type":"contains","trigger":"every_turn","params":{"patterns":["prompt"]}}]},
		  "plain":{"id":"plain","name":"p","version":"1.0.0","system_template":"p"}},
		"compositions":{"flow":{"version":1,"steps":[{"id":"s","kind":"prompt","prompt_task":"draft"}]}}}`)

	cfg := &Config{PackFile: "p.pack.json"}
	require.NoError(t, cfg.loadPackFile(filepath.Join(dir, "config.arena.yaml")))

	assert.Equal(t, "shop", cfg.LoadedPackID)
	assert.Equal(t, map[string]string{"draft": "writer"}, cfg.LoadedPromptProviders)
	require.Contains(t, cfg.LoadedCompositions, "flow")
	assert.Equal(t, "s", cfg.LoadedCompositions["flow"].Steps[0].ID)

	byID := map[string]any{}
	for _, d := range cfg.LoadedEvalDefs {
		byID[d.ID] = d.Params["patterns"]
	}
	assert.Len(t, cfg.LoadedEvalDefs, 2)
	assert.Equal(t, []any{"prompt"}, byID["tone"], "the prompt's eval wins over the pack's on a shared id")
	assert.Contains(t, byID, "len")
}

// A pack whose own prompts or steps name a key its requires block does not
// declare, or declares with a non-llm role, contradicts itself and is
// refused at load.
func TestLoadPackFile_RejectsUndeclaredCallSiteKeys(t *testing.T) {
	cases := map[string]struct{ requires, want string }{
		"undeclared": {`{"providers":[]}`, `prompt "draft" names provider "writer", which the pack does not declare`},
		"wrong role": {`{"providers":[{"key":"writer","role":"inference"}]}`, `declares with role "inference"`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writePack(t, dir, `{"id":"shop","name":"shop","version":"1.0.0","requires":`+tc.requires+`,
				"prompts":{"draft":{"id":"draft","name":"d","version":"1.0.0","system_template":"d","provider":"writer"}}}`)
			cfg := &Config{PackFile: "p.pack.json"}
			err := cfg.loadPackFile(filepath.Join(dir, "config.arena.yaml"))
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
			assert.Contains(t, err.Error(), "pack file p.pack.json")
		})
	}
}

func TestApplyLoadedPack_NoPackIsANoOp(t *testing.T) {
	cfg := &Config{}
	require.NoError(t, cfg.applyLoadedPack())
	assert.Empty(t, cfg.LoadedPackID)
	assert.Nil(t, cfg.LoadedEvalDefs)
}

func comp(stepID string) *composition.Composition {
	return &composition.Composition{Version: 1, Steps: []*composition.Step{{ID: stepID}}}
}

func TestRunCompositions_ConfigWinsOverLoaded(t *testing.T) {
	cfg := &Config{
		CompositionSpecs:   map[string]*composition.Composition{"a": comp("config-a")},
		LoadedCompositions: map[string]*composition.Composition{"a": comp("pack-a"), "b": comp("pack-b")},
	}
	got := cfg.RunCompositions()
	assert.Equal(t, "config-a", got["a"].Steps[0].ID)
	assert.Equal(t, "pack-b", got["b"].Steps[0].ID)
	assert.Equal(t, "pack-a", cfg.LoadedCompositions["a"].Steps[0].ID, "the inputs are not modified")

	only := &Config{CompositionSpecs: map[string]*composition.Composition{"a": comp("config-a")}}
	assert.Equal(t, only.CompositionSpecs, only.RunCompositions())
}

func TestStepProviderKey(t *testing.T) {
	providers := map[string]string{"draft": "writer"}
	assert.Equal(t, "judge", StepProviderKey(providers, &composition.Step{PromptTask: "draft", Provider: "judge"}))
	assert.Equal(t, "writer", StepProviderKey(providers, &composition.Step{PromptTask: "draft"}))
	assert.Equal(t, prompt.RequirementKeyDefault, StepProviderKey(providers, &composition.Step{PromptTask: "plain"}))
	assert.Equal(t, prompt.RequirementKeyDefault, StepProviderKey(nil, nil))
}

// Call sites cover prompt and agent steps, nested branches included, in a
// stable order; a step on the default key, and any other kind, is not one.
func TestCompositionCallSites(t *testing.T) {
	comps := map[string]*composition.Composition{
		"z": {Steps: []*composition.Step{{ID: "agent", Kind: composition.KindAgent, PromptTask: "draft"}}},
		"a": {Steps: []*composition.Step{
			{ID: "par", Kind: composition.KindParallel, Branches: []*composition.Step{
				{ID: "inner", Kind: composition.KindPrompt, Provider: "judge"},
			}},
			{ID: "plain", Kind: composition.KindPrompt, PromptTask: "plain"},
			{ID: "tool", Kind: composition.KindTool, Provider: "ignored"},
			nil,
		}},
		"nil": nil,
	}
	sites := CompositionCallSites(comps, map[string]string{"draft": "writer"})
	assert.Equal(t, []prompt.CallSite{
		{Site: `composition "a" step "inner"`, Key: "judge"},
		{Site: `composition "z" step "agent"`, Key: "writer", NeedsTools: true},
	}, sites)
}

// A kit's own prompt config names its prompt's provider, and that wins over a
// loaded pack's; the pack fills only tasks the kit leaves unset.
func TestPromptProviders_KitPromptConfigWinsOverPack(t *testing.T) {
	dir := t.TempDir()
	writePack(t, dir, `{"id":"shop","name":"shop","version":"1.0.0",
		"requires":{"providers":["writer","drafter"]},
		"prompts":{
		  "draft":{"id":"draft","name":"d","version":"1.0.0","system_template":"d","provider":"writer"},
		  "reply":{"id":"reply","name":"r","version":"1.0.0","system_template":"r","provider":"writer"}}}`)

	kitPrompt := &prompt.Config{}
	kitPrompt.Spec.TaskType = "reply"
	kitPrompt.Spec.Provider = "drafter"
	cfg := &Config{
		PackFile:            "p.pack.json",
		LoadedPromptConfigs: map[string]*PromptConfigData{"reply": {Config: kitPrompt}, "none": {Config: &prompt.Config{}}},
	}
	cfg.collectPromptProviders()
	require.NoError(t, cfg.loadPackFile(filepath.Join(dir, "config.arena.yaml")))

	assert.Equal(t, map[string]string{"reply": "drafter", "draft": "writer"}, cfg.LoadedPromptProviders)
}

func TestPackFile_WaitingComposition(t *testing.T) {
	dir := t.TempDir()
	writePack(t, dir, `{"id":"shop","name":"shop","version":"1.0.0","prompts":{},
		"compositions":{"flow":{"version":1,"steps":[
		  {"id":"wait","kind":"await_event","event":"approved","payload_schema":"ok.json",
		   "modifiers":{"timeout":{"seconds":60,"on_timeout":"late"}}},
		  {"id":"late","kind":"tool","tool":"notify","args":{}}]}}}`)
	cfg := &Config{PackFile: "p.pack.json"}

	require.NoError(t, cfg.loadPackFile(filepath.Join(dir, "config.arena.yaml")))

	require.Contains(t, cfg.LoadedCompositions, "flow")
	assert.Equal(t, "approved", cfg.LoadedCompositions["flow"].Steps[0].Event)
}

func TestPackFile_TeamComposition(t *testing.T) {
	dir := t.TempDir()
	writePack(t, dir, `{"id":"shop","name":"shop","version":"1.0.0","prompts":{
		"lead":{"id":"lead","name":"lead","version":"1.0.0","system_template":"Lead."}},
		"compositions":{"flow":{"version":1,"steps":[
		  {"id":"solve","kind":"team","goal":"${input}","roles":["lead"],"start":["lead"],
		   "output_schema":"cause.json"}]}}}`)
	cfg := &Config{PackFile: "p.pack.json"}

	require.NoError(t, cfg.loadPackFile(filepath.Join(dir, "config.arena.yaml")))

	require.Contains(t, cfg.LoadedCompositions, "flow")
	assert.Equal(t, []string{"lead"}, cfg.LoadedCompositions["flow"].Steps[0].Roles)
}
