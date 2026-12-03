package engine

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"
	"github.com/AltairaLabs/promptarena/v2/arena/statestore"

	"github.com/AltairaLabs/PromptKit/pkg/v2/config"
	"github.com/AltairaLabs/PromptKit/runtime/v2/providers"
	"github.com/AltairaLabs/PromptKit/runtime/v2/providers/mock"
	"github.com/AltairaLabs/PromptKit/runtime/v2/storage"
	"github.com/AltairaLabs/PromptKit/runtime/v2/storage/local"
	"github.com/AltairaLabs/PromptKit/runtime/v2/types"
)

const presentedKitArena = `apiVersion: promptkit.altairalabs.ai/v1alpha1
kind: Arena
metadata:
  name: presented
spec:
  prompt_configs:
    - id: analyst
      file: prompts/analyst.yaml
  providers:
    - file: providers/mock.provider.yaml
  tools:
    - file: tools/plot_chart.tool.yaml
  scenarios:
    - file: scenarios/chart.scenario.yaml
  defaults:
    output:
      dir: %s
`

const presentedPromptYAML = `apiVersion: promptkit.altairalabs.ai/v1alpha1
kind: PromptConfig
metadata:
  name: analyst
spec:
  task_type: analyst
  version: v1.0.0
  description: Charts figures.
  system_template: "You chart figures."
  allowed_tools:
    - plot_chart
`

const presentedToolYAML = `apiVersion: promptkit.altairalabs.ai/v1alpha1
kind: Tool
metadata:
  name: plot_chart
spec:
  name: plot_chart
  description: Plot a chart and present it.
  input_schema:
    type: object
  output_schema:
    type: object
  mode: mock
  mock_result:
    status: plotted
  mock_outputs:
    - file: assets/chart.png
`

const presentedScenarioYAML = `apiVersion: promptkit.altairalabs.ai/v1alpha1
kind: Scenario
metadata:
  name: chart
spec:
  id: chart
  task_type: analyst
  description: Charts Q1 sales.
  turns:
    - role: user
      content: "Chart Q1."
`

const presentedMockYAML = `scenarios:
  chart:
    turns:
      1:
        response: "plotting"
        tool_calls:
          - name: plot_chart
            arguments:
              title: Q1
      2: "Here is your chart."
`

// writeChartPNG writes a small real PNG and returns its bytes.
func writeChartPNG(t *testing.T, path string) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for x := 0; x < 8; x++ {
		img.Set(x, x, color.RGBA{52, 101, 164, 255})
	}
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, img))
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, buf.Bytes(), 0o600))
	return buf.Bytes()
}

// mediaBytes reads the bytes a storage reference resolves to.
func mediaBytes(t *testing.T, store storage.MediaStorageService, ref string) []byte {
	t.Helper()
	content, err := store.RetrieveMedia(context.Background(), storage.Reference(ref))
	require.NoError(t, err)
	require.NotNil(t, content)
	if content.FilePath != nil && *content.FilePath != "" {
		data, err := os.ReadFile(*content.FilePath)
		require.NoError(t, err)
		return data
	}
	require.NotNil(t, content.Data, "the stored media has neither a file nor data")
	data, err := base64.StdEncoding.DecodeString(*content.Data)
	require.NoError(t, err)
	return data
}

// A mock tool that presents a file stores it in the run's media storage. The
// saved run keeps the presented file on the tool result as metadata only:
// the result text names no file, and the output's ID resolves in storage to
// the asset's bytes.
func TestPresentedOutputs_StoredAndSaved(t *testing.T) {
	dir := t.TempDir()
	asset := writeChartPNG(t, filepath.Join(dir, "assets", "chart.png"))
	files := map[string]string{
		"config.arena.yaml":             fmt.Sprintf(presentedKitArena, filepath.Join(dir, "out")),
		"prompts/analyst.yaml":          presentedPromptYAML,
		"tools/plot_chart.tool.yaml":    presentedToolYAML,
		"providers/mock.provider.yaml":  cycleProviderYAML,
		"mock-responses.yaml":           presentedMockYAML,
		"scenarios/chart.scenario.yaml": presentedScenarioYAML,
	}
	for name, body := range files {
		path := filepath.Join(dir, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
		require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
	}

	eng, err := NewEngineFromConfigFile(filepath.Join(dir, "config.arena.yaml"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = eng.Close() })

	plan := &RunPlan{Combinations: []RunCombination{
		{Region: "default", ScenarioID: "chart", ProviderID: "mock-cycle"},
	}}
	runIDs, err := eng.ExecuteRuns(context.Background(), plan, 1)
	require.NoError(t, err)
	require.Len(t, runIDs, 1)

	store, ok := eng.GetStateStore().(*statestore.ArenaStateStore)
	require.True(t, ok)
	result, err := store.GetResult(context.Background(), runIDs[0])
	require.NoError(t, err)
	require.Empty(t, result.Error)

	var toolResult *types.MessageToolResult
	for i := range result.Messages {
		if tr := result.Messages[i].ToolResult; tr != nil && tr.Name == "plot_chart" {
			toolResult = tr
		}
	}
	require.NotNil(t, toolResult, "the saved run has the plot_chart result")
	require.Len(t, toolResult.Outputs, 1, "the saved tool result keeps what it presented")
	out := toolResult.Outputs[0]
	assert.Equal(t, "chart.png", out.Filename)
	assert.Equal(t, "image/png", out.MIMEType)
	assert.Equal(t, int64(len(asset)), out.SizeBytes)

	for _, p := range toolResult.Parts {
		if p.Text != nil {
			assert.NotContains(t, *p.Text, "chart.png", "the presented file is metadata, never result text")
		}
	}

	assert.Equal(t, asset, mediaBytes(t, eng.mediaStorage, out.ID), "the output's ID resolves to the asset")
	assert.False(t, filepath.IsAbs(out.ID), "the ID is a store reference, not a machine path: %s", out.ID)
	assert.True(t, strings.HasPrefix(out.ID, "runs/"+runIDs[0]+"/"),
		"the file is stored under the run it was presented in: %s", out.ID)
}

// storageRecorder is a provider that records the media storage it is given.
type storageRecorder struct {
	*mock.Provider
	got storage.MediaStorageService
}

func (s *storageRecorder) SetMediaStorageService(st storage.MediaStorageService) { s.got = st }

// Only a replay provider is handed the run's media storage: it resolves the
// stored audio references in the output it replays. A provider under test is
// not, or it would send the model a local file location.
func TestSetReplayMediaStorage(t *testing.T) {
	store, err := local.NewFileStore(local.FileStoreConfig{BaseDir: t.TempDir()})
	require.NoError(t, err)
	replay := &storageRecorder{Provider: mock.NewProvider("replayed", "m", false)}
	other := &storageRecorder{Provider: mock.NewProvider("live", "m", false)}
	registry := providers.NewRegistry()
	registry.Register(replay)
	registry.Register(other)
	cfg := &arenaconfig.Config{LoadedProviders: map[string]*config.Provider{
		"replayed": {ID: "replayed", Type: "replay"},
		"live":     {ID: "live", Type: "openai"},
	}}

	setReplayMediaStorage(registry, cfg, store)

	assert.Same(t, store, replay.got)
	assert.Nil(t, other.got)
	setReplayMediaStorage(nil, cfg, store) // no registry: nothing to set
}
