// Adapter: Arena RunResult/Message → Atlas model. The one place that knows
// Arena's wire shapes — mixed casing (RunResult PascalCase, Message snake_case),
// nanosecond latencies, and checks that live in meta.assertions / conversation_
// assertions rather than a single field. Covers the historical path; the live
// SSE camelCase bridge and derived trace events land in later WUs.
import { assignTimelineOrdinal, summarizeMessages } from "@altairalabs/atlas";
import type { AtlasEvent, AtlasMessage, AtlasReasoning, AtlasCheck, AtlasContentPart, AtlasToolCall, AtlasCheckViolation, ConstellationNode, ConstellationEdge, RawEvent, SessionMetrics } from "@altairalabs/atlas";
import type { ActiveRun, Message, RunResult, ContentPart, EvalResult, ValidationResult, WorkflowGraph, StageEventEntry, PresentedOutput } from "@/types";
import { promptTokens } from "./utils";

const ROLES = new Set(["user", "assistant", "system", "tool"]);
const toRole = (r: string): AtlasMessage["role"] => (ROLES.has(r) ? r : "assistant") as AtlasMessage["role"];
const MEDIA = new Set(["image", "audio", "video", "document"]);

// ---- content parts ----

function partOf(p: ContentPart): AtlasContentPart | null {
  if (MEDIA.has(p.type) && p.media) {
    return {
      type: p.type as "image" | "audio" | "video" | "document",
      media: {
        url: p.media.url,
        storageRef: p.media.storage_reference,
        mimeType: p.media.mime_type ?? "application/octet-stream",
        fileName: p.media.file_path,
        sizeBytes: p.media.size_bytes,
        width: p.media.width,
        height: p.media.height,
        durationMs: p.media.duration != null ? p.media.duration * 1000 : undefined,
      },
    };
  }
  return p.text ? { type: "text", text: p.text } : null;
}

// resolveStorage turns a media storage reference (a part's storage_reference,
// a presented output's ID) into a URL the browser can load. The server's
// /api/media route resolves it under the run's output directory.
export function resolveStorage(ref: string): string {
  return `/api/media/${ref.split("/").map(encodeURIComponent).join("/")}`;
}

// A presented output is a file the tool showed the person: a storage
// reference with its name, type and size. Atlas draws a media part by its
// kind (image inline, audio and video playable, anything else as a file row),
// resolving the reference through resolveStorage.
function outputPart(o: PresentedOutput): AtlasContentPart {
  const mimeType = o.mime_type ?? "application/octet-stream";
  const major = mimeType.split("/")[0];
  const type = (["image", "audio", "video"].includes(major) ? major : "document") as "image" | "audio" | "video" | "document";
  return {
    type,
    media: { storageRef: o.id, mimeType, fileName: o.filename, sizeBytes: o.size_bytes },
  };
}

function outputParts(outputs: PresentedOutput[] | undefined): AtlasContentPart[] {
  return (outputs ?? []).filter((o) => o.id).map(outputPart);
}

function partsOf(m: Message): AtlasContentPart[] {
  if (m.parts?.length) return m.parts.map(partOf).filter(Boolean) as AtlasContentPart[];
  if (m.content) return [{ type: "text", text: m.content }];
  // A tool-result message carries its output in tool_result.parts, not in
  // content — without this it renders as an empty "tool" bubble. Surface the
  // result (e.g. a workflow__transition's {event, target_state}) so the turn
  // shows what the tool actually returned.
  if (m.role === "tool" && (m.tool_result?.parts?.length || m.tool_result?.outputs?.length)) {
    return [
      ...((m.tool_result.parts ?? []).map(partOf).filter(Boolean) as AtlasContentPart[]),
      ...outputParts(m.tool_result.outputs),
    ];
  }
  return [];
}

function toolCallsOf(m: Message): AtlasToolCall[] | undefined {
  if (!m.tool_calls?.length) return undefined;
  return m.tool_calls.map((c) => {
    const res = m.tool_result && m.tool_result.id === c.id ? m.tool_result : undefined;
    return {
      id: c.id,
      callId: c.id,
      name: c.name,
      args: c.args,
      status: res ? (res.error ? "error" : "success") : "success",
      error: res?.error,
      result: res ? resultParts(res.parts, res.outputs) : undefined,
      durationMs: res?.latency_ms,
    };
  });
}

