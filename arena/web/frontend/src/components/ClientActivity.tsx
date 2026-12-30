import type { CSSProperties, ReactNode } from "react";
import { JsonView, type SessionReviewTab } from "@altairalabs/atlas";
import type { ClientEvent, ClientReport, RunResult } from "@/types";

const ANSWERED_BY: Record<string, string> = {
  client: "answered by the client",
  persona: "answered by the persona",
  mock: "answered by the tool's mock result",
};

const labelStyle: CSSProperties = {
  font: "var(--text-size-mono-label) var(--font-mono)",
  color: "var(--star-800)",
};

const cardStyle: CSSProperties = {
  border: "1px solid var(--hairline)",
  borderRadius: "var(--radius-md)",
  background: "var(--surface-2)",
  padding: "10px 12px",
  display: "flex",
  flexDirection: "column",
  gap: 8,
};

const headingStyle: CSSProperties = { font: "600 13px var(--font-sans)", color: "var(--star-300)", margin: 0 };

function Field({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div>
      <div style={labelStyle}>{label}</div>
      {children}
    </div>
  );
}

function EventCard({ event }: { event: ClientEvent }) {
  return (
    <li style={cardStyle}>
      {event.tool ? (
        <div style={{ display: "flex", gap: 8, alignItems: "baseline" }}>
          <span style={{ font: "600 13px var(--font-mono)", color: "var(--star-300)" }}>{event.tool}</span>
          <span style={labelStyle}>{ANSWERED_BY[event.answered_by] ?? `answered by ${event.answered_by}`}</span>
        </div>
      ) : (
        <span style={headingStyle}>State changed by the turn</span>
      )}
      {event.args != null && <Field label="Arguments"><JsonView value={event.args} /></Field>}
      {event.result != null && <Field label="Answer"><JsonView value={event.result} /></Field>}
      {event.error && (
        <Field label="Error"><span style={{ color: "var(--status-error-text)" }}>{event.error}</span></Field>
      )}
      {event.changed && <Field label="Set"><JsonView value={event.changed} /></Field>}
    </li>
  );
}

// ClientActivity shows what happened on a run's simulated client: the agent's
// tool calls and the turns' state changes in order, then what it held at the
// end.
export function ClientActivity({ report }: { report: ClientReport }) {
  const events = report.events ?? [];
  return (
    <div style={{ display: "flex", flexDirection: "column", gap: 16, height: "100%", overflow: "auto", padding: 12, boxSizing: "border-box" }}>
      {events.length === 0 ? (
        <div style={labelStyle}>The agent did not use the client.</div>
      ) : (
        <ol style={{ listStyle: "none", margin: 0, padding: 0, display: "flex", flexDirection: "column", gap: 8 }}>
          {events.map((event, i) => <EventCard key={i} event={event} />)}
        </ol>
      )}
      <section aria-label="State at the end" style={cardStyle}>
        <h3 style={headingStyle}>State at the end</h3>
        {report.state ? <JsonView value={report.state} /> : <div style={labelStyle}>No state was reported.</div>}
      </section>
    </div>
  );
}

// clientTab is the run view's Client tab, for a run whose scenario has a
// client.
export function clientTab(run: RunResult): SessionReviewTab[] {
  const report = run.Client;
  if (!report) return [];
  return [{ id: "client", label: "Client", render: () => <ClientActivity report={report} /> }];
}
