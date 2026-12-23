package engine

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"
	_ "github.com/AltairaLabs/promptarena/v2/arena/inferencemock" // registers the keyless "mock" inference type

	"github.com/AltairaLabs/PromptKit/pkg/v2/config"
	"github.com/AltairaLabs/PromptKit/runtime/v2/inference"
	_ "github.com/AltairaLabs/PromptKit/runtime/v2/inference/all" // registers inference backend factories via init()
	"github.com/AltairaLabs/PromptKit/runtime/v2/providers/base"
)

// buildInferenceRegistry builds the inference providers every classifier-backed
// check resolves (topic_policy, audio_emotion, image_moderation, the text
// classifiers): one per `providers:` entry with role: inference. Those checks
// ask for an inference.Provider, through the binding when they name a key and
// through the registry's default when they name none.
//
// It mirrors the SDK's host side. The default is the provider a
// defaults.inference entry names, else the first by id. A provider that cannot
// be built is skipped and reported in the returned error rather than failing
// the rest, so one bad entry does not disable every other classifier; a check
// that names the skipped one then reports it unbound. Returns (nil, nil) when
// no inference providers are configured.
func buildInferenceRegistry(cfg *arenaconfig.Config) (*inference.Registry, error) {
	if cfg == nil || len(cfg.LoadedInferenceProviders) == 0 {
		return nil, nil
	}
	ids := make([]string, 0, len(cfg.LoadedInferenceProviders))
	for id := range cfg.LoadedInferenceProviders {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	reg := inference.NewRegistry()
	var errs []error
	for _, id := range ids {
		p, err := buildInferenceProvider(cfg.ConfigDir, id, cfg.LoadedInferenceProviders[id])
		if err != nil {
			errs = append(errs, fmt.Errorf("inference provider %s: %w", id, err))
			continue
		}
		if err := reg.Register(id, p); err != nil {
			errs = append(errs, err)
		}
	}
	if def := arenaconfig.InferenceDefaultID(cfg.Defaults.Inference); def != "" {
		if err := reg.SetDefault(def); err != nil {
			errs = append(errs, fmt.Errorf("defaults.inference: %w", err))
		}
	}
	if len(reg.IDs()) == 0 {
		return nil, errors.Join(errs...)
	}
	return reg, errors.Join(errs...)
}

// buildInferenceProvider resolves the provider's credential and constructs it
// for its type, instrumented so every call reports inference metrics.
func buildInferenceProvider(configDir, id string, p *config.Provider) (inference.Provider, error) {
	if p == nil {
		return nil, errors.New("no provider definition")
	}
	// With a base_url, the runtime sends only a key the config names.
	cred, err := inference.ResolveCredential(context.Background(), p.Type, configDir, p.Credential)
	if err != nil {
		return nil, fmt.Errorf("resolving credential: %w", err)
	}
	// A vendor endpoint without a key would fail every call, and a check that
	// names no provider would then error instead of skipping. Refusing it here
	// keeps a kit that declares, say, a Hugging Face classifier runnable
	// without HF_TOKEN. A self-hosted endpoint (base_url set) may need no key.
	if vendorInferenceTypes[p.Type] && strings.TrimSpace(p.BaseURL) == "" &&
		base.APIKeyFromCredential(cred) == "" {
		return nil, errors.New("no api key configured (set credential.api_key or credential.credential_env, " +
			"or export the provider's default key variable such as OPENAI_API_KEY or HF_TOKEN)")
	}
	// headers, request_timeout, http_transport and rate_limit apply to an
	// inference provider as to any capability provider.
	tuning, err := config.CapabilityHTTPTuning(p)
	if err != nil {
		return nil, err
	}
	built, err := inference.CreateFromSpec(inference.ProviderSpec{
		ID:               id,
		Type:             p.Type,
		Model:            p.Model,
		BaseURL:          p.BaseURL,
		Credential:       cred,
		AdditionalConfig: p.AdditionalConfig,
		Tuning:           tuning,
	})
	if err != nil {
		return nil, err
	}
	return inference.Instrument(built, id, p.Type), nil
}

// vendorInferenceTypes are the types that call a vendor's API, which needs a
// key, when they set no base_url.
var vendorInferenceTypes = map[string]bool{"openai": true, "huggingface": true}
