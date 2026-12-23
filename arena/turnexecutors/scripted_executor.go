package turnexecutors

import (
	"context"
	"fmt"
	"time"

	"github.com/AltairaLabs/PromptKit/runtime/v2/safe"
	"github.com/AltairaLabs/PromptKit/runtime/v2/types"
)

const (
	// finishReasonStop is the standard finish reason for successful completion
	finishReasonStop = "stop"

	// roleAssistant is the standard role for assistant messages
	roleAssistant = "assistant"

	// httpLoaderTimeout is the timeout for HTTP media requests
	httpLoaderTimeout = 30 * time.Second

	// httpLoaderMaxSize is the maximum file size for HTTP media (50MB)
	httpLoaderMaxSize = 50 * 1024 * 1024

	// mediaExternalizerThresholdKB is the size threshold for media externalization
	mediaExternalizerThresholdKB = 100
)

// ScriptedExecutor executes turns where the user message is scripted (predefined)
type ScriptedExecutor struct {
	pipelineExecutor *PipelineExecutor
	httpLoader       *HTTPMediaLoader // Optional: if nil, a default loader is created
}

// NewScriptedExecutor creates a new executor for scripted user turns
func NewScriptedExecutor(pipelineExecutor *PipelineExecutor) *ScriptedExecutor {
	return &ScriptedExecutor{pipelineExecutor: pipelineExecutor}
}

// ExecuteTurn executes a scripted turn (user message from scenario + AI response)
//
//nolint:gocritic // Public API - changing to pointer would break callers
func (e *ScriptedExecutor) ExecuteTurn(ctx context.Context, req TurnRequest) error {
	req.Client.BeginTurn(ctx, nil)
	// Build user message from scripted content or parts
	userMessage, err := e.buildUserMessage(ctx, &req)
	if err != nil {
		return err
	}

	// Execute through pipeline (messages saved to StateStore)
	return e.pipelineExecutor.Execute(ctx, &req, &userMessage)
}

// buildUserMessage creates a user message from either ScriptedContent or
// ScriptedParts, and applies the turn's transforms to scripted content.
func (e *ScriptedExecutor) buildUserMessage(ctx context.Context, req *TurnRequest) (types.Message, error) {
	userMessage := types.Message{
		Role:      "user",
		Timestamp: time.Now(),
	}

	// If Parts are provided, use multimodal content (takes precedence)
	if len(req.ScriptedParts) > 0 {
		// Use the base directory from the request (resolved from config directory)
		baseDir := req.BaseDir

		// Use pre-configured loader or create a default one
		httpLoader := e.httpLoader
		if httpLoader == nil {
			httpLoader = NewHTTPMediaLoader(httpLoaderTimeout, httpLoaderMaxSize)
		}

		parts, err := ConvertTurnPartsToMessageParts(context.Background(), req.ScriptedParts, baseDir, httpLoader, nil)
		if err != nil {
			return types.Message{}, fmt.Errorf("failed to convert multimodal parts: %w", err)
		}
		userMessage.Parts = parts
	} else {
		// Fall back to legacy text-only content
		userMessage.Content = req.ScriptedContent
		if err := transformUserMessage(ctx, req, &userMessage); err != nil {
			return types.Message{}, err
		}
	}

	return userMessage, nil
}

// ExecuteTurnStream executes a scripted turn with streaming
//
//nolint:gocritic // Public API - changing to pointer would break callers
func (e *ScriptedExecutor) ExecuteTurnStream(
	ctx context.Context,
	req TurnRequest,
) (<-chan MessageStreamChunk, error) {
	outChan := make(chan MessageStreamChunk)
	req.Client.BeginTurn(ctx, nil)

	go func() {
		defer close(outChan)
		defer safe.Recover("arena-scripted-stream")

		// Handle non-streaming providers
		if e.handleNonStreamingProvider(ctx, &req, outChan) {
			return
		}

		// Execute streaming pipeline
		e.executeStreamingPipeline(ctx, &req, outChan)
	}()

	return outChan, nil
}

// handleNonStreamingProvider handles providers that don't support streaming
// Returns true if handled (caller should return)
func (e *ScriptedExecutor) handleNonStreamingProvider(
	ctx context.Context,
	req *TurnRequest,
	outChan chan<- MessageStreamChunk,
) bool {
	if req.Provider.SupportsStreaming() {
		return false
	}

	err := e.ExecuteTurn(ctx, *req)
	if err != nil {
		outChan <- MessageStreamChunk{Error: err}
		return true
	}

	finishReason := finishReasonStop
	outChan <- MessageStreamChunk{
		Messages:     []types.Message{},
		FinishReason: &finishReason,
	}
	return true
}

// executeStreamingPipeline builds and executes the streaming stage pipeline
func (e *ScriptedExecutor) executeStreamingPipeline(
	ctx context.Context,
	req *TurnRequest,
	outChan chan<- MessageStreamChunk,
) {
	// Build user message from scripted content or parts
	userMessage, err := e.buildUserMessage(ctx, req)
	if err != nil {
		outChan <- MessageStreamChunk{Error: err}
		return
	}

	e.pipelineExecutor.executeStreaming(ctx, req, &userMessage, outChan)
}
