package engine

import (
	"context"
	"testing"

	"github.com/AltairaLabs/PromptKit/runtime/v2/mediagen"
	"github.com/AltairaLabs/PromptKit/runtime/v2/providers"
	"github.com/AltairaLabs/PromptKit/runtime/v2/providers/base"
	"github.com/AltairaLabs/PromptKit/runtime/v2/tools"
)

// mediagenFakeImageProvider is a minimal base.ImageProvider for Arena wiring tests.
type mediagenFakeImageProvider struct{ name string }

func (f *mediagenFakeImageProvider) Name() string                      { return f.name }
func (f *mediagenFakeImageProvider) Type() base.ProviderType           { return base.ProviderTypeImage }
func (f *mediagenFakeImageProvider) Pricing() *base.PricingDescriptor  { return nil }
func (f *mediagenFakeImageProvider) Validate() error                   { return nil }
func (f *mediagenFakeImageProvider) Init(context.Context) error        { return nil }
func (f *mediagenFakeImageProvider) HealthCheck(context.Context) error { return nil }
func (f *mediagenFakeImageProvider) Close() error                      { return nil }
func (f *mediagenFakeImageProvider) Generate(
	context.Context, base.ImageRequest,
) (base.ImageResponse, error) {
	return base.ImageResponse{}, nil
}

// The runtime's media capability offers image__generate when an image
// provider is pooled, and video__generate only with a video provider.
func TestToolCatalog_MediaGen_ImagePresent(t *testing.T) {
	pr := providers.NewRegistry()
	if err := pr.Base().Register(&mediagenFakeImageProvider{name: "imagen"}); err != nil {
		t.Fatalf("register fake image provider: %v", err)
	}
	eng := &Engine{toolRegistry: tools.NewRegistry(), providerRegistry: pr}
	rt := startedRun(eng, "s", "r")

	if !rt.toolset().Allows(mediagen.ImageGenerateToolName) {
		t.Fatalf("expected %s offered when an image provider is pooled", mediagen.ImageGenerateToolName)
	}
	if rt.toolset().Allows(mediagen.VideoGenerateToolName) {
		t.Fatalf("did not expect %s offered (no video provider)", mediagen.VideoGenerateToolName)
	}
	if eng.toolRegistry.Get(mediagen.ImageGenerateToolName) != nil {
		t.Fatalf("%s must not be written to the shared registry", mediagen.ImageGenerateToolName)
	}
}

// Without a matching provider in the pool neither tool is offered.
func TestToolCatalog_MediaGen_NoProvider(t *testing.T) {
	eng := &Engine{toolRegistry: tools.NewRegistry(), providerRegistry: providers.NewRegistry()}
	rt := startedRun(eng, "s", "r")

	if rt.toolset().Allows(mediagen.ImageGenerateToolName) {
		t.Fatalf("%s must be absent without an image provider", mediagen.ImageGenerateToolName)
	}
	if rt.toolset().Allows(mediagen.VideoGenerateToolName) {
		t.Fatalf("%s must be absent without a video provider", mediagen.VideoGenerateToolName)
	}
}
