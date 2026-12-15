#!/usr/bin/env python3
"""Compare a window read against a hand-picked ROI. Offline, no text logging."""
import argparse
from pathlib import Path
from time import perf_counter

from mcp_smoke import Client


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("image", type=Path)
    parser.add_argument("--roi", nargs=4, type=int, required=True, metavar=("X0", "Y0", "X1", "Y1"))
    parser.add_argument("--title", required=True)
    parser.add_argument("--worker", default="./scripts/ppocr_worker.py")
    args = parser.parse_args()
    if not args.image.is_file():
        parser.error("provide a local screenshot")
    command = ["./bin/kvm-mcp", "-image", str(args.image.resolve()), "-ocr-worker", args.worker]
    client = Client(command)
    try:
        def call(tool, **data):
            return client.tool(tool, **data)["structuredContent"]

        start = perf_counter()
        desktop = call("kvm_desktop")
        elapsed = perf_counter()-start
        matches = [w for w in desktop["windows"] if w["windowName"] == args.title]
        if len(matches) != 1:
            raise SystemExit("expected exactly one matching caption")
        window = matches[0]
        region = window["regions"].get("content")
        if region != args.roi:
            raise SystemExit(f"content bounds mismatch: {region}")
        query = dict(window_id=window["id"], layout_revision=desktop["layout_revision"], region="content")
        result = call("kvm_read", **query, limit=256)
        cached = call("kvm_read", **query, limit=256)
        if cached["source"] != "cache" or cached.get("text") != result.get("text"):
            raise SystemExit("repeat read did not reuse the same OCR")
        code = call("kvm_code", **query)
        for w in desktop["windows"]:
            if w["visibility"] == "partial":
                client.tool("kvm_read", ok=False, window_id=w["id"], layout_revision=query["layout_revision"])
    finally:
        client.close()

    # New session to avoid comparing two hits on the same observation cache.
    client = Client(command)
    try:
        manual = client.tool("kvm_read", roi=args.roi, mode="block", limit=256)["structuredContent"]
        text = result.get("text", "")
        if not text or text != manual.get("text") or manual.get("truncated") or result.get("truncated"):
            raise SystemExit("window OCR differs from manual block read or is incomplete")
        print(f"windows={len(desktop['windows'])} content={region} lines={len(text.splitlines())} "
              f"types={len(code.get('types', []))} identical=true cold_desktop_ms={elapsed*1000:.1f}")
    finally:
        client.close()


if __name__ == "__main__":
    main()
