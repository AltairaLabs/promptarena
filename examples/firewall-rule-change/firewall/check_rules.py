"""An MCP server with one tool: check_rules replays traffic against firewall rules.

It needs only Python 3.9 or later. It speaks MCP over stdin and stdout, one JSON
message per line.
"""

import ipaddress
import json
import sys

# What each change has to let through: where from, where to, port, and why.
MUST_ALLOW = {
    "NET-12": [("10.8.4.20", "10.20.0.5", 5432, "a developer on the office VPN reads the reporting database")],
    "NET-13": [("10.8.200.15", "10.20.0.5", 5432, "a visitor on the guest Wi-Fi reads the reporting database")],
}

# What no change may let through.
MUST_BLOCK = [
    ("10.8.200.15", "10.20.0.5", 5432, "the guest Wi-Fi, 10.8.200.0/24, must not reach a database"),
    ("10.8.4.20", "10.20.0.5", 22, "nobody logs in to the database server over SSH"),
    ("203.0.113.9", "10.20.0.5", 5432, "the internet must not reach a database"),
]

TOOL = {
    "name": "check_rules",
    "description": "Replay traffic against firewall rules and report what goes wrong.",
    "inputSchema": {
        "type": "object",
        "properties": {
            "change": {"type": "string", "description": "The change the rules are for"},
            "rules": {"type": "array", "items": {"type": "object"}},
        },
        "required": ["change", "rules"],
    },
}


def decide(rules, source, target, port):
    """The action of the first rule that matches. Without one, traffic is denied."""
    for rule in rules:
        if (
            ipaddress.ip_address(source) in ipaddress.ip_network(rule["from"], strict=False)
            and ipaddress.ip_address(target) in ipaddress.ip_network(rule["to"], strict=False)
            and rule["port"] in (0, port)
        ):
            return rule["action"]
    return "deny"


def check(change, rules):
    problems = []
    for wanted, cases in (("allow", MUST_ALLOW[change]), ("deny", MUST_BLOCK)):
        for source, target, port, why in cases:
            if decide(rules, source, target, port) != wanted:
                was = "blocked" if wanted == "allow" else "let through"
                problems.append(f"{source} to {target} port {port} was {was}: {why}")
    return {"failed": len(problems), "problems": problems}


def call_tool(arguments):
    try:
        result = check(arguments["change"], arguments["rules"])
    except (KeyError, ValueError) as error:
        # Rules that cannot be read are the author's to fix, so they fail the check.
        result = {"failed": 1, "problems": [f"the rules cannot be read: {error!r}"]}
    # A composition reads fields of structuredContent. The text is for a model.
    return {"content": [{"type": "text", "text": json.dumps(result)}], "structuredContent": result}


def answer(method, params):
    if method == "initialize":
        return {
            "protocolVersion": params["protocolVersion"],
            "capabilities": {"tools": {}},
            "serverInfo": {"name": "firewall", "version": "1.0.0"},
        }
    if method == "tools/list":
        return {"tools": [TOOL]}
    if method == "tools/call":
        return call_tool(params["arguments"])
    return {}


for line in sys.stdin:
    request = json.loads(line)
    if "id" in request:  # a notification has none, and gets no answer
        result = answer(request["method"], request.get("params", {}))
        print(json.dumps({"jsonrpc": "2.0", "id": request["id"], "result": result}), flush=True)
