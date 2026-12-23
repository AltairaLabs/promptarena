package selfplay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/AltairaLabs/promptarena/v2/arena/clientsim"

	"github.com/AltairaLabs/PromptKit/runtime/v2/tools"
	"github.com/AltairaLabs/PromptKit/runtime/v2/types"
)

// toolAnswerMaxTokens is the token cap of an answer to a client tool, which
// may be a filled-in form, when the persona sets no max_tokens.
const toolAnswerMaxTokens = 1024

// declineWord is what the persona replies to refuse a question.
const declineWord = "DECLINE"

// ErrAnswerShape is returned when the persona's answer to a tool, and its one
// retry, did not match the tool's output schema.
var ErrAnswerShape = errors.New("the answer does not match the tool's output_schema")

// ToolAnswerer is a Generator whose persona can also answer a client tool the
// agent called, such as a question card. The cost is returned with an error
// too, since a failed answer was still paid for.
type ToolAnswerer interface {
	AnswerTool(
		ctx context.Context, history []types.Message, scenarioID string,
		q clientsim.Question, opts *GeneratorOptions,
	) (json.RawMessage, types.CostInfo, error)
}

var _ ToolAnswerer = (*ContentGenerator)(nil)

// AnswerTool has the persona answer a client tool call, in the shape the
// tool's output schema asks for, or as plain text when it has none. history is
// the conversation so far, up to the message the agent is answering.
func (cg *ContentGenerator) AnswerTool(
	ctx context.Context, history []types.Message, scenarioID string,
	q clientsim.Question, opts *GeneratorOptions,
) (json.RawMessage, types.CostInfo, error) {
	var cost types.CostInfo
	if cg.provider == nil || cg.persona == nil {
		return nil, cost, errors.New("self-play generator has no provider or persona")
	}
	answerOpts := GeneratorOptions{}
	if opts != nil {
		answerOpts = *opts
	}
	// An answer can't end the conversation.
	answerOpts.NaturalTerminationEnabled = false
	answerOpts.ClientContext = ClientContext(q.State, q.Earlier)
	answerOpts.minTokens = toolAnswerMaxTokens
	// A mock persona's script is keyed by scenario and turn. A tool answer is
	// not one of the persona's messages, so it has a script of its own:
	// <scenario>/<tool>, by how often the persona has answered that tool.
	answerOpts.SelfplayTurnIndex = 1
	for _, a := range q.Earlier {
		if a.Tool == q.Tool {
			answerOpts.SelfplayTurnIndex++
		}
	}
	scenarioID += "/" + q.Tool

	history = withoutCosts(sanitizeHistoryForText(restorePersonaOriginals(history)))
	variables := cg.baseVariables(history, &answerOpts)
	// The question is the last message, as the agent's: the persona answers
	// the app the agent put in front of it.
	history = append(slices.Clone(history), types.Message{Role: roleAssistant, Content: toolQuestion(&q)})

	note, lastErr, lastText := "", error(nil), ""
	for range 2 {
		turn, err := cg.generate(ctx, history, scenarioID, &answerOpts, variables, note)
		if err != nil {
			return nil, cost, err
		}
		addCostInfo(&cost, &turn.result.CostInfo)
		lastText = ""
		if turn.result.Response != nil {
			lastText, _ = DetectAndStripCompletion(turn.result.Response.Content)
			lastText = strings.TrimSpace(lastText)
		}
		if q.CanDecline && strings.EqualFold(strings.Trim(lastText, ` ."'`), declineWord) {
			return nil, cost, clientsim.ErrDeclined
		}
		answer, err := parseToolAnswer(&q, lastText)
		if err == nil {
			return answer, cost, nil
		}
		lastErr = err
		note = plainText(fmt.Sprintf(
			"\n\nYour previous reply could not be used: %v. Reply again, with only the JSON value.", err))
	}
	return nil, cost, fmt.Errorf("%w: %w (last answer: %q)", ErrAnswerShape, lastErr, lastText)
}

// toolQuestion words a tool call for the persona.
func toolQuestion(q *clientsim.Question) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[The app you are using needs you to respond: %s]\n", q.Tool)
	if q.Description != "" {
		fmt.Fprintf(&b, "What it does: %s\n", q.Description)
	}
	if q.Message != "" {
		fmt.Fprintf(&b, "It asks you: %s\n", q.Message)
	}
	if len(q.Args) > 0 {
		fmt.Fprintf(&b, "What it shows you: %s\n", q.Args)
	}
	b.WriteString("\nRespond as yourself, with what you would enter or choose. ")
	if len(q.Schema) > 0 {
		fmt.Fprintf(&b, "Reply with only a JSON value that matches this JSON Schema: %s", q.Schema)
	} else {
		b.WriteString("Reply with only your answer.")
	}
	if q.CanDecline {
		fmt.Fprintf(&b, " To refuse, reply with only the word %s.", declineWord)
	}
	return b.String()
}

// parseToolAnswer reads the persona's reply as the tool's result.
func parseToolAnswer(q *clientsim.Question, text string) (json.RawMessage, error) {
	if text == "" {
		return nil, errors.New("it was empty")
	}
	asText, err := json.Marshal(text)
	if err != nil {
		return nil, err
	}
	if len(q.Schema) == 0 {
		return asText, nil
	}
	tool := &tools.ToolDescriptor{Name: q.Tool, OutputSchema: q.Schema}
	validator := tools.NewSchemaValidator()
	var problem error
	for _, candidate := range append(jsonValues(text), asText) {
		err := validator.ValidateResult(tool, candidate)
		if err == nil {
			return candidate, nil
		}
		if problem == nil {
			problem = err // the first is what the persona most likely meant
		}
	}
	return nil, problem
}

// jsonValues returns the JSON the reply holds: the whole of it, or the object
// or list inside a code fence or prose.
func jsonValues(text string) []json.RawMessage {
	if json.Valid([]byte(text)) {
		return []json.RawMessage{json.RawMessage(text)}
	}
	var out []json.RawMessage
	for _, pair := range [][2]string{{"{", "}"}, {"[", "]"}} {
		start, end := strings.Index(text, pair[0]), strings.LastIndex(text, pair[1])
		if start >= 0 && end > start && json.Valid([]byte(text[start:end+1])) {
			out = append(out, json.RawMessage(text[start:end+1]))
		}
	}
	return out
}

// ClientContext tells the persona what its client shows and what it has
// already answered there, for its system prompt. It is empty when there is
// nothing to tell.
func ClientContext(state map[string]any, earlier []clientsim.Answered) string {
	var b strings.Builder
	if len(state) > 0 {
		if data, err := json.Marshal(state); err == nil {
			fmt.Fprintf(&b, "\n\nThe current state of the app or device you are using: %s", data)
		}
	}
	if len(earlier) > 0 {
		b.WriteString("\n\nWhat you have already entered in the app during this conversation. Stay consistent with it:")
		for _, a := range earlier {
			fmt.Fprintf(&b, "\n- %s %s: %s", a.Tool, a.Args, a.Answer)
		}
	}
	return plainText(b.String())
}

// plainText keeps text added to a prompt from being read as a template.
func plainText(s string) string { return strings.ReplaceAll(s, "{{", "{ {") }
