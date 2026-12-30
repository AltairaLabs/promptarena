import { render, screen, within } from "@testing-library/react";
import { describe, it, expect } from "vitest";
import { ClientActivity, clientTab } from "./ClientActivity";
import type { ClientReport, RunResult } from "@/types";

const report: ClientReport = {
  state: { page: "/returns" },
  events: [
    { answered_by: "turn", changed: { page: "/orders" } },
    { tool: "ask_questions", answered_by: "persona", args: { q: "when?" }, result: { hours: "9 to 5" } },
    { tool: "open_page", answered_by: "client", error: "no such page" },
  ],
};

describe("ClientActivity", () => {
  it("lists what happened in order, with who answered", () => {
    render(<ClientActivity report={report} />);
    const [turn, asked, failed] = screen.getAllByRole("listitem");
    expect(turn).toHaveTextContent("State changed by the turn");
    expect(turn).toHaveTextContent("/orders");
    expect(within(asked).getByText("ask_questions")).toBeInTheDocument();
    expect(asked).toHaveTextContent("answered by the persona");
    expect(asked).toHaveTextContent("when?");
    expect(asked).toHaveTextContent("9 to 5");
    expect(failed).toHaveTextContent("no such page");
  });

  it("shows what the client held at the end", () => {
    render(<ClientActivity report={report} />);
    expect(screen.getByRole("region", { name: "State at the end" })).toHaveTextContent("/returns");
  });

  it("says so when nothing happened and the state is unknown", () => {
    render(<ClientActivity report={{}} />);
    expect(screen.getByText("The agent did not use the client.")).toBeInTheDocument();
    expect(screen.getByRole("region", { name: "State at the end" })).toHaveTextContent("No state was reported.");
  });
});

describe("clientTab", () => {
  it("is offered only for a run that has a client", () => {
    expect(clientTab({ RunID: "r", Client: report } as RunResult).map((t) => t.label)).toEqual(["Client"]);
    expect(clientTab({ RunID: "r" } as RunResult)).toEqual([]);
  });
});
