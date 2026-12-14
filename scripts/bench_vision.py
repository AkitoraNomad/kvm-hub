#!/usr/bin/env python3
"""Synthetic-only MCP latency and text checks. Never opens a capture stream."""
import argparse
import json
import os
from pathlib import Path
import statistics
import subprocess
import tempfile
import time
import unicodedata

from mcp_smoke import Client

LINES = ["Open Project", "设备设置", "README.md", "项目管理", "Build successful",
         "Search Everywhere", "取消", "Terminal", "Test 1234", "保存文件",
         "src/main.cpp", "Settings"]
FONT = "/usr/share/fonts/noto-cjk/NotoSansCJK-Regular.ttc"


def draw(path, size=24):
    cmd = ["magick", "-size", "1920x1080", "xc:#202329", "-fill", "#e5ebf2",
           "-font", os.getenv("KVM_BENCH_FONT", FONT), "-pointsize", str(size)]
    for i, label in enumerate(LINES):
        cmd.extend(["-annotate", f"+{40+610*(i//4)}+{50+55*(i%4)+295*(i//4)}", label])
    subprocess.run(cmd + ["-depth", "8", str(path)], check=True)


def norm(text):
    return "".join(unicodedata.normalize("NFKC", text).lower().split())


def measure(path, device, n):
    args = ["./bin/kvm-mcp", "-image", str(path)]
    if device != "tesseract":
        os.environ["KVM_OCR_DEVICE"] = device
        args.extend(["-ocr-worker", "./scripts/ppocr_worker.py"])
    c = Client(args)
    try:
        for w, h, count in [(1920, 1080, 12), (600, 270, 4)]:
            timings, hits = [], []
            for i in range(n+1):
                # Distinct ROIs force actual recognition, not a cache hit.
                start = time.perf_counter()
                o = c.tool("kvm_observe", roi=[i, 0, w, h])["structuredContent"]
                timings.append((time.perf_counter()-start)*1000)
                assert not o.get("cached")
                words = {norm(el["text"]) for el in o["elements"]}
                hits.append(sum(norm(s) in words for s in LINES[:count]))
            cached = []
            for _ in range(10):
                start = time.perf_counter()
                change = c.tool("kvm_changes", since=o["revision"], roi=o["roi"])["structuredContent"]
                cached.append((time.perf_counter()-start)*1000)
                assert not change.get("reset") and not change.get("elements") and change["revision"] == o["revision"]
            print(json.dumps(dict(device=device, width=w, first_ms=round(timings[0], 1),
                                  median_ms=round(statistics.median(timings[1:]), 1),
                                  cache_ms=round(statistics.median(cached), 2),
                                  max_ms=round(max(timings[1:]), 1), hits=hits, labels=count)), flush=True)
    finally:
        c.close()


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("devices", nargs="*", default=["tesseract", "CPU", "GPU", "NPU"])
    parser.add_argument("--runs", type=int, choices=range(1, 21), default=5)
    parser.add_argument("--size", type=int, choices=(14, 24), default=24)
    args = parser.parse_args()
    with tempfile.TemporaryDirectory() as tmp:
        image = Path(tmp)/"fixture.png"
        draw(image, args.size)
        for device in args.devices:
            measure(image, device, args.runs)
