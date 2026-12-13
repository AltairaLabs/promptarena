package arenaconfig

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/AltairaLabs/PromptKit/pkg/v2/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// freshInferenceConfig returns a Config with LoadedInferenceProviders
// pre-initialized, matching the state LoadConfig hands to
// validateInferenceDefaults.
func freshInferenceConfig() *Config {
	return &Config{
		LoadedInferenceProviders: make(map[string]*config.Provider),
	}
}

func TestRoleInference_AcceptedByValidator(t *testing.T) {
	p := &config.Provider{Role: config.RoleInference}
	if err := p.ValidateRole(); err != nil {
		t.Fatalf("role: inference must validate cleanly: %v", err)
	}
	if p.GetRole() != config.RoleInference {
		t.Errorf("GetRole = %q, want %q", p.GetRole(), config.RoleInference)
	}
}

func TestValidateInferenceDefaults_NilSectionAccepted(t *testing.T) {
	c := freshInferenceConfig()
	// No Defaults.Inference set — must not error.
	if err := c.validateInferenceDefaults(); err != nil {
		t.Fatalf("validateInferenceDefaults: %v", err)
	}
}

func TestValidateInferenceDefaults_EmptyIDsAccepted(t *testing.T) {
	c := freshInferenceConfig()
	c.Defaults.Inference = &config.InferenceDefaults{} // all task fields empty
	if err := c.validateInferenceDefaults(); err != nil {
		t.Fatalf("zero-value InferenceDefaults must validate: %v", err)
	}
}

func TestValidateInferenceDefaults_KnownIDsAccepted(t *testing.T) {
	c := freshInferenceConfig()
	c.LoadedInferenceProviders["hf"] = &config.Provider{ID: "hf", Type: "huggingface", Role: config.RoleInference}
	c.Defaults.Inference = &config.InferenceDefaults{
		AudioClassifier: "hf",
		TextClassifier:  "hf",
		ImageClassifier: "hf",
		VideoClassifier: "hf",
		Embedder:        "hf",
	}
	if err := c.validateInferenceDefaults(); err != nil {
		t.Fatalf("validateInferenceDefaults: %v", err)
	}
}

func TestValidateInferenceDefaults_UnknownIDRejected(t *testing.T) {
	for _, tc := range []struct {
		name    string
		mutate  func(d *config.InferenceDefaults)
		errSubs string
	}{
		{"audio", func(d *config.InferenceDefaults) { d.AudioClassifier = "nope" }, "audio_classifier"},
		{"text", func(d *config.InferenceDefaults) { d.TextClassifier = "nope" }, "text_classifier"},
		{"image", func(d *config.InferenceDefaults) { d.ImageClassifier = "nope" }, "image_classifier"},
		{"video", func(d *config.InferenceDefaults) { d.VideoClassifier = "nope" }, "video_classifier"},
		{"embedder", func(d *config.InferenceDefaults) { d.Embedder = "nope" }, "embedder"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := freshInferenceConfig()
			c.LoadedInferenceProviders["hf"] = &config.Provider{ID: "hf", Type: "huggingface", Role: config.RoleInference}
			d := &config.InferenceDefaults{}
			tc.mutate(d)
			c.Defaults.Inference = d
			err := c.validateInferenceDefaults()
			if err == nil {
				t.Fatalf("expected error for unknown %s id", tc.name)
			}
			if !strings.Contains(err.Error(), tc.errSubs) {
				t.Errorf("error %q should mention %q", err.Error(), tc.errSubs)
			}
			if !strings.Contains(err.Error(), "nope") {
				t.Errorf("error %q should name the offending id", err.Error())
			}
			if !strings.Contains(err.Error(), "role: inference") {
				t.Errorf("error %q should mention role: inference so users know how to fix", err.Error())
			}
		})
	}
}

// The per-task keys read as if each task had its own default, but the
// registry holds one. The first key set wins for every task; the others are
// reported so the config does not silently mean something else.
func TestInferenceDefaultID_FirstKeyWinsAndOthersAreReported(t *testing.T) {
	d := &config.InferenceDefaults{
		AudioClassifier: "audio-hf",
		TextClassifier:  "text-hf",
		ImageClassifier: "audio-hf",
		Embedder:        "text-hf",
	}
	assert.Equal(t, "text-hf", InferenceDefaultID(d))
	assert.Equal(t, []string{"audio-hf"}, ignoredInferenceDefaults(d))
}