// resultParts is what a tool call returned followed by the files it presented.
function resultParts(parts: ContentPart[] | undefined, outputs: PresentedOutput[] | undefined): AtlasContentPart[] {
  return [...((parts ?? []).map(partOf).filter(Boolean) as AtlasContentPart[]), ...outputParts(outputs)];
}

// ---- checks ----
// Arena serialises assertion/eval/guardrail results in several shapes. The
// message-level `meta.assertions.results` and run-level `conversation_assertions.
// results` share this loose shape; EvalResult (`eval_results`) is separate.

interface RawAssertion {
  type?: string;
  name?: string;
  passed?: boolean;
  score?: number;
  message?: string;
  action?: AtlasCheck["action"];
  details?: { score?: number; value?: unknown; explanation?: string; metric_value?: number; passed?: boolean };
  config?: { params?: { eval_type?: string; action?: AtlasCheck["action"] } };
  violations?: { turn_index?: number; description?: string; evidence?: Record<string, unknown> }[];
}

function violationsOf(vs?: RawAssertion["violations"]): AtlasCheckViolation[] | undefined {
  return vs?.map((v) => ({ turnIndex: v.turn_index, description: v.description ?? "", evidence: v.evidence }));
}

function assertionToCheck(r: RawAssertion): AtlasCheck {
  const evalType = r.config?.params?.eval_type;
  const action = r.action ?? r.config?.params?.action;
  const kind: AtlasCheck["kind"] = evalType === "guardrail" || action ? "guardrail" : "assertion";
  const passed = r.passed ?? (typeof r.details?.value === "boolean" ? (r.details.value as boolean) : undefined);
  return {
    type: evalType || r.type || r.name || "assertion",
    kind,
    passed,
    score: r.score ?? r.details?.score ?? r.details?.metric_value,
    action: kind === "guardrail" ? action ?? (passed === false ? "block" : "allow") : undefined,
    explanation: r.message ?? r.details?.explanation,
    violations: violationsOf(r.violations),
  };
}

function evalToCheck(e: EvalResult): AtlasCheck {
  const isBool = typeof e.value === "boolean";
  return {
    type: e.type || e.eval_id,
    kind: isBool ? "assertion" : "eval",
    passed: isBool ? (e.value as boolean) : undefined,
    score: e.score,
    explanation: e.explanation || e.message,
    durationMs: e.duration_ms,
    error: e.error,
    skipped: e.skipped,
    skipReason: e.skip_reason,
    violations: e.violations?.map((v) => ({ turnIndex: v.turn_index, description: v.description ?? "", evidence: v.evidence })),
    turnIndex: e.turn_index,
  };
}

// Message assertions are persisted under meta.assertions.results.
function metaAssertions(m: Message): RawAssertion[] {
  const a = (m.meta as { assertions?: { results?: RawAssertion[] } } | undefined)?.assertions;
  return Array.isArray(a?.results) ? a!.results! : [];
}

// What a guardrail actually caught is under details.value.violations — a list
// of human-readable strings ('contains "damn"'). Arena also flattens these onto
// run.Violations, but stringified through Go's map formatter, so this is the
// only structured source. Without it a guardrail renders as a bare name and
// outcome, which says a validator fired but never what tripped it.
function validatorViolations(v: ValidationResult): string[] {
  const value = (v.details as { value?: { violations?: unknown } } | undefined)?.value;
  const list = value?.violations;
  return Array.isArray(list) ? list.filter((s): s is string => typeof s === "string") : [];
}

function validationToCheck(v: ValidationResult, i: number): AtlasCheck {
  const found = validatorViolations(v);
  return {
    type: v.validator_type,
    kind: "guardrail",
    passed: v.passed,
    action: v.passed ? "allow" : "block",
    // turnIndex makes each one a click-through to the turn it fired on.
    // Deliberately not also set as `explanation`: every surface that renders a
    // check prints the explanation immediately above the violation list, so the
    // two would say the same thing twice — and the violation line is the better
    // of the two, being per-item and clickable.
    violations: found.length ? found.map((description) => ({ turnIndex: i, description })) : undefined,
  };
}

function messageChecks(m: Message, i: number, run: RunResult): AtlasCheck[] {
  const out: AtlasCheck[] = [];
  for (const r of metaAssertions(m)) out.push(assertionToCheck(r));
  for (const v of m.validations ?? []) out.push(validationToCheck(v, i));
  for (const e of run.eval_results ?? []) if (e.turn_index === i) out.push(evalToCheck(e));
  return out;
}

