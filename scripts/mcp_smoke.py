#!/usr/bin/env python3
"""Read-only MCP regression client. Prints counts, not OCR or image content."""
import base64
import json
import select
import struct
import subprocess
import sys

class Client:
    def __init__(self, command):
        self.proc = subprocess.Popen(command, stdin=subprocess.PIPE, stdout=subprocess.PIPE)
        self.seq = 0
        self.call("initialize", {"protocolVersion": "2025-11-25",
                  "capabilities": {}, "clientInfo": {"name": "hub-check", "version": "1"}})
        self.call("notifications/initialized", {}, True)

    def call(self, method, args, notification=False):
        self.seq += 1
        req = dict(jsonrpc="2.0", method=method, params=args)
        if not notification:
            req["id"] = self.seq
        self.proc.stdin.write(json.dumps(req).encode() + b"\n")
        self.proc.stdin.flush()
        if notification:
            return
        while True:
            if not select.select([self.proc.stdout], [], [], 20)[0]:
                raise TimeoutError(method)
            line = self.proc.stdout.readline()
            if not line:
                raise RuntimeError("MCP server disconnected")
            msg = json.loads(line)
            if msg.get("id") != self.seq:
                continue
            if "error" in msg:
                raise RuntimeError(msg["error"])
            return msg["result"]

    def tool(self, tool_name, ok=True, **args):
        result = self.call("tools/call", {"name": tool_name, "arguments": args})
        if bool(result.get("isError")) == ok:
            if ok:
                raise RuntimeError(tool_name, result["content"][0].get("text", "tool error"))
            raise AssertionError("unexpected success: " + tool_name)
        return result

    def close(self):
        self.proc.stdin.close()
        if self.proc.wait(timeout=5):
            raise RuntimeError("MCP process failed")

def smoke(client):
    tools = {t["name"] for t in client.call("tools/list", {})["tools"]}
    print("tools", sorted(tools), flush=True)
    assert {"kvm_status", "kvm_observe", "kvm_read", "kvm_find_elements", "kvm_wait_change",
            "kvm_screen", "kvm_changes", "kvm_wait_for", "kvm_code", "kvm_wait_symbol"} <= tools
    resources = {r["uri"] for r in client.call("resources/list", {})["resources"]}
    assert resources == {"kvm://status", "kvm://observation/latest"}
    status = client.tool("kvm_status")["structuredContent"]
    print("status", status, flush=True)
    assert status["video"]["online"]
    client.call("resources/read", {"uri": "kvm://status"})
    result = client.tool("kvm_observe")
    assert all(c["type"] == "text" for c in result["content"])
    obs = result["structuredContent"]
    print("observe", len(obs["elements"]), "lines", obs["ocr_ms"], "ms", flush=True)
    latest = client.call("resources/read", {"uri": "kvm://observation/latest"})
    assert json.loads(latest["contents"][0]["text"])["frame_id"] == obs["frame_id"]
    left, top, right, bottom = obs["active"]
    roi = [left, top, min(left+400, right), min(top+240, bottom)]
    wait = client.tool("kvm_wait_change", frame_id=obs["frame_id"], timeout_ms=280, roi=roi)
    d = wait["structuredContent"]
    print("change", d["changed"], "timeout", d.get("timed_out", False), flush=True)
    client.tool("kvm_wait_change", ok=False, frame_id="invalid")
    client.tool("kvm_observe", ok=False, roi=[-1,0,1,1])
    if status["video"]["source"] == "image":
        screen = client.tool("kvm_screen")["structuredContent"]
        assert screen["reset"] and screen["revision"] == obs["revision"]
        diff = client.tool("kvm_changes", since=screen["revision"])["structuredContent"]
        assert not diff.get("elements") and not diff.get("reset") and diff["frame_id"] != screen["frame_id"]
        reset = client.tool("kvm_changes", since="expired")["structuredContent"]
        assert reset["reset"] and reset.get("elements") == screen.get("elements")
        client.tool("kvm_wait_for", ok=False, query="", timeout_ms=100)
        missing = client.tool("kvm_wait_for", query="__MISSING_FIXTURE_TEXT__", timeout_ms=50)
        assert missing["structuredContent"] == {"timed_out": True}
        for el in screen.get("elements", []):
            if el["confidence_pct"] >= 60 and len(el["text"].encode()) <= 512:
                match = client.tool("kvm_wait_for", query=el["text"])["structuredContent"]
                assert match["match"]["element_id"] == el["element_id"]
                break
        brief = client.tool("kvm_read", limit=256)["structuredContent"]
        assert brief["source"] == "cache"
        assert brief.get("text", "") == "\n".join(e["text"] for e in obs["elements"])
        def size(obj):
            return len(json.dumps(obj, ensure_ascii=False, separators=(",", ":")).encode())
        print("structured bytes", size(obs), "compact bytes", size(brief))
        diff = client.tool("kvm_read", mode="diff")["structuredContent"]
        assert diff["source"] == "diff" and not diff["change"]["changed"] and "text" not in diff
        block = client.tool("kvm_read", mode="block", limit=2)["structuredContent"]
        assert block["source"] == "ocr" and len(block.get("text", "").splitlines()) <= 2
    if obs["elements"]:
        query = obs["elements"][0]["text"]
        found = client.tool("kvm_find_elements", query=query)["structuredContent"]
        print("matches",len(found["elements"]), flush=True)
        if status["video"]["source"] == "image":
            assert found["elements"] and d["timed_out"]
    part = client.tool("kvm_observe", roi=roi)["structuredContent"]
    assert part["roi"] == roi
    for element in part["elements"]:
        x,y,x2,y2 = element["bounds"]
        assert roi[0]<=x<x2<=roi[2] and roi[1]<=y<y2<=roi[3]
    if "kvm_screenshot" in tools:
        shot = client.tool("kvm_screenshot",roi=roi)
        png = base64.b64decode(shot["content"][0]["data"])
        assert png[:8] == b"\x89PNG\r\n\x1a\n"
        assert struct.unpack(">II",png[16:24]) == (roi[2]-left,roi[3]-top)
        print("ROI PNG validated in memory")
    print("ok", client.seq, "messages", flush=True)

if __name__ == "__main__":
    c = Client(["./bin/kvm-mcp"] + sys.argv[1:])
    try:
        smoke(c)
    finally:
        c.close()
