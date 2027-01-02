package clientsim

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"

	"github.com/AltairaLabs/PromptKit/runtime/v2/tools"
	"github.com/AltairaLabs/PromptKit/runtime/v2/types"
)

// executorName is the executor client-mode tools route to when a run has one
// (tools.ExecutorNameFor).
const executorName = "client"

// ErrMisuse marks a failure the test caused, such as a scripted turn reaching
// a tool a persona answers. Such a run fails; one whose persona's model was
// down is inconclusive.
var ErrMisuse = errors.New("client")

// Who answered a call, as Event.AnsweredBy reports it.
const (
	AnsweredByClient  = "client"
	AnsweredByPersona = "persona"
	AnsweredByMock    = "mock"
	// AnsweredByTurn is a change a turn's client_state made; no tool ran.
	AnsweredByTurn = "turn"
)

// Question is a tool call put to the persona.
type Question struct {
	Tool        string
	Description string
	Args        json.RawMessage
	// Message is what the client asked the user while running the tool, such
	// as a confirmation. Empty when the tool call is itself the question.
	Message string
	// CanDecline says the persona may refuse to answer (ErrDeclined).
	CanDecline bool
	// Schema is the JSON schema the answer must match; empty for free text.
	Schema json.RawMessage
	// State is what the client holds.
	State map[string]any
	// Earlier are the persona's answers so far in the run.
	Earlier []Answered
}

// Answered is a tool call the persona answered.
type Answered struct {
	Tool   string
	Args   json.RawMessage
	Answer json.RawMessage
}

// ErrDeclined is what an AnswerFunc returns when the persona refuses a question
// it may decline. It is an answer, not a failure.
var ErrDeclined = errors.New("declined")

// AnswerFunc has the persona playing the user answer a tool call. The cost is
// what the answer cost, whether or not it succeeded.
type AnswerFunc func(ctx context.Context, q Question) (json.RawMessage, types.CostInfo, error)

// Event is one thing that happened on the client.
type Event struct {
	Tool       string          `json:"tool,omitempty"`
	AnsweredBy string          `json:"answered_by"`
	Args       json.RawMessage `json:"args,omitempty"`
	Result     json.RawMessage `json:"result,omitempty"`
	Error      string          `json:"error,omitempty"`
	// Changed holds the state keys it set.
	Changed map[string]any `json:"changed,omitempty"`
}

// Session is one run's client, with who is answering in the current turn and
// what has happened so far. It serves the run's client-mode tools through
// Executor.
type Session struct {
	client    Client
	tools     map[string]arenaconfig.ClientToolConfig
	mocks     map[string]tools.Executor
	validator *tools.SchemaValidator

	// calls lets one call run at a time, as one user or device would, so
	// parallel tool calls can't lose each other's changes.
	calls sync.Mutex
	// running is held by every call until it is recorded, for Restart to wait on.
	running sync.RWMutex

	mu      sync.Mutex
	answer  func(Question) (json.RawMessage, types.CostInfo, error)
	events  []Event
	earlier []Answered
	costs   []types.CostInfo
	errs    []error
	// used says the client itself was called or changed in the run.
	used bool
	// calling is the tool the client is running, clock its timeout, and turn
	// the context of the turn it runs in.
	calling string
	clock   *callClock
	turn    context.Context //nolint:containedctx // calls outlive their tool's context while the persona answers
	// shown is what the persona has been shown of the client, and shownBefore
	// what it had been shown when it wrote its latest message.
	shown, shownBefore string
}

// NewSession returns a run's session over its client. mocks run the
// client-mode tools neither cfg nor the client answers, as they would without
// a client: pass the engine's own mock executors.
func NewSession(c Client, cfg *arenaconfig.ClientConfig, mocks []tools.Executor) *Session {
	s := &Session{
		client: c, tools: cfg.Tools, validator: tools.NewSchemaValidator(),
		mocks: make(map[string]tools.Executor, len(mocks)),
	}
	for _, e := range mocks {
		s.mocks[e.Name()] = e
	}
	return s
}