// Conversation checks are under `conversation_assertions` (snake, wire) — read
// the PascalCase field too in case an endpoint re-marshals.
function convResults(run: RunResult): RawAssertion[] {
  const ca = (run as { conversation_assertions?: { results?: RawAssertion[] } }).conversation_assertions ?? run.ConversationAssertions;
  return Array.isArray(ca?.results) ? (ca!.results as RawAssertion[]) : [];
}

export function conversationChecks(run: RunResult): AtlasCheck[] {
  const out: AtlasCheck[] = [];
  for (const r of convResults(run)) out.push(assertionToCheck(r));
  for (const e of run.eval_results ?? []) if (e.turn_index == null) out.push(evalToCheck(e));
  return out;
}

// ---- metrics ----

function metricsOf(m: Message): AtlasMessage["metrics"] {
  const latencyNs = (m.cost_info as { latency_ns?: number } | undefined)?.latency_ns;
  const latencyMs = m.latency_ms ?? (latencyNs != null ? latencyNs / 1e6 : undefined);
  if (latencyMs == null && !m.cost_info) return undefined;
  return {
    latencyMs: latencyMs != null ? Math.round(latencyMs) : undefined,
    inputTokens: m.cost_info ? promptTokens(m.cost_info) : undefined,
    // Of that input, what the provider read from and wrote to its prompt cache.
    cacheReadTokens: m.cost_info?.cached_tokens || undefined,
    cacheWriteTokens: m.cost_info?.quantities?.cache_write_token || undefined,
    outputTokens: m.cost_info?.output_tokens,
    costUsd: m.cost_info?.total_cost_usd,
  };
}

function tsOf(m: Message, i: number, baseMs: number): string {
  if (m.timestamp) return m.timestamp;
  return new Date(baseMs + i * 1000).toISOString();
}

// enforceMonotonicTimestamps rewrites the adapted messages' timestamps to be
// strictly increasing. The replay scrubber derives its range from min/max of
// these timestamps, so a single bad value wrecks it: tool-result messages are
// persisted with Go's zero time ("0001-01-01T00:00:00Z"), which parses to year
// 1 and blows the range out to ~2000 years — collapsing every real turn into a
// sliver and showing a nonsense end time. Any non-increasing (or unparseable)
// timestamp is bumped to the previous one + 1s, so mock runs whose turns all
// share a millisecond still spread into a readable, ordered scrubber.
function enforceMonotonicTimestamps(messages: AtlasMessage[]): AtlasMessage[] {
  let lastMs = Number.NEGATIVE_INFINITY;
  for (const m of messages) {
    let ms = Date.parse(m.timestamp);
    if (Number.isNaN(ms) || ms <= lastMs) {
      ms = (lastMs === Number.NEGATIVE_INFINITY ? Date.now() : lastMs) + 1000;
    }
    lastMs = ms;
    m.timestamp = new Date(ms).toISOString();
  }
  return messages;
}

// ---- top-level ----

// Atlas's JsonView renders an undefined-valued key as a literal `undefined`
// line rather than omitting it, so every optional field we leave unset shows up
// as a row of noise in the Inspector's Raw tab — a sparse turn carries five of
// them before any real content. Optional fields are cheaper to write as
// `x: cond ? v : undefined` than to conditionally spread, so drop them here
// instead of contorting every construction site.
//
// `meta` is exempt: it is raw JSON straight off the wire, so it cannot contain
// `undefined` (JSON has no such literal), and recursing would deep-copy an
// _llm_trace payload on every adapt for no gain.
function pruneUndefined<T>(value: T): T {
  if (Array.isArray(value)) return value.map((v) => pruneUndefined(v)) as unknown as T;
  if (value && typeof value === "object") {
    const out: Record<string, unknown> = {};
    for (const [k, v] of Object.entries(value)) {
      if (v === undefined) continue;
      out[k] = k === "meta" ? v : pruneUndefined(v);
    }
    return out as T;
  }
  return value;
}

// reasoningOf maps a turn's thinking onto the Atlas message so MessageBubble
// renders its ReasoningDisclosure. Returns undefined for turns without a trace
// — an empty trace is normal (a one-step answer has nothing to summarise), and
// pruneUndefined then drops the key rather than showing an empty disclosure.
function reasoningOf(m: Message): AtlasReasoning | undefined {
  const r = m.reasoning;
  if (!r || (!r.text && !r.redacted)) return undefined;
  return { text: r.text, redacted: r.redacted };
}

