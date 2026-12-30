// src/types.ts

// === SSE Events ===

export interface SSEEvent {
  // Bus publish order. Required to reassemble anything split across frames —
  // arrival order is not publish order.
  sequence?: number;
  type: string;
  timestamp: string;
  executionId?: string;
  conversationId?: string;
  data?: unknown;
}

export interface ArenaRunStartedData {
  scenario: string;
  provider: string;
  region: string;
}

export interface ArenaRunCompletedData {
  duration: number;
  cost: number;
}

export interface ArenaRunFailedData {
  error: string;
}

export interface ArenaTurnData {
  turn_index: number;
  role: string;
  scenario: string;
  error?: string;
}

// StageEventData is the payload of a pipeline stage lifecycle event
// (stage.started / stage.completed / stage.failed). duration is in seconds and
// error is empty on stage.started (arena/web/event_adapter.go stagePayload).
export interface StageEventData {
  name: string;
  stageType?: string;
  duration?: number;
  error?: string;
}

// StageEventEntry is one stage lifecycle event as recorded on a run.
export interface StageEventEntry {
  phase: "started" | "completed" | "failed";
  name: string;
  stageType?: string;
  duration?: number;
  error?: string;
  timestamp: string;
  // SSE sequence number: a tiebreak for events that share a timestamp.
  seq: number;
}

export interface ProviderCallData {
  provider: string;
  model: string;
  duration?: number;
  cost?: number;
  error?: string;
}

// ReasoningDeltaData is one fragment of a model's thinking, streamed as it is
// produced. round and providerCallId are the join key shared with that round's
// tool and provider events — without them, fragments from two tool-loop rounds
// are indistinguishable.
export interface ReasoningDeltaData {
  text: string;
  round?: number;
  providerCallId?: string;
}

// ContentDeltaData is one chunk of assistant text. There is no content delta on
// the event bus; the server broadcasts these explicitly from the interactive
// chunk stream.
export interface ContentDeltaData {
  index: number;
  delta: string;
}

export interface MessageCreatedData {
  role: string;
  content: string;
  index: number;
  toolCalls?: MessageToolCall[];
  toolResult?: MessageToolResult | null;
  reasoning?: MessageReasoning | null;
}

// MessageReasoning is a model's "thinking" for a turn — a sibling of content,
// never part of the answer. Only the displayable text and the redacted flag
// reach the browser; provider-native opaque entries stay server-side.
export interface MessageReasoning {
  text?: string;
  redacted?: boolean;
}

// MessageFullData is the payload of the `message.full` SSE event: the same
// full, persisted Message the historical/REST path renders (role/content/
// parts/tool_calls/tool_result/timestamp/latency_ms/cost_info/finish_reason/
// meta/validations), plus the message's index in the conversation. It
// supersedes the thin MessageCreatedData for the same index once it arrives.
export interface MessageFullData {
  index: number;
  message: Message;
}

export interface MessageUpdatedData {
  index: number;
  latencyMs: number;
  inputTokens: number;
  outputTokens: number;
  totalCost: number;
}

export interface ToolCallEventData {
  toolName: string;
  callId: string;
  status: string;
}

export interface ValidationEventData {
  validatorName: string;
  validatorType: string;
  error: string;
  monitorOnly: boolean;
  score?: number;
}

// === REST API ===

export interface RunRequest {
  providers?: string[];
  scenarios?: string[];
  regions?: string[];
  runs?: number; // how many times to run the field (each a distinct sweep)
}

export interface RunStartedResponse {
  combinations: number;
  status: "started";
}

export interface ProviderInfo {
  id: string;
  type: string;
  model?: string;
}

export interface ScenarioInfo {
  id: string;
  description?: string;
}

export interface RunOptionsResponse {
  providers: ProviderInfo[];
  scenarios: ScenarioInfo[];
}

// RunRef mirrors GET /api/results — a run's ID plus the scenario × provider
// cell it belongs to, and nothing else. The coordinates let the UI fetch full
// results for only the slice it is charting, instead of pulling every
// transcript in the store to find out which cells have data.
export interface RunRef {
  run_id: string;
  scenario_id: string;
  provider_id: string;
}

// === Workflow Graph ===
// Mirrors the Go backend's GET /api/workflow response exactly (no x/y —
// layout is a frontend concern, see src/lib/workflowFlow.ts's dagre pass).

export interface WorkflowGraphNode {
  id: string;
  label: string;
  kind: "entry" | "output" | "agent" | "prompt" | "tool" | "branch";
  entry: boolean;
  terminal: boolean;
  // parent is the owning state's node id for a prompt-composition "step"
  // node; unset for top-level state nodes. Mirrors the backend field.
  parent?: string;
  // dim is a frontend-only overlay field set by arenaView's
  // overlayWorkflowRun — never present in the raw backend payload.
  dim?: boolean;
}

export interface WorkflowGraphEdge {
  from: string;
  to: string;
  label?: string;
  dashed?: boolean;
  // gold/dim are frontend-only overlay fields set by arenaView's
  // overlayWorkflowRun — never present in the raw backend payload.
  gold?: boolean;
  dim?: boolean;
}