// BeginTurn says who plays the user from here on: answer is nil in a scripted
// turn. The persona answers on ctx, not on the tool call's context, whose
// timeout is meant for software. It does nothing on a nil Session, a run
// without a client.
func (s *Session) BeginTurn(ctx context.Context, answer AnswerFunc) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.answer, s.turn = nil, ctx
	if answer != nil {
		s.answer = func(q Question) (json.RawMessage, types.CostInfo, error) { return answer(ctx, q) }
	}
}

// restarter is a client that can go back to how it started.
type restarter interface{ Restart() }

// CanRestart reports whether the run can start again with the client as it was
// at first: when the client can go back, or nothing has touched it yet. A nil
// Session, a run without a client, always can.
func (s *Session) CanRestart() bool {
	if s == nil {
		return true
	}
	if _, ok := s.client.(restarter); ok {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.used
}

// Restart forgets what happened on the client, for a run that starts again. It
// keeps what the persona's answers cost, which was spent. It waits for calls
// still running, so stop the turn they run in first. Call it only when
// CanRestart. It does nothing on a nil Session.
func (s *Session) Restart() {
	if s == nil {
		return
	}
	s.running.Lock()
	defer s.running.Unlock()
	if c, ok := s.client.(restarter); ok {
		c.Restart()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.answer, s.turn = nil, nil
	s.events, s.earlier, s.errs = nil, nil, nil
	s.shown, s.shownBefore = "", ""
}

// use notes that the client is about to be called or changed.
func (s *Session) use() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.used = true
}

// Apply makes the changes a turn's client_state asks for.
func (s *Session) Apply(ctx context.Context, changes map[string]any) error {
	if len(changes) == 0 {
		return nil
	}
	s.calls.Lock()
	defer s.calls.Unlock()
	s.use()
	if err := s.client.SetState(ctx, changes); err != nil {
		return s.fail(Misuse(fmt.Errorf("client_state: %w", err)))
	}
	s.record(&Event{AnsweredBy: AnsweredByTurn, Changed: cloneMap(changes)})
	return nil
}

// State returns the client's state. A client that can't give it fails the run.
func (s *Session) State(ctx context.Context) (map[string]any, error) {
	state, err := s.client.State(ctx)
	if err != nil {
		return nil, s.fail(Misuse(fmt.Errorf("reading the client's state: %w", err)))
	}
	return state, nil
}

// Client returns the run's client.
func (s *Session) Client() Client { return s.client }

// Executor returns the executor that serves the run's client-mode tools.
func (s *Session) Executor() tools.Executor { return executor{s} }

// Events returns what happened on the client, in order.
func (s *Session) Events() []Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.events)
}

// Earlier returns the tool calls the persona has answered.
func (s *Session) Earlier() []Answered {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.earlier)
}

// ShowPersona records the text about the client the persona is given to write
// its next message.
func (s *Session) ShowPersona(text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if text != "" {
		s.shown += text + "\n"
	}
	s.shownBefore = s.shown
}

// ShownPersona returns what the persona had been shown of the client, and had
// entered there, when it wrote its latest message. A fact in it was given to
// the persona, not made up. It is empty on a nil Session.
func (s *Session) ShownPersona() string {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.shownBefore
}

// Costs returns what each of the persona's answers cost.
func (s *Session) Costs() []types.CostInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.costs)
}

// Err returns every failure that kept the client from doing its part, joined.
// It matches ErrMisuse when the test caused the first: what goes wrong after,
// such as a server's odd reply to a persona whose model was down, follows from
// it.
func (s *Session) Err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.errs) == 0 || errors.Is(s.errs[0], ErrMisuse) {
		return errors.Join(s.errs...)
	}
	errs := slices.Clone(s.errs)
	for i, err := range errs {
		if errors.Is(err, ErrMisuse) {
			errs[i] = errors.New(err.Error())
		}
	}
	return errors.Join(errs...)
}

// Report is what happened on a run's client, for its result.
type Report struct {
	// State is what the client held when the run ended.
	State map[string]any `json:"state,omitempty"`
	// Events are the tool calls and state changes, in order.
	Events []Event `json:"events,omitempty"`
}