export function adaptMessage(m: Message, i: number, run: RunResult, baseMs: number): AtlasMessage {
  const checks = messageChecks(m, i, run);
  return pruneUndefined({
    id: `m${i}`,
    role: toRole(m.role),
    sequenceNum: i,
    timestamp: tsOf(m, i, baseMs),
    parts: partsOf(m),
    toolCalls: toolCallsOf(m),
    metrics: metricsOf(m),
    reasoning: reasoningOf(m),
    checks: checks.length ? checks : undefined,
    error: run.Error && i === run.Messages.length - 1 ? { message: run.Error } : undefined,
    // Carry Arena's meta through so the Inspector (Raw tab + future custom tabs)
    // can surface _llm_trace / _llm_raw_request / _llm_raw_response / persona etc.
    meta: m.meta,
  });
}

// Live path: the SSE reducer already normalises camelCase → the snake Message
// shape (liveMessageToMessage), so we just map those in-flight turns to Atlas.
// No run context yet (checks stream separately), so this is lighter than adaptRun.
export function adaptLiveMessages(messages: Message[]): AtlasMessage[] {
  const baseMs = Date.now();
  return enforceMonotonicTimestamps(
    messages.map((m, i) =>
      pruneUndefined({
        id: `m${i}`,
        role: toRole(m.role),
        sequenceNum: i,
        timestamp: m.timestamp ?? new Date(baseMs + i * 1000).toISOString(),
        parts: partsOf(m),
        toolCalls: toolCallsOf(m),
        metrics: metricsOf(m),
        reasoning: reasoningOf(m),
        meta: m.meta,
      }),
    ),
  );
}

export interface AdaptedRun {
  title: string;
  messages: AtlasMessage[];
  checks?: AtlasCheck[];
  recording?: { src: string };
  // The header's figures. Left out, they are added up from the messages.
  metrics?: SessionMetrics;
}

// Arena's WorkflowGraph maps almost 1:1 onto ConstellationGraph: node.kind is
// the same vocabulary; edges rename from/to → source/target; the dim/gold
// overlay fields (set by overlayWorkflowRun for the taken path) pass straight
// through. A node referenced as someone's parent becomes a group container.
const START_ID = "__start";
const END_ID = "__end";

export function adaptWorkflow(graph: WorkflowGraph): { nodes: ConstellationNode[]; edges: ConstellationEdge[] } {
  const parents = new Set(graph.nodes.map((n) => n.parent).filter(Boolean) as string[]);
  const nodes: ConstellationNode[] = graph.nodes.map((n) => ({
    id: n.id,
    kind: n.kind,
    label: n.label,
    dim: n.dim,
    parent: n.parent,
    group: parents.has(n.id) || undefined,
  }));
  const edges: ConstellationEdge[] = graph.edges.map((e, i) => ({
    id: `${e.from}->${e.to}-${i}`,
    source: e.from,
    target: e.to,
    label: e.label,
    dashed: e.dashed,
    gold: e.gold,
    dim: e.dim,
  }));

  // Match buildFlowElements: bookend the graph with synthetic start/end nodes
  // so even a single-node scenario reads as a flow. Wire start into every entry
  // node and every terminal node into end (fall back to first/last top-level
  // node when the graph doesn't flag any).
  //
  // Both bookends used to be `terminator`, which Atlas deprecated because it
  // was doing double duty: a graph could hold two final states spelled two
  // ways, so it now renders as `output`. That makes the spelling actively
  // wrong here — our START would draw as a final state. They were always an
  // entry and an output; say so.
  if (graph.nodes.length) {
    const top = graph.nodes.filter((n) => !n.parent);
    const entries = top.filter((n) => n.entry);
    const terminals = top.filter((n) => n.terminal);
    const starts = entries.length ? entries : top.slice(0, 1);
    const ends = terminals.length ? terminals : top.slice(-1);
    nodes.unshift({ id: START_ID, kind: "entry", label: "start" });
    nodes.push({ id: END_ID, kind: "output", label: "end" });
    for (const n of starts) edges.unshift({ id: `${START_ID}->${n.id}`, source: START_ID, target: n.id });
    for (const n of ends) edges.push({ id: `${n.id}->${END_ID}`, source: n.id, target: END_ID });
  }
  return { nodes, edges };
}

