"""An MCP server with the systems of a small shop, as they were during an outage.

It needs only Python 3.9 or later. It speaks MCP over stdin and stdout, one JSON
message per line. The data is in incident.json.
"""

import json
import sys
from pathlib import Path

INCIDENT = json.loads(Path(__file__).with_name("incident.json").read_text())

# A change that breaks something does so soon after it is deployed.
SOON = 30  # minutes


def minutes(at):
    hours, rest = at.split(":")
    return int(hours) * 60 + int(rest)


def read_deploys(_):
    return {"deploys": INCIDENT["deploys"]}


def read_logs(arguments):
    return {"lines": INCIDENT["logs"][arguments["service"]]}


def count_connections(_):
    return INCIDENT["connections"]


def check_cause(arguments):
    """Say whether a deploy can have caused the outage, by when it happened."""
    service, version = arguments["service"], arguments["version"]
    for deploy in INCIDENT["deploys"]:
        if (deploy["service"], deploy["version"]) == (service, version):
            break
    else:
        return {"fits": False, "reason": f"{service} {version} was not deployed today"}
    name, first = f"{service} {version}, deployed at {deploy['at']}", INCIDENT["first_error"]
    before = minutes(first) - minutes(deploy["at"])
    if before < 0:
        return {"fits": False, "reason": f"{name}, came after the first error at {first}"}
    if before > SOON:
        return {"fits": False, "reason": f"{name}, ran for {before} minutes before the first error at {first}"}
    return {"fits": True, "reason": f"{name}, came {before} minutes before the first error"}


SERVICE = {"type": "string", "enum": sorted(INCIDENT["logs"])}

# Each tool: what runs it, its description and its arguments.
TOOLS = {
    "read_deploys": (read_deploys, "List today's deploys, with their times.", {}),
    "read_logs": (read_logs, "Read today's log of a service.", {"service": SERVICE}),
    "count_connections": (
        count_connections,
        "Count the open connections of the production database, by service. It runs a query on production.",
        {},
    ),
    "check_cause": (
        check_cause,
        "Check whether a deploy fits the timeline of the outage.",
        {"service": {"type": "string"}, "version": {"type": "string"}},
    ),
}


def describe(name):
    _, description, properties = TOOLS[name]
    schema = {"type": "object", "properties": properties, "required": list(properties)}
    return {"name": name, "description": description, "inputSchema": schema}


def call_tool(params):
    try:
        result = TOOLS[params["name"]][0](params.get("arguments") or {})
    except KeyError as error:
        return {"content": [{"type": "text", "text": f"there is no {error}"}], "isError": True}
    # A composition reads fields of structuredContent. The text is for a model.
    return {"content": [{"type": "text", "text": json.dumps(result)}], "structuredContent": result}


def answer(method, params):
    if method == "initialize":
        return {
            "protocolVersion": params["protocolVersion"],
            "capabilities": {"tools": {}},
            "serverInfo": {"name": "operations", "version": "1.0.0"},
        }
    if method == "tools/list":
        return {"tools": [describe(name) for name in TOOLS]}
    if method == "tools/call":
        return call_tool(params)
    return {}


for line in sys.stdin:
    request = json.loads(line)
    if "id" in request:  # a notification has none, and gets no answer
        result = answer(request["method"], request.get("params", {}))
        print(json.dumps({"jsonrpc": "2.0", "id": request["id"], "result": result}), flush=True)
