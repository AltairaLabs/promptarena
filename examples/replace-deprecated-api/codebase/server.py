"""An MCP server for the code in shop/: search it, read it, and check a change to it.

It needs only Python 3.9 or later. It speaks MCP over stdin and stdout, one JSON
message per line. It never writes a file, and never runs the code it checks.
"""

import ast
import json
import sys
from pathlib import Path

FILES = {f"shop/{path.name}": path.read_text() for path in sorted(Path(__file__).parent.glob("shop/*.py"))}
DEPRECATED = "get_price"
DEFINED_IN = "shop/prices.py"


def search_code(arguments):
    text = arguments["text"]
    return {
        "matches": [
            f"{name}:{number}: {line.strip()}"
            for name, code in FILES.items()
            for number, line in enumerate(code.splitlines(), 1)
            if text in line
        ]
    }


def read_file(arguments):
    return {"code": FILES[arguments["file"]]}


def apply(edits):
    """The files after the edits, and what is wrong with the edits themselves."""
    files, problems = dict(FILES), []
    for edit in edits:
        name, old = edit["file"], edit["old"]
        found = files.get(name, "").count(old) if old else 0
        if found == 1:
            files[name] = files[name].replace(old, edit["new"])
        else:
            problems.append(f"{name}: the old text of an edit is there {found} times, not once: {old!r}")
    return files, problems


def missing(call, function):
    """The parameters of a function that a call gives no value for."""
    parameters = [a.arg for a in function.args.args]
    required = parameters[: len(parameters) - len(function.args.defaults)]
    named = {keyword.arg for keyword in call.keywords}
    return [name for name in required[len(call.args) :] if name not in named]


def check_change(arguments):
    """Check a change without running it: no use of the old function, and complete calls."""
    files, problems = apply(arguments["edits"])
    trees = {}
    for name, code in files.items():
        try:
            trees[name] = ast.parse(code)
        except SyntaxError as error:
            problems.append(f"{name}:{error.lineno}: {error.msg}")
    functions = {n.name: n for tree in trees.values() for n in ast.walk(tree) if isinstance(n, ast.FunctionDef)}
    for name, tree in trees.items():
        used = sorted({n.lineno for n in ast.walk(tree) if isinstance(n, ast.Name) and n.id == DEPRECATED})
        if name != DEFINED_IN:
            problems += [f"{name}:{line}: still uses {DEPRECATED}" for line in used]
        for node in ast.walk(tree):
            if isinstance(node, ast.Call) and isinstance(node.func, ast.Name) and node.func.id in functions:
                for parameter in missing(node, functions[node.func.id]):
                    problems.append(f"{name}:{node.lineno}: {node.func.id} is called without {parameter}")
    return {"failed": len(problems), "problems": problems}


# Each tool: what runs it, its description and its arguments.
TOOLS = {
    "search_code": (search_code, "Find the lines of code that contain a text.", {"text": {"type": "string"}}),
    "read_file": (read_file, "Read a file.", {"file": {"type": "string", "enum": list(FILES)}}),
    "check_change": (
        check_change,
        "Check that a change removes every use of the deprecated function and breaks no call.",
        {"edits": {"type": "array", "items": {"type": "object"}}},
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
            "serverInfo": {"name": "codebase", "version": "1.0.0"},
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
