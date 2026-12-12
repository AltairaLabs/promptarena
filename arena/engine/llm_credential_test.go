package engine

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/AltairaLabs/PromptKit/pkg/v2/config"
	"github.com/AltairaLabs/PromptKit/runtime/v2/credentials"
	"github.com/AltairaLabs/PromptKit/runtime/v2/providers"
	"github.com/AltairaLabs/PromptKit/runtime/v2/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// authRecorder is an OpenAI-compatible endpoint that records the
// Authorization header of every request it receives.
type authRecorder struct {
	mu   sync.Mutex
	auth []string
}

func (a *authRecorder) server(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		a.auth = append(a.auth, r.Header.Get("Authorization"))
		a.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"x","object":"chat.completion","model":"m",` +
			`"choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],` +
			`"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func (a *authRecorder) headers() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.auth...)
}

func sendOneTurn(t *testing.T, p providers.Provider) {
	t.Helper()
	_, err := p.Predict(context.Background(), providers.PredictionRequest{
		Messages: []types.Message{{Role: "user", Content: "hi"}},
	})
	require.NoError(t, err)
}

// A type: openai provider pointed at a gateway with no credential block used
// to send OPENAI_API_KEY to the gateway, handing it the OpenAI account.
func TestCreateProviderImpl_VendorKeyNotSentToGateway(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "sk-vendor-secret")
	t.Setenv("OPENAI_TOKEN", "")
	rec := &authRecorder{}
	srv := rec.server(t)

	p, err := createProviderImpl(t.TempDir(), &config.Provider{
		ID: "gw", Type: "openai", Model: "m", BaseURL: srv.URL + "/v1",
	})
	require.NoError(t, err)
	sendOneTurn(t, p)

	require.Len(t, rec.headers(), 1)
	assert.Empty(t, rec.headers()[0], "the vendor key must not reach a non-vendor host")
}

// Naming the variable sends it, even when it is the vendor's own variable:
// that is the user saying this host should have it.
func TestCreateProviderImpl_ExplicitCredentialEnvReachesGateway(t *testing.T) {
	t.Setenv("GATEWAY_KEY", "gw-key")
	rec := &authRecorder{}
	srv := rec.server(t)

	p, err := createProviderImpl(t.TempDir(), &config.Provider{
		ID: "gw", Type: "openai", Model: "m", BaseURL: srv.URL + "/v1",
		Credential: &config.CredentialConfig{CredentialEnv: "GATEWAY_KEY"},
	})
	require.NoError(t, err)
	sendOneTurn(t, p)

	require.Len(t, rec.headers(), 1)
	assert.Equal(t, "Bearer gw-key", rec.headers()[0])
}

// A relative credential_file used to resolve against the working directory,
// so a kit run from anywhere but its own folder could not find its key.
func TestCreateProviderImpl_CredentialFileIsRelativeToConfig(t *testing.T) {
	configDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(configDir, "key.txt"), []byte("file-key\n"), 0o600))
	t.Chdir(t.TempDir())
	rec := &authRecorder{}
	srv := rec.server(t)

	p, err := createProviderImpl(configDir, &config.Provider{
		ID: "gw", Type: "openai", Model: "m", BaseURL: srv.URL + "/v1",
		Credential: &config.CredentialConfig{CredentialFile: "key.txt"},
	})
	require.NoError(t, err)
	sendOneTurn(t, p)

	require.Len(t, rec.headers(), 1)
	assert.Equal(t, "Bearer file-key", rec.headers()[0])
}

func TestResolveLLMCredential_VendorHostsKeepTheirDefaultKey(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "sk-openai")
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant")
	t.Setenv("GEMINI_API_KEY", "g-key")
	cases := []struct {
		typ, baseURL, want string
	}{
		{"openai", "", "sk-openai"},
		{"openai", "https://api.openai.com/v1", "sk-openai"},
		{"claude", "https://api.anthropic.com", "sk-ant"},
		{"gemini", "https://generativelanguage.googleapis.com/v1beta", "g-key"},
		{"openai", "https://openrouter.ai/api/v1", ""},
		{"claude", "http://localhost:4000", ""},
		{"openai", "https://api.openai.com.evil.example/v1", ""},
	}
	for _, c := range cases {
		t.Run(c.typ+" "+c.baseURL, func(t *testing.T) {
			p := &config.Provider{ID: "p", Type: c.typ, BaseURL: c.baseURL}
			cred, err := resolveLLMCredential(context.Background(),
				credentials.ResolverConfig{ProviderType: c.typ}, p)
			require.NoError(t, err)
			got := ""
			if k, ok := cred.(*credentials.APIKeyCredential); ok {
				got = k.APIKey()
			}
			assert.Equal(t, c.want, got)
		})
	}
}
