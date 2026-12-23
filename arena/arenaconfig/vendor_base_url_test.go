package arenaconfig

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A provider that sets base_url sends the key its credential names, or none: a
// vendor's own address written out in full, with no credential, gets a 401 from
// PromptKit's next release on. The address is the default, so it can go.
func TestShippedProviders_NoVendorBaseURLWithoutCredential(t *testing.T) {
	vendor := regexp.MustCompile(`(?m)^\s*base_url:.*(api\.openai\.com|api\.anthropic\.com|googleapis\.com|` +
		`api\.cartesia\.ai|api\.elevenlabs\.io|api\.voyageai\.com|api\.cohere\.)`)
	checked := 0
	var bad []string
	for _, root := range []string{"../../examples", "../templates/builtin", "../integration-test"} {
		err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.Contains(path, "provider") {
				return err
			}
			if ext := filepath.Ext(path); ext != ".yaml" && ext != ".yml" && ext != ".tmpl" {
				return nil
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			checked++
			if vendor.Match(data) && !strings.Contains(string(data), "credential:") {
				bad = append(bad, path)
			}
			return nil
		})
		require.NoError(t, err)
	}
	assert.Greater(t, checked, 50, "the walk found the shipped providers")
	assert.Empty(t, bad, "remove base_url, or name the key in a credential block")
}
