package turnexecutors

import (
	"context"
	"fmt"

	"github.com/AltairaLabs/promptarena/v2/arena/chaos"
	"github.com/AltairaLabs/promptarena/v2/arena/consent"

	"github.com/AltairaLabs/PromptKit/runtime/v2/pipeline/stage"
	"github.com/AltairaLabs/PromptKit/runtime/v2/types"
)

// turnContext returns ctx carrying what the turn's tool hooks read: its
// consent overrides and its fault injection.
func (e *PipelineExecutor) turnContext(ctx context.Context, req *TurnRequest) context.Context {
	if len(req.ConsentOverrides) > 0 {
		ctx = consent.WithConsentOverrides(ctx, req.ConsentOverrides)
		ctx = consent.WithToolRegistry(ctx, e.registryFor(req))
	}
	if req.ChaosConfig != nil {
		ctx = chaos.WithConfig(ctx, req.ChaosConfig)
	}
	return ctx
}

// executeStreaming runs a turn as Execute does, on the same pipeline, and
// sends the reply to outChan as it arrives.
func (e *PipelineExecutor) executeStreaming(
	ctx context.Context, req *TurnRequest, userMessage *types.Message, outChan chan<- MessageStreamChunk,
) {
	messages := []types.Message{*userMessage}
	pl, err := e.buildStagePipeline(req, buildBaseVariables(req.Region))
	if err != nil {
		outChan <- MessageStreamChunk{Messages: messages, Error: fmt.Errorf("failed to build streaming pipeline: %w", err)}
		return
	}

	input := make(chan stage.StreamElement, 1)
	input <- stage.StreamElement{Message: userMessage}
	close(input)
	output, err := pl.Execute(e.turnContext(ctx, req), input)
	if err != nil {
		outChan <- MessageStreamChunk{Messages: messages, Error: err}
		return
	}
	forwardStageElements(req, output, messages, outChan)
}

// assistantIndex is where the reply goes in a turn's messages, after the
// user's.
const assistantIndex = 1

// forwardStageElements sends a turn's text and assistant messages to outChan,
// then its error, if it had one. It reads output to the end, so that the turn
// has been checked and stored by the time it returns: a turn that calls tools
// has an assistant message for each round, and an error can come before the
// messages are saved.
func forwardStageElements(
	req *TurnRequest, output <-chan stage.StreamElement, messages []types.Message, outChan chan<- MessageStreamChunk,
) {
	var turnErr error
	for elem := range output {
		if held := heldOutsideComposition(req, elem.Meta.PendingTools); held != nil && turnErr == nil {
			turnErr = held
		}
		switch {
		case elem.Error != nil:
			if turnErr == nil {
				turnErr = elem.Error
			}
		case turnErr != nil:
		case elem.Message != nil:
			if elem.Message.Role != roleAssistant {
				continue
			}
			messages = updateMessagesList(messages, elem.Message, assistantIndex)
			outChan <- MessageStreamChunk{
				Messages: messages, MessageIndex: assistantIndex, FinishReason: elementFinishReason(&elem),
			}
		case elem.Text != nil && *elem.Text != "":
			outChan <- MessageStreamChunk{
				Messages: messages, Delta: *elem.Text, MessageIndex: assistantIndex,
				TokenCount: elementTokenCount(&elem), FinishReason: elementFinishReason(&elem),
			}
		}
	}
	if turnErr != nil {
		outChan <- MessageStreamChunk{Messages: messages, Error: turnErr}
	}
}

// elementFinishReason returns the typed finish reason recorded by the
// upstream provider stage on the element's typed metadata, if any.
func elementFinishReason(elem *stage.StreamElement) *string {
	if elem == nil || elem.Meta.FinishReason == nil {
		return nil
	}
	fr := *elem.Meta.FinishReason
	return &fr
}

// elementTokenCount returns the typed token count recorded by the
// upstream provider stage on the element's typed metadata.
func elementTokenCount(elem *stage.StreamElement) int {
	if elem == nil {
		return 0
	}
	return elem.Meta.TokenCount
}

// updateMessagesList puts the current assistant message at index, in a list of
// its own: chunks already sent keep theirs.
func updateMessagesList(messages []types.Message, assistantMsg *types.Message, index int) []types.Message {
	out := make([]types.Message, len(messages), index+1)
	copy(out, messages)
	if len(out) == index {
		return append(out, *assistantMsg)
	}
	out[index] = *assistantMsg
	return out
}
