#!/usr/bin/env python3
"""A fake shop app on a phone, as an MCP server.

The agent sees it only as screenshots and works it by clicking and typing, as
it would a real screen. It uses nothing outside Python's standard library.

    shop.py            serve on stdin and stdout
    shop.py --http     serve over HTTP+SSE on port 8080, for a container
"""

import base64
import json
import queue
import struct
import sys
import threading
import uuid
import zlib
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

WIDTH, HEIGHT = 480, 400
MAX_ITEMS = 5  # what fits above the basket page's buttons

# A 5x7 font: each character is five columns, lowest bit at the top.
FONT = {
    " ": "0000000000", "A": "7e1111117e", "B": "7f49494936", "C": "3e41414122", "D": "7f4141221c",
    "E": "7f49494941", "F": "7f09090901", "G": "3e4149497a", "H": "7f0808087f", "I": "00417f4100",
    "J": "2040413f01", "K": "7f08142241", "L": "7f40404040", "M": "7f020c027f", "N": "7f0408107f",
    "O": "3e4141413e", "P": "7f09090906", "Q": "3e4151215e", "R": "7f09192946", "S": "4649494931",
    "T": "01017f0101", "U": "3f4040403f", "V": "1f2040201f", "W": "3f4038403f", "X": "6314081463",
    "Y": "0708700807", "Z": "6151494543", "0": "3e5149453e", "1": "00427f4000", "2": "4261514946",
    "3": "2141454b31", "4": "1814127f10", "5": "2745454539", "6": "3c4a494930", "7": "0171090503",
    "8": "3649494936", "9": "064949291e", ".": "0060600000", ",": "0050300000", ":": "0036360000",
    "-": "0808080808", "'": "0005030000", "/": "2010080402", "?": "0201510906", "_": "4040404040",
}
INK, GREY, PAPER, BLUE = 0, 1, 2, 3
PALETTE = bytes([20, 20, 20, 225, 225, 225, 255, 255, 255, 40, 90, 200])


class Shop:
    """The app: a page, a basket and an address being typed."""

    def __init__(self):
        self.state = {"page": "/home", "basket": [], "address": ""}

    def buttons(self):
        """What can be clicked on this page: label, box and action."""
        page = self.state["page"]
        if page == "/home":
            return [
                ("ADD BLUE MUG", (20, 120, 440, 50), lambda: self.add("blue mug")),
                ("ADD TEAPOT", (20, 190, 440, 50), lambda: self.add("teapot")),
                ("GO TO BASKET", (20, 320, 440, 50), lambda: self.open("/basket")),
            ]
        if page == "/basket":
            return [
                ("CHECK OUT", (20, 250, 440, 50), lambda: self.open("/checkout")),
                ("BACK TO SHOP", (20, 320, 440, 50), lambda: self.open("/home")),
            ]
        if page == "/checkout":
            return [("PLACE ORDER", (20, 320, 440, 50), self.order)]
        return []

    def add(self, item):
        self.state["basket"].append(item)

    def open(self, page):
        self.state["page"] = page

    def order(self):
        if self.state["basket"] and self.state["address"].strip():
            self.state["page"] = "/order-confirmed"

    def lines(self):
        """The text on this page, under its title."""
        page, basket = self.state["page"], self.state["basket"]
        if page == "/home":
            return ["MUGS AND TEAPOTS", f"IN YOUR BASKET: {len(basket)}"]
        if page == "/basket":
            lines = [f"- {item}" for item in basket] or ["- empty"]
            if len(lines) > MAX_ITEMS:
                lines[MAX_ITEMS - 1:] = [f"AND {len(lines) - MAX_ITEMS + 1} MORE"]
            return ["YOUR BASKET"] + lines
        if page == "/checkout":
            return ["CHECK OUT", "TYPE YOUR ADDRESS:", f"{self.state['address']}_"]
        if page == "/order-confirmed":
            return ["ORDER CONFIRMED", f"SENDING TO: {self.state['address']}"]
        return ["PAGE NOT FOUND"]

    def click(self, x, y):
        for _, (left, top, width, height), action in self.buttons():
            if left <= x < left + width and top <= y < top + height:
                action()
                return

    def type(self, text):
        if self.state["page"] == "/checkout":
            self.state["address"] += text

    def screenshot(self):
        pixels = [bytearray([PAPER]) * WIDTH for _ in range(HEIGHT)]
        for row, line in enumerate(self.lines()):
            write(pixels, line, 20, 24 + row * 34, INK)
        for label, (left, top, width, height), _ in self.buttons():
            for y in range(top, top + height):
                pixels[y][left:left + width] = bytes([BLUE]) * width
            write(pixels, label, left + 16, top + 14, PAPER)
        return png(pixels)