// Report returns the run's client activity. State is empty when the client
// can no longer give it.
func (s *Session) Report(ctx context.Context) *Report {
	state, err := s.client.State(ctx)
	if err != nil {
		state = nil
	}
	return &Report{State: state, Events: s.Events()}
}

// jsonValue returns data, or its text as a JSON string when it isn't JSON, so
// that a mock's plain text can't make the run's result unreadable.
func jsonValue(data []byte) json.RawMessage {
	if len(bytes.TrimSpace(data)) == 0 {
		return nil
	}
	if json.Valid(data) {
		return bytes.Clone(data)
	}
	text, err := json.Marshal(string(data))
	if err != nil {
		return nil
	}
	return text
}

func (s *Session) record(e *Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, *e)
}

// fail records err and returns it.
func (s *Session) fail(err error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.errs = append(s.errs, err)
	return err
}

// misuseError is an error that matches ErrMisuse and reads as the one it wraps.
type misuseError struct{ error }

func (e misuseError) Unwrap() error { return e.error }

// Is reports a match with ErrMisuse.
func (misuseError) Is(target error) bool { return target == ErrMisuse }

// Misuse marks err as a mistake in the test, so that it matches ErrMisuse.
func Misuse(err error) error { return misuseError{err} }

// call runs one client-mode tool call.
func (s *Session) call(
	ctx context.Context, d *tools.ToolDescriptor, c tools.ToolCall,
) (*tools.ToolExecutionResult, error) {
	s.running.RLock()
	defer s.running.RUnlock()
	e := &Event{Tool: d.Name, Args: jsonValue(c.Args)}
	res, err := s.route(ctx, d, c, e)
	var toolErr *ToolError
	switch {
	case errors.As(err, &toolErr):
		e.Error = toolErr.Message
		res, err = &tools.ToolExecutionResult{Status: tools.ToolStatusFailed, Error: toolErr.Message}, nil
	case err != nil:
		e.Error = err.Error()
	default:
		e.Result = jsonValue(res.Content)
	}
	s.record(e)
	return res, err
}

// route finds who answers the call: the persona, when the scenario says so;
// the client, when it serves the tool; else the tool's own mock.
func (s *Session) route(
	ctx context.Context, d *tools.ToolDescriptor, c tools.ToolCall, e *Event,
) (*tools.ToolExecutionResult, error) {
	persona := s.tools[d.Name].AnsweredBy == arenaconfig.ClientAnsweredByPersona
	if !persona && !s.client.Serves(d.Name) {
		e.AnsweredBy = AnsweredByMock
		return s.callMock(ctx, d, c)
	}

	s.calls.Lock()
	defer s.calls.Unlock()
	var res Result
	var err error
	if persona {
		e.AnsweredBy = AnsweredByPersona
		res.Content, err = s.ask(ctx, d, c.Args)
	} else {
		e.AnsweredBy = AnsweredByClient
		res, err = s.callClient(ctx, d, c.Args)
	}
	if err != nil {
		return nil, err
	}
	e.Changed = res.Changed
	if err := s.checkResult(d, &res); err != nil {
		return nil, s.fail(Misuse(err))
	}
	return &tools.ToolExecutionResult{Status: tools.ToolStatusComplete, Content: res.Content, Parts: res.Parts}, nil
}

// callClient runs the call on the client. An error the agent should see is a
// ToolError; any other is recorded.
func (s *Session) callClient(ctx context.Context, d *tools.ToolDescriptor, args json.RawMessage) (Result, error) {
	s.mu.Lock()
	callCtx, clock := newCallClock(ctx, s.turn, d)
	s.calling, s.clock, s.used = d.Name, clock, true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.calling, s.clock = "", nil
		s.mu.Unlock()
		clock.stop()
	}()

	res, err := s.client.Call(callCtx, d.Name, args)
	var toolErr *ToolError
	switch {
	case err == nil || errors.As(err, &toolErr):
		return res, err
	case callCtx.Err() != nil:
		return res, s.fail(err) // it was stopped, which is no verdict on the test
	}
	return res, s.fail(Misuse(err))
}