export interface WorkflowGraph {
  nodes: WorkflowGraphNode[];
  edges: WorkflowGraphEdge[];
}

// === Run Results ===

export interface RunResult {
  RunID: string;
  PromptPack: string;
  Region: string;
  ScenarioID: string;
  ProviderID: string;
  Labels?: Record<string, string>;
  Params: Record<string, unknown>;
  Messages: Message[];
  Commit: Record<string, unknown>;
  Cost: CostInfo;
  ToolStats?: ToolStats;
  Violations: ValidationError[];
  StartTime: string;
  EndTime: string;
  Duration: number;
  Error: string;
  Skipped?: boolean;
  SkipReason?: string;
  SelfPlay: boolean;
  PersonaID: string;
  AssistantRole?: SelfPlayRoleInfo;
  UserRole?: SelfPlayRoleInfo;
  MediaOutputs: MediaOutput[];
  RecordingPath?: string;
  ConversationAssertions?: AssertionsSummary;
  eval_results?: EvalResult[];
  A2AAgents: A2AAgentInfo[];
  Client?: ClientReport;
  TrialResults?: TrialResults;
}

// ClientReport is what happened on a run's simulated client.
export interface ClientReport {
  state?: Record<string, unknown>;
  events?: ClientEvent[];
}

export interface ClientEvent {
  // Empty when a turn's client_state made the change.
  tool?: string;
  answered_by: string;
  args?: unknown;
  result?: unknown;
  error?: string;
  changed?: Record<string, unknown>;
}

export interface EvalResult {
  eval_id: string;
  type: string;
  score?: number;
  value?: unknown;
  metric_value?: number;
  explanation?: string;
  duration_ms: number;
  error?: string;
  message?: string;
  details?: Record<string, unknown>;
  violations?: EvalViolation[];
  skipped?: boolean;
  skip_reason?: string;
  session_id?: string;
  turn_index?: number;
}

export interface EvalViolation {
  turn_index?: number;
  description?: string;
  evidence?: Record<string, unknown>;
}

export interface Message {
  role: string;
  content: string;
  parts?: ContentPart[];
  tool_calls?: MessageToolCall[];
  tool_result?: MessageToolResult;
  timestamp?: string;
  latency_ms?: number;
  cost_info?: CostInfo;
  finish_reason?: string;
  reasoning?: MessageReasoning;
  meta?: Record<string, unknown>;
  validations?: ValidationResult[];
}

export interface ContentPart {
  type: "text" | "image" | "audio" | "video" | "document" | "thinking";
  text?: string;
  media?: MediaContent;
}

export interface MediaContent {
  mime_type: string;
  file_path?: string;
  url?: string;
  storage_reference?: string;
  format?: string;
  size_kb?: number;
  size_bytes?: number;
  duration?: number;
  width?: number;
  height?: number;
}

export interface MessageToolCall {
  id: string;
  name: string;
  args: Record<string, unknown>;
}

export interface MessageToolResult {
  id: string;
  name: string;
  error?: string;
  error_type?: string;
  parts: ContentPart[];
  latency_ms: number;
  // Files the tool presented to the person: references into media storage,
  // never bytes, and never part of what the model was given.
  outputs?: PresentedOutput[];
}

export interface PresentedOutput {
  id: string;
  filename?: string;
  mime_type?: string;
  size_bytes?: number;
}

export interface CostInfo {
  input_tokens: number;
  output_tokens: number;
  cached_tokens?: number;
  input_cost_usd: number;
  output_cost_usd: number;
  cached_cost_usd?: number;
  total_cost_usd: number;
  // Billable quantities by unit. cache_write_token is the input written to
  // the provider's prompt cache, which no headline field counts.
  quantities?: Record<string, number>;
}

export interface ToolStats {
  total_calls: number;
  by_tool: Record<string, number>;
}

export interface ValidationError {
  type: string;
  tool: string;
  detail: string;
}

export interface ValidationResult {
  validator_type: string;
  passed: boolean;
  details?: Record<string, unknown>;
  timestamp?: string;
}

export interface AssertionsSummary {
  failed: number;
  passed: boolean;
  results: ConversationValidationResult[];
  total: number;
}

export interface ConversationValidationResult {
  name?: string;
  type: string;
  passed: boolean;
  score?: number;
  message?: string;
  details?: Record<string, unknown>;
  violations?: ConversationViolation[];
}

export interface ConversationViolation {
  turn_index: number;
  description: string;
  evidence?: Record<string, unknown>;
  timestamp?: string;
}

export interface TrialResults {
  trial_count: number;
  pass_rate: number;
  flakiness_score: number;
  per_assertion_stats?: Record<string, AssertionTrialStats>;
}

export interface AssertionTrialStats {
  pass_rate: number;
  pass_count: number;
  fail_count: number;
  flakiness_score: number;
}

export interface MediaOutput {
  Type: string;
  MIMEType: string;
  SizeBytes: number;
  Duration?: number;
  Width?: number;
  Height?: number;
  FilePath: string;
  Thumbnail: string;
  MessageIdx: number;
  PartIdx: number;
}

