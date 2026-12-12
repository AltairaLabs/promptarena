package arenaconfig

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// writeProviderWithID writes file declaring a provider whose id is id.
func writeProviderWithID(t *testing.T, dir, file, id, model string) {
	t.Helper()
	content := `apiVersion: promptkit.altairalabs.ai/v1alpha1
kind: Provider
metadata:
  name: ` + id + `
spec:
  id: ` + id + `
  type: openai
  model: ` + model + `
`
	require.NoError(t, os.WriteFile(filepath.Join(dir, file), []byte(content), 0o600))
}

// Two provider files with the same id used to load, the later replacing the
// earlier, so a run silently tested a different model than one file said.
func TestLoadConfig_RejectsDuplicateProviderIDs(t *testing.T) {
	t.Setenv("PROMPTKIT_SCHEMA_SOURCE", "local")
	dir := t.TempDir()
	writeProviderWithID(t, dir, "a.yaml", "main", "gpt-4o")
	writeProviderWithID(t, dir, "b.yaml", "main", "gpt-4o-mini")
	configPath := writeArenaConfig(t, dir, `  providers:
    - file: a.yaml
    - file: b.yaml
  defaults:
    concurrency: 1
`)

	_, err := LoadConfig(configPath)
	require.Error(t, err)
	assert.Contains(t, err.Error(), `provider id "main" is declared by both`)
	assert.Contains(t, err.Error(), "a.yaml")
	assert.Contains(t, err.Error(), "b.yaml")
}

func TestLoadConfig_SameProviderFileTwiceIsNotADuplicate(t *testing.T) {
	t.Setenv("PROMPTKIT_SCHEMA_SOURCE", "local")
	dir := t.TempDir()
	writeProviderWithID(t, dir, "a.yaml", "main", "gpt-4o")
	configPath := writeArenaConfig(t, dir, `  providers:
    - file: a.yaml
    - file: a.yaml
  defaults:
    concurrency: 1
`)

	cfg, err := LoadConfig(configPath)
	require.NoError(t, err)
	assert.Equal(t, "gpt-4o", cfg.LoadedProviders["main"].Model)
}