def write(pixels, text, x, y, colour, scale=3):
    for char in text.upper():
        columns = bytes.fromhex(FONT.get(char, FONT["?"]))
        for column, bits in enumerate(columns):
            for row in range(7):
                if bits >> row & 1:
                    left = x + column * scale
                    for line in range(y + row * scale, y + (row + 1) * scale):
                        if left + scale <= WIDTH:
                            pixels[line][left:left + scale] = bytes([colour]) * scale
        x += 6 * scale


def png(pixels):
    def chunk(kind, data):
        body = kind + data
        return struct.pack(">I", len(data)) + body + struct.pack(">I", zlib.crc32(body))

    header = struct.pack(">IIBBBBB", WIDTH, HEIGHT, 8, 3, 0, 0, 0)
    rows = b"".join(b"\0" + bytes(row) for row in pixels)
    return (b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", header) + chunk(b"PLTE", PALETTE)
            + chunk(b"IDAT", zlib.compress(rows)) + chunk(b"IEND", b""))


def tool(name, description, **properties):
    return {"name": name, "description": description,
            "inputSchema": {"type": "object", "properties": properties, "required": list(properties)}}


TOOLS = [
    tool("screenshot", "See the screen"),
    tool("click", "Click a point", x={"type": "integer"}, y={"type": "integer"}),
    tool("type_text", "Type into the page", text={"type": "string"}),
    # These two are for the test: PromptArena calls them, never the agent.
    tool("get_client_state", "Read the app's state"),
    tool("set_client_state", "Change the app's state", state={"type": "object"}),
]


def call(shop, name, args):
    """Runs one tool. What the agent can do ends with the screen it sees."""
    if name == "get_client_state":
        return [{"type": "text", "text": json.dumps(shop.state)}]
    if name == "set_client_state":
        shop.state.update(args["state"])
        return [{"type": "text", "text": "{}"}]
    if name == "click":
        shop.click(args["x"], args["y"])
    elif name == "type_text":
        shop.type(args["text"])
    elif name != "screenshot":
        raise ValueError(f"no tool named {name}")
    data = base64.b64encode(shop.screenshot()).decode()
    return [{"type": "image", "data": data, "mimeType": "image/png"}]


def answer(shop, request):
    """Returns the reply to a JSON-RPC request, or None for a notification."""
    if "id" not in request:
        return None
    reply = {"jsonrpc": "2.0", "id": request["id"]}
    method, params = request.get("method"), request.get("params") or {}
    if method == "initialize":
        reply["result"] = {"protocolVersion": "2025-06-18", "capabilities": {"tools": {}},
                           "serverInfo": {"name": "shop", "version": "1.0.0"}}
    elif method == "ping":
        reply["result"] = {}
    elif method == "tools/list":
        reply["result"] = {"tools": TOOLS}
    elif method == "tools/call":
        try:
            reply["result"] = {"content": call(shop, params["name"], params.get("arguments") or {})}
        except (KeyError, TypeError, ValueError) as err:
            reply["result"] = {"isError": True, "content": [{"type": "text", "text": str(err)}]}
    else:
        reply["error"] = {"code": -32601, "message": "method not found"}
    return reply


def serve_stdio():
    shop = Shop()
    for line in sys.stdin:
        reply = answer(shop, json.loads(line))
        if reply:
            print(json.dumps(reply), flush=True)


def serve_http(port=8080):
    """HTTP+SSE: replies go out on the stream the client opened at /sse."""
    shop, lock, streams = Shop(), threading.Lock(), {}

    class Handler(BaseHTTPRequestHandler):
        def do_GET(self):
            if self.path != "/sse":
                self.send_error(404)
                return
            session, replies = uuid.uuid4().hex, queue.Queue()
            streams[session] = replies
            self.send_response(200)
            self.send_header("Content-Type", "text/event-stream")
            self.end_headers()
            try:
                self.wfile.write(f"event: endpoint\ndata: /message?session={session}\n\n".encode())
                self.wfile.flush()
                while True:
                    self.wfile.write(f"event: message\ndata: {replies.get()}\n\n".encode())
                    self.wfile.flush()
            except OSError:
                pass  # the client went away
            finally:
                del streams[session]

        def do_POST(self):
            replies = streams.get(self.path.partition("session=")[2])
            body = self.rfile.read(int(self.headers.get("Content-Length", 0)))
            if replies is None:
                self.send_error(404)
                return
            with lock:
                reply = answer(shop, json.loads(body))
            self.send_response(202)
            self.send_header("Content-Length", "0")
            self.end_headers()
            if reply:
                replies.put(json.dumps(reply))

        def log_message(self, *args):
            pass

    ThreadingHTTPServer(("", port), Handler).serve_forever()


if __name__ == "__main__":
    if "--http" in sys.argv:
        serve_http()
    else:
        serve_stdio()