// Live counterpart of adaptRun, so a still-running trial renders through the
// same SessionReview as a completed one instead of a separate legacy UI. An
// ActiveRun carries no checks or recording yet — those arrive with the saved
// RunResult, at which point adaptRun takes over for the same trial.
export function adaptLiveRun(run: ActiveRun): AdaptedRun {
  return {
    title: `${run.scenario} · ${run.provider}`,
    messages: adaptLiveMessages(run.messages),
  };
}

// isRunResult distinguishes the two run shapes on the wire: a completed
// RunResult has PascalCase Messages, a live ActiveRun lowercase messages.
// Keeping the check here means callers never re-derive it — an earlier
// inline version of this test in App silently routed every in-flight run
// into the pre-migration inspector.
export function isRunResult(run: RunResult | ActiveRun | undefined): run is RunResult {
  return !!run && "Messages" in run && Array.isArray((run as RunResult).Messages);
}

// adaptAnyRun renders either shape through the same path.
export function adaptAnyRun(run: RunResult | ActiveRun): AdaptedRun {
  return isRunResult(run) ? adaptRun(run) : adaptLiveRun(run);
}

// runMetrics is a run's figures, with its own totals where it has them: some of
// a run's cost is on no message, such as a persona's answers to client tools.
function runMetrics(run: RunResult, messages: AtlasMessage[]): SessionMetrics {
  const summed = summarizeMessages(messages);
  const cost = run.Cost;
  if (!cost?.total_cost_usd && !cost?.input_tokens && !cost?.output_tokens) return summed;
  return {
    ...summed,
    inputTokens: promptTokens(cost),
    cacheReadTokens: cost.cached_tokens || undefined,
    cacheWriteTokens: cost.quantities?.cache_write_token || undefined,
    outputTokens: cost.output_tokens,
    costUsd: cost.total_cost_usd,
  };
}

export function adaptRun(run: RunResult): AdaptedRun {
  const baseMs = Date.parse(run.StartTime) || Date.now();
  const messages = enforceMonotonicTimestamps(
    (run.Messages ?? []).map((m, i) => adaptMessage(m, i, run, baseMs)),
  );
  const checks = conversationChecks(run);
  return {
    title: `${run.ScenarioID} · ${run.ProviderID}`,
    messages,
    checks: checks.length ? checks : undefined,
    recording: run.RecordingPath ? { src: `/api/media/${encodeURI(run.RecordingPath)}` } : undefined,
    metrics: runMetrics(run, messages),
  };
}

// ---- pipeline stage trace ----

// stageTraceEvents turns a run's stage.started / stage.completed /
// stage.failed events into rows for SessionReview's Trace tab: one row per
// stage execution. A started stage shows as in progress until its completion
// or failure arrives, which then fills in the duration and outcome. Stages
// that start more than once (every turn runs the pipeline again) pair in
// order, so each execution keeps its own row.
export function stageTraceEvents(entries: StageEventEntry[] | undefined): AtlasEvent[] {
  if (!entries?.length) return [];
  const ordered = [...entries].sort(
    (a, b) => (Date.parse(a.timestamp) || 0) - (Date.parse(b.timestamp) || 0) || a.seq - b.seq,
  );
  const rows: RawEvent[] = [];
  // Per stage name, the rows still waiting for their completion, oldest first.
  const open = new Map<string, { row: number; start: StageEventEntry }[]>();
  for (const [i, e] of ordered.entries()) {
    if (e.phase === "started") {
      const queue = open.get(e.name) ?? [];
      queue.push({ row: rows.length, start: e });
      open.set(e.name, queue);
      rows.push(stageRow(e, `stage-${i}`));
      continue;
    }
    const pending = open.get(e.name)?.shift();
    if (!pending) {
      rows.push(stageRow(e, `stage-${i}`));
      continue;
    }
    // Keep the start time so the row sits where the stage began.
    rows[pending.row] = stageRow(
      { ...e, timestamp: pending.start.timestamp, stageType: e.stageType ?? pending.start.stageType },
      rows[pending.row].id,
    );
  }
  return assignTimelineOrdinal(rows);
}

function stageRow(e: StageEventEntry, id: string): RawEvent {
  const status = e.phase === "started" ? "started" : e.phase === "failed" ? "error" : "success";
  return {
    id,
    timestamp: e.timestamp,
    type: `stage.${e.phase}`,
    label: e.error ? `${e.name}: ${e.error}` : e.name,
    category: "pipeline-stage",
    status,
    durationMs: e.phase === "started" || e.duration == null ? undefined : e.duration * 1000,
    payload: { name: e.name, stageType: e.stageType, error: e.error },
  };
}