func TestInferenceDefaultID_OneProviderEverywhereIgnoresNothing(t *testing.T) {
	d := &config.InferenceDefaults{AudioClassifier: "hf", TextClassifier: "hf", Embedder: "hf"}
	assert.Equal(t, "hf", InferenceDefaultID(d))
	assert.Empty(t, ignoredInferenceDefaults(d))
	assert.Equal(t, "", InferenceDefaultID(nil))
}

func TestSplitInferenceDefaultsWarning(t *testing.T) {
	for _, tc := range []struct {
		name     string
		defaults *config.InferenceDefaults
		want     string
	}{
		{"no section", nil, ""},
		{"no keys set", &config.InferenceDefaults{}, ""},
		{"single key", &config.InferenceDefaults{AudioClassifier: "audio-hf"}, ""},
		{
			"same provider on every key",
			&config.InferenceDefaults{
				TextClassifier: "hf", AudioClassifier: "hf", ImageClassifier: "hf",
				VideoClassifier: "hf", Embedder: "hf",
			},
			"",
		},
		{
			"different providers, text key wins",
			&config.InferenceDefaults{
				AudioClassifier: "audio-hf", TextClassifier: "text-hf",
				ImageClassifier: "audio-hf", Embedder: "embed-hf",
			},
			"defaults.inference names more than one provider (text-hf, audio-hf, embed-hf), " +
				"but one default serves every task: text-hf; set provider on each check that needs another",
		},
		{
			"different providers without a text key, audio key wins",
			&config.InferenceDefaults{VideoClassifier: "video-hf", AudioClassifier: "audio-hf"},
			"defaults.inference names more than one provider (audio-hf, video-hf), " +
				"but one default serves every task: audio-hf; set provider on each check that needs another",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &Config{Defaults: Defaults{Inference: tc.defaults}}
			assert.Equal(t, tc.want, c.splitInferenceDefaultsWarning())
		})
	}
}

// writeInferenceProvider writes a role: inference provider file whose id is id.
func writeInferenceProvider(t *testing.T, dir, id string) {
	t.Helper()
	content := `apiVersion: promptkit.altairalabs.ai/v1alpha1
kind: Provider
metadata:
  name: ` + id + `
spec:
  id: ` + id + `
  type: huggingface
  role: inference
  model: some/model
`
	require.NoError(t, os.WriteFile(filepath.Join(dir, id+".yaml"), []byte(content), 0o600))
}

// loadWithInferenceDefaults loads a config with providers a and b and the given
// defaults.inference block, and returns the warnings `promptarena validate`
// would show.
func loadWithInferenceDefaults(t *testing.T, inference string) []string {
	t.Helper()
	t.Setenv("PROMPTKIT_SCHEMA_SOURCE", "local")
	dir := t.TempDir()
	writeInferenceProvider(t, dir, "a")
	writeInferenceProvider(t, dir, "b")
	path := writeArenaConfig(t, dir, `  providers:
    - file: a.yaml
    - file: b.yaml
  defaults:
    inference:
`+inference)
	cfg, err := LoadConfig(path)
	require.NoError(t, err, "split inference defaults warn; they do not fail the load")
	return cfg.ValidationWarnings
}

func TestLoadConfig_WarnsWhenInferenceDefaultsNameDifferentProviders(t *testing.T) {
	warnings := loadWithInferenceDefaults(t, `      audio_classifier: b
      text_classifier: a
`)
	assert.Contains(t, warnings,
		"defaults.inference names more than one provider (a, b), but one default serves every task: a; "+
			"set provider on each check that needs another")
}

func TestLoadConfig_NoSplitWarningForOneInferenceProvider(t *testing.T) {
	for name, inference := range map[string]string{
		"same provider on two keys": "      audio_classifier: b\n      text_classifier: b\n",
		"single key":                "      audio_classifier: b\n",
	} {
		t.Run(name, func(t *testing.T) {
			warnings := strings.Join(loadWithInferenceDefaults(t, inference), "\n")
			assert.NotContains(t, warnings, "defaults.inference")
		})
	}
}