export interface A2AAgentInfo {
  name: string;
  description: string;
  skills?: A2ASkillInfo[];
}

export interface A2ASkillInfo {
  id: string;
  name: string;
  description?: string;
  tags?: string[];
}

export interface SelfPlayRoleInfo {
  provider?: string;
  model?: string;
  region?: string;
}

// === App State ===

// LiveMessage is what ActiveRun.messages stores: the SSE index plus whatever
// Message fields are known so far. The thin `message.created` event
// populates only role/content/tool_calls/tool_result; the later
// `message.full` event upserts the same index with the rest (cost_info,
// meta, latency_ms, validations, parts, timestamp, finish_reason) once the
// backend has persisted the message — the same shape the historical/REST
// `adaptMessage` path already renders.
export interface LiveMessage extends Message {
  index: number;
}

// StreamingTurn is the assistant turn currently being generated, before any
// message exists to hang it on. Reasoning deltas in particular arrive *before*
// message.created, so this cannot be stored on a LiveMessage.
//
// Both fields are previews from lossy routes. When the finished message lands
// (message.created / message.full) it is authoritative and this is cleared —
// the streamed text is replaced, never appended to.
export interface StreamingTurn {
  // index of the message being generated, from the content delta; -1 until a
  // content delta arrives (reasoning can start before any text does).
  index: number;
  content: string;
  // Reasoning fragments keyed by the bus sequence number, NOT a concatenated
  // string. The event bus dispatches through a worker pool, so fragments do not
  // arrive in publish order — joining them as they land produced "C = = 3"
  // where the model wrote "C = 3". Sort on seq before display.
  reasoningParts: ReasoningPart[];
}

export interface ReasoningPart {
  seq: number;
  text: string;
}

export interface ActiveRun {
  runId: string;
  scenario: string;
  provider: string;
  region: string;
  startTime: string;
  turnIndex: number;
  messages: LiveMessage[];
  // Present only while a turn is mid-flight.
  streaming?: StreamingTurn;
  costs: { inputTokens: number; outputTokens: number; totalCost: number };
  status: "running" | "completed" | "failed";
  duration?: number;
  error?: string;
  // Pipeline stage lifecycle events seen for this run, in arrival order. Only
  // events this page observed live: REST results do not carry them.
  stageEvents?: StageEventEntry[];
}

export interface ArenaState {
  connected: boolean;
  runs: Record<string, ActiveRun>;
  completedRunIds: string[];
  totalCost: number;
  totalTokens: number;
  logs: LogEntry[];
}

export interface LogEntry {
  timestamp: string;
  level: "info" | "error";
  message: string;
  runId?: string;
}

// === Atlas Viewmodels (arenaView selectors) ===

export interface TrialCell {
  scenarioId: string;
  providerId: string;
  key: string; // `${scenarioId}:${providerId}`
  passRate: number; // 0-100, AGGREGATE pass rate across all of this cell's runs
  passedCount: number; // number of runs that passed
  totalRuns: number; // number of runs aggregated
  passed: boolean; // passRate === 100 (every run passed — fully reliable)
  scored: boolean; // has run data (a real aggregate)
  history: ("pass" | "fail" | "error")[]; // each scored trial's outcome, oldest→newest (capped)
  best: boolean; // most reliable provider in this scenario row
  costUsd: number; // average cost per run
  latencyMs: number; // average latency per run (ms)
  runId: string; // the latest run's RunID (for reference/drill)
  hasData: boolean; // false => empty cell (no runs yet)
}

export interface TrialRow {
  scenarioId: string;
  label: string;
  cells: TrialCell[];
}

export interface TrialMatrix {
  providers: { id: string; label: string }[];
  rows: TrialRow[];
}

export interface Standing {
  rank: number;
  providerId: string;
  label: string;
  wins: number;
  leader: boolean;
}

export interface OverallGauge {
  passRate: number;
  passed: number;
  total: number;
  caption: string; // e.g. "13 / 20 passed"
}

// FieldEstimate projects the cost and wall-clock time of a "Run the field × N",
// derived from each target cell's historical per-run averages. covered/total
// report how many of the target cells actually had history — when covered <
// total the totals are a lower bound (unrun cells contribute nothing).
export interface FieldEstimate {
  costUsd: number; // total estimated spend across all sweeps
  timeMs: number; // estimated wall-clock time across all sweeps
  covered: number; // target cells that had historical data to estimate from
  total: number; // target cells in one sweep (selected scenarios × providers)
}

// RunBatch is one "Run the field" — every RunResult whose RunID shares the
// leading timestamp prefix, summarized for the ledger.
export interface RunBatch {
  batchId: string; // the shared RunID timestamp prefix, e.g. "2026-07-23T14-50-02Z"
  startedAt: string; // earliest StartTime in the batch (ISO), for display/sort
  results: RunResult[]; // the runs in this batch
  scenarios: string[]; // unique scenario ids covered
  providers: string[]; // unique provider ids covered
  passRate: number; // 0-100 across scored runs (0 when none scored)
  totalCostUsd: number; // summed cost of the batch
}
