// Package claudecode is the claude-code provider type: it answers each
// prediction by running the Claude Code CLI (`claude -p`), so a kit can run on
// a signed-in Claude subscription instead of an Anthropic API key.
//
//	spec:
//	  type: claude-code
//	  model: claude-haiku-5-5
//	  additional_config:
//	    effort: medium   # optional, passed to claude --effort
//
// Each call starts one `claude -p` process with Claude Code's own tools,
// settings, hooks and MCP servers turned off. The request's tools are
// described in the system prompt and the model answers with a JSON envelope
// naming the calls it wants, which the provider returns as ordinary tool calls.
package claudecode

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"time"

	"github.com/AltairaLabs/PromptKit/runtime/v2/pipeline/stage"
	"github.com/AltairaLabs/PromptKit/runtime/v2/providers"
	"github.com/AltairaLabs/PromptKit/runtime/v2/types"
)

// ProviderType is the `type` a provider file declares to use this provider.
const ProviderType = "claude-code"

// Binary is the Claude Code executable looked up on the PATH.
const Binary = "claude"

const (
	defaultAttempts  = 3
	defaultHeartbeat = 10 * time.Second
	backoffUnit      = 5 * time.Second
)

//nolint:gochecknoinits // Factory registration requires init
func init() {
	providers.RegisterProviderFactory(ProviderType, NewFromSpec)
}

// NewFromSpec builds the provider from a provider file. It fails when the
// `claude` CLI is not on the PATH, so a kit that names this type reports the
// missing CLI when the engine is built rather than on its first call.
func NewFromSpec(spec providers.ProviderSpec) (providers.Provider, error) {
	bin, err := exec.LookPath(Binary)
	if err != nil {
		return nil, fmt.Errorf("provider %q (type %s): the Claude Code CLI %q is not on the PATH: "+
			"install Claude Code and sign in with `claude` before using this provider type", spec.ID, ProviderType, Binary)
	}
	if spec.Model == "" {
		return nil, fmt.Errorf("provider %q (type %s): model is required", spec.ID, ProviderType)
	}
	effort, err := effortFrom(spec.AdditionalConfig)
	if err != nil {
		return nil, fmt.Errorf("provider %q (type %s): %w", spec.ID, ProviderType, err)
	}
	p := New(spec.ID, spec.Model, effort, bin, ExecRunner)
	p.BaseProvider = providers.NewBaseProvider(spec.ID, spec.IncludeRawOutput, nil)
	return p, nil
}

func effortFrom(cfg map[string]any) (string, error) {
	v, ok := cfg["effort"]
	if !ok || v == nil {
		return "", nil
	}
	s, ok := v.(string)
	if !ok {
		return "", fmt.Errorf("additional_config.effort must be a string, got %T", v)
	}
	return s, nil
}

// Provider runs each prediction as one `claude -p` call.
type Provider struct {
	providers.BaseProvider
	model    string
	effort   string
	bin      string
	run      Runner
	attempts int
	backoff  func(attempt int) time.Duration
	beat     time.Duration
	sessions *sessionStore
}

// Option changes how a Provider built with NewWithOptions runs the CLI.
type Option func(*Provider)

// WithAttempts sets how many times a call runs the CLI before it gives up: 3
// by default, and at least 1.
func WithAttempts(n int) Option {
	return func(p *Provider) { p.attempts = max(n, 1) }
}

// New builds a Provider that runs bin through run, or through ExecRunner when
// run is nil. It does not check that bin exists; a call that cannot start it
// fails. effort may be empty, in which case Claude Code's own default applies.
func New(id, model, effort, bin string, run runner) *Provider {
	return NewWithOptions(id, model, effort, bin, run)
}

// NewWithOptions is New with options.
func NewWithOptions(id, model, effort, bin string, run Runner, opts ...Option) *Provider {
	if run == nil {
		run = ExecRunner
	}
	p := &Provider{
		BaseProvider: providers.NewBaseProvider(id, false, nil),
		model:        model,
		effort:       effort,
		bin:          bin,
		run:          run,
		attempts:     defaultAttempts,
		backoff:      func(attempt int) time.Duration { return time.Duration(attempt*attempt) * backoffUnit },
		beat:         defaultHeartbeat,
		sessions:     newSessionStore(),
	}
	for _, opt := range opts {
		opt(p)
	}
	return p
}

// Close removes the Claude Code sessions this provider kept.
func (p *Provider) Close() error {
	p.sessions.remove()
	return p.BaseProvider.Close()
}

// Model returns the model the CLI is asked to use.
func (p *Provider) Model() string { return p.model }

// SupportsStreaming reports true: PredictStream* return the whole reply as one
// final chunk, since `claude -p` returns nothing until it is done.
func (p *Provider) SupportsStreaming() bool { return true }

// CalculateCost has no price table: the cost of a call is what Claude Code
// reports for it, and the subscription pays.
func (p *Provider) CalculateCost(inputTokens, outputTokens, cachedTokens int) types.CostInfo {
	return types.CostInfo{InputTokens: inputTokens, OutputTokens: outputTokens, CachedTokens: cachedTokens, Model: p.model}
}