// checkResult holds a result to the tool's output_schema. The runtime does
// too, but only tells the agent, which would hide a mistake in the test. Text
// that is JSON is read as the JSON when that is what the schema asks for: many
// MCP servers send every result as text.
func (s *Session) checkResult(d *tools.ToolDescriptor, res *Result) error {
	if len(d.OutputSchema) == 0 || len(res.Parts) > 0 {
		return nil
	}
	if _, _, err := s.validator.CoerceResult(d, res.Content); err != nil {
		if inner := jsonInText(res.Content); inner != nil && s.validator.ValidateResult(d, inner) == nil {
			res.Content = inner
			return nil
		}
		return fmt.Errorf("%s: the result does not match the tool's output_schema: %w", d.Name, err)
	}
	return nil
}

func (s *Session) callMock(
	ctx context.Context, d *tools.ToolDescriptor, c tools.ToolCall,
) (*tools.ToolExecutionResult, error) {
	name := tools.ExecutorNameFor(d, nil)
	mock, ok := s.mocks[name].(tools.AsyncCallExecutor)
	if !ok {
		return nil, fmt.Errorf("%s: no %s executor for its mock result", d.Name, name)
	}
	return mock.ExecuteCallAsync(ctx, d, c)
}

// ask puts the call to the persona playing the user.
func (s *Session) ask(ctx context.Context, d *tools.ToolDescriptor, args json.RawMessage) (json.RawMessage, error) {
	s.mu.Lock()
	answer, earlier := s.answer, slices.Clone(s.earlier)
	s.mu.Unlock()
	if answer == nil {
		return nil, s.fail(Misuse(fmt.Errorf(
			"%s: answered_by persona, but the turn is scripted, so there is no persona to answer", d.Name)))
	}
	state, err := s.State(ctx)
	if err != nil {
		return nil, err
	}
	return s.put(answer, &Question{
		Tool: d.Name, Description: d.Description, Args: args, Schema: d.OutputSchema, State: state, Earlier: earlier,
	}, args)
}

// declinedAnswer is what a refused question is recorded as.
var declinedAnswer = json.RawMessage(`"declined"`)

// put has the persona answer q, and keeps the answer, with asked as what it
// was asked, for it to stay consistent with.
func (s *Session) put(
	answer func(Question) (json.RawMessage, types.CostInfo, error), q *Question, asked json.RawMessage,
) (json.RawMessage, error) {
	reply, cost, err := answer(*q)
	declined := errors.Is(err, ErrDeclined)
	s.mu.Lock()
	s.costs = append(s.costs, cost)
	if err == nil || declined {
		kept := Answered{Tool: q.Tool, Args: bytes.Clone(asked), Answer: reply}
		if declined {
			kept.Answer = declinedAnswer
		}
		s.earlier = append(s.earlier, kept)
	}
	s.mu.Unlock()
	if declined {
		return nil, ErrDeclined
	}
	if err != nil {
		return nil, s.fail(fmt.Errorf("%s: the persona's answer: %w", q.Tool, err))
	}
	return reply, nil
}

// executor serves a session's client-mode tools.
type executor struct{ s *Session }

var _ tools.AsyncCallExecutor = executor{}

// Name routes client-mode tools here.
func (executor) Name() string { return executorName }

// ExecuteCallAsync runs the call; it never suspends one.
func (e executor) ExecuteCallAsync(
	ctx context.Context, d *tools.ToolDescriptor, c tools.ToolCall,
) (*tools.ToolExecutionResult, error) {
	return e.s.call(ctx, d, c)
}

// Execute runs a call with no ID, returning only its JSON result.
func (e executor) Execute(ctx context.Context, d *tools.ToolDescriptor, args json.RawMessage) (json.RawMessage, error) {
	res, err := e.s.call(ctx, d, tools.ToolCall{Name: d.Name, Args: args})
	if err != nil {
		return nil, err
	}
	if res.Status == tools.ToolStatusFailed {
		return nil, errors.New(res.Error)
	}
	return res.Content, nil
}
