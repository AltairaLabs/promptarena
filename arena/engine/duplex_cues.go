package engine

import (
	"context"
	"fmt"
	"io"
	"path/filepath"

	"github.com/AltairaLabs/PromptKit/runtime/v2/audio/cueclip"
	"github.com/AltairaLabs/PromptKit/runtime/v2/pipeline/stage"
	"github.com/AltairaLabs/PromptKit/runtime/v2/providers/base"
	"github.com/AltairaLabs/PromptKit/runtime/v2/tts"
)

// cueOptions returns how the scenario has its spoken guardrail messages
// rendered and kept. The zero value, for a scenario that says nothing, leaves
// both to the runtime.
func (de *DuplexConversationExecutor) cueOptions(req *ConversationRequest) (stage.CueOptions, error) {
	var opts stage.CueOptions
	if req.Scenario == nil || req.Scenario.Duplex == nil || req.Scenario.Duplex.Cues == nil {
		return opts, nil
	}
	cues := req.Scenario.Duplex.Cues
	if cues.Voice != "" {
		voice, err := de.cueVoice(req, cues.Voice)
		if err != nil {
			return opts, err
		}
		opts.Voice = voice
	}
	if cues.ClipsDir != "" {
		dir := cues.ClipsDir
		if !filepath.IsAbs(dir) && req.Config != nil {
			dir = filepath.Join(req.Config.ConfigDir, dir)
		}
		var dirOpts []cueclip.DirOption
		if cues.ReadOnly {
			dirOpts = append(dirOpts, cueclip.ReadOnly())
		}
		cache, err := cueclip.NewDirCache(dir, dirOpts...)
		if err != nil {
			return opts, fmt.Errorf("duplex cues: %w", err)
		}
		opts.Cache = cache
	}
	return opts, nil
}

// cueVoice returns the TTS service of a voice in the arena's voice catalog,
// fixed to the voice its provider configures.
func (de *DuplexConversationExecutor) cueVoice(req *ConversationRequest, voiceID string) (tts.Service, error) {
	provider, err := req.Config.ResolveVoice(voiceID)
	if err != nil {
		return nil, fmt.Errorf("duplex cues: %w", err)
	}
	ttsBase, err := de.ttsRegistry().GetForProvider(provider)
	if err != nil {
		return nil, fmt.Errorf("duplex cues: %w", err)
	}
	svc, ok := ttsBase.(tts.Service)
	if !ok {
		return nil, fmt.Errorf("duplex cues: TTS provider %s does not implement tts.Service", provider.ID)
	}
	if provider.Voice == "" {
		return svc, nil
	}
	return &fixedVoiceTTS{Service: svc, voice: provider.Voice}, nil
}

// fixedVoiceTTS is a TTS service that always speaks in one voice. The cue
// stage takes a service, not a voice: it asks for the service's voice that is
// named like the session's, or its default, and keeps clips by the service's
// name. So the voice is part of the name here, or two voices of one service
// would play each other's clips.
type fixedVoiceTTS struct {
	tts.Service
	voice string
}

// Name returns the service's name and the voice.
func (s *fixedVoiceTTS) Name() string { return s.Service.Name() + "/" + s.voice }

// SupportedVoices returns the one voice.
func (s *fixedVoiceTTS) SupportedVoices() []tts.Voice {
	return []tts.Voice{{ID: s.voice, Name: s.voice}}
}

// Synthesize speaks text in the voice.
func (s *fixedVoiceTTS) Synthesize(ctx context.Context, text string, cfg tts.SynthesisConfig) (io.ReadCloser, error) {
	cfg.Voice = s.voice
	return s.Service.Synthesize(ctx, text, cfg)
}

// SpokenText returns what the service will say for text (tts.SpokenTextReporter).
func (s *fixedVoiceTTS) SpokenText(text string, cfg tts.SynthesisConfig) string {
	if r, ok := s.Service.(tts.SpokenTextReporter); ok {
		cfg.Voice = s.voice
		return r.SpokenText(text, cfg)
	}
	return text
}

// Pricing, ImplName and ModelName pass on what prices the service's calls
// (tts.ComputeTTSCost); a service without them is not priced.

// Pricing returns the service's prices, nil when it has none.
func (s *fixedVoiceTTS) Pricing() *base.PricingDescriptor {
	if p, ok := s.Service.(interface {
		Pricing() *base.PricingDescriptor
	}); ok {
		return p.Pricing()
	}
	return nil
}

// ImplName returns the service's implementation name.
func (s *fixedVoiceTTS) ImplName() string {
	if p, ok := s.Service.(interface{ ImplName() string }); ok {
		return p.ImplName()
	}
	return s.Service.Name()
}

// ModelName returns the service's model, empty when it names none.
func (s *fixedVoiceTTS) ModelName() string {
	if p, ok := s.Service.(interface{ ModelName() string }); ok {
		return p.ModelName()
	}
	return ""
}