// toolSet is what BuildTooling returns: the descriptors, described in the prompt.
type toolSet []*providers.ToolDescriptor

// BuildTooling keeps the descriptors to describe in the system prompt.
func (p *Provider) BuildTooling(descs []*providers.ToolDescriptor) (providers.ProviderTools, error) {
	return toolSet(descs), nil
}

// Predict answers a request with no tools.
func (p *Provider) Predict(ctx context.Context, req providers.PredictionRequest) (providers.PredictionResponse, error) {
	resp, _, err := p.PredictWithTools(ctx, req, nil, "")
	return resp, err
}

// PredictStream answers a request with no tools as a single chunk.
func (p *Provider) PredictStream(
	ctx context.Context, req providers.PredictionRequest,
) (<-chan providers.StreamChunk, error) {
	return p.PredictStreamWithTools(ctx, req, nil, "")
}

// PredictStreamWithTools runs PredictWithTools and sends its reply as one
// final chunk.
func (p *Provider) PredictStreamWithTools(ctx context.Context, req providers.PredictionRequest,
	tools providers.ProviderTools, choice string) (<-chan providers.StreamChunk, error) {
	resp, calls, err := p.PredictWithTools(ctx, req, tools, choice)
	if err != nil {
		return nil, err
	}
	ch := make(chan providers.StreamChunk, 1)
	finish := resp.FinishReason
	ch <- providers.StreamChunk{Content: resp.Content, Delta: resp.Content, ToolCalls: calls,
		FinishReason: &finish, CostInfo: resp.CostInfo}
	close(ch)
	return ch, nil
}

// PredictWithTools runs one `claude -p` call. A nil req.ActiveTools offers
// every tool; one that is empty but not nil offers none. With tools, the reply
// is parsed as the tool envelope; with a JSON schema and no tools, the schema
// is passed to the CLI as --json-schema.
func (p *Provider) PredictWithTools(ctx context.Context, req providers.PredictionRequest,
	tools providers.ProviderTools, _ string) (providers.PredictionResponse, []types.MessageToolCall, error) {
	descs, _ := tools.(toolSet)
	system, schema := req.System, ""
	switch {
	case len(descs) > 0:
		system += toolsSection(descs, req.ActiveTools)
	case req.ResponseFormat != nil && len(req.ResponseFormat.JSONSchema) > 0:
		schema = string(req.ResponseFormat.JSONSchema)
	case req.ResponseFormat != nil && req.ResponseFormat.Type == providers.ResponseFormatJSON:
		system += jsonOnlyInstruction
	}

	start := time.Now()
	stop := heartbeat(p.beat, func() { stage.ResetIdleFromContext(ctx) })
	out, prior, err := p.converse(ctx, system, schema, req.Messages)
	stop()
	if err != nil {
		return providers.PredictionResponse{}, nil, err
	}
	sessionCost := out.CostUSD
	out.CostUSD -= prior // a resumed session reports its running total
	cost := out.Cost(p.model)
	resp := providers.PredictionResponse{Latency: time.Since(start), CostInfo: &cost,
		FinishReason: types.FinishReasonStop}
	if p.ShouldIncludeRawOutput() {
		resp.Raw = out.Raw
	}
	if len(descs) == 0 {
		resp.Content = out.Text()
	} else {
		text, calls := parseToolReply(out.Result, descs)
		resp.Content = text
		if len(calls) > 0 {
			resp.ToolCalls = calls
			resp.FinishReason = types.FinishReasonToolUse
		}
	}
	reply := types.Message{Role: roleAssistant, Content: resp.Content, ToolCalls: resp.ToolCalls}
	held := append(append(make([]types.Message, 0, len(req.Messages)+1), req.Messages...), reply)
	p.sessions.put(conversationKey(p.model, p.effort, system, schema, held),
		heldSession{id: out.SessionID, costUSD: sessionCost})
	return resp, resp.ToolCalls, nil
}

// converse runs the call. When a session holds the conversation up to its
// last assistant reply, it resumes that session with only the messages added
// since; when that fails, or no session holds it, it sends the whole history.
// prior is the cost the resumed session had already reported, 0 for a fresh
// one.
func (p *Provider) converse(
	ctx context.Context, system, schema string, msgs []types.Message,
) (out *Output, prior float64, err error) {
	for k := len(msgs) - 1; k >= 0; k-- {
		if msgs[k].Role != roleAssistant {
			continue
		}
		if k == len(msgs)-1 {
			break
		}
		held, ok := p.sessions.take(conversationKey(p.model, p.effort, system, schema, msgs[:k+1]))
		if !ok {
			break
		}
		out, err = p.call(ctx, system, continuation(msgs[k+1:]), schema, held.id)
		if err == nil || errors.Is(err, ErrNotSignedIn) || ctx.Err() != nil {
			return out, held.costUSD, err
		}
		break
	}
	out, err = p.call(ctx, system, transcript(msgs), schema, "")
	return out, 0, err
}

const jsonOnlyInstruction = "\n\nReply with one JSON object and nothing else."
