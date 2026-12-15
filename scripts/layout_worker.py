#!/usr/bin/env python3
"""Local OpenVINO GenAI desktop layout worker speaking Layout Protocol v1.

Runs Qwen3-VL-4B-Instruct-int4-ov on Intel GPU (default) as a lazy child process
whose lifecycle follows the parent kvm-mcp / kvm-hub process.
"""
import json
import os
from pathlib import Path
import sys

os.environ["OPENVINO_TELEMETRY_OPTOUT"] = "1"

ROOT = Path(__file__).resolve().parents[1]
OV_SITE = ROOT / ".cache/vlm/ov_site"
if OV_SITE.is_dir():
    sys.path.insert(0, str(OV_SITE))

import cv2
import numpy as np
import openvino as ov
import openvino_genai as og

MODELS = Path(os.getenv("KVM_LAYOUT_MODELS") or ROOT / ".cache/vlm/models/Qwen3-VL-4B-Instruct-int4-ov")
DEVICE = os.getenv("KVM_LAYOUT_DEVICE", "GPU")
CACHE_DIR = Path(os.getenv("KVM_LAYOUT_CACHE") or ROOT / ".cache/vlm/ov_cache_int4ov" / DEVICE.lower())
SCALE_WIDTH = int(os.getenv("KVM_LAYOUT_WIDTH", "1920"))

SCHEMA = json.dumps({
    "type": "object",
    "properties": {
        "windows": {
            "type": "array",
            "items": {
                "type": "object",
                "properties": {
                    "app": {"type": "string"},
                    "maximized": {"type": "boolean"},
                    "bbox_2d": {
                        "type": "array",
                        "items": {"type": "integer"},
                        "minItems": 4,
                        "maxItems": 4,
                    },
                    "z_index": {"type": "integer"},
                    "active": {"type": "boolean"},
                },
                "required": ["app", "maximized", "bbox_2d", "z_index", "active"],
                "additionalProperties": False,
            },
        },
    },
    "required": ["windows"],
    "additionalProperties": False,
})

PROMPT = (
    "Detect every visible top-level application window in this Windows desktop screenshot.\n"
    "Look carefully for:\n"
    "1. Foreground floating windows (including terminal, file explorer, chat/messaging, Electron apps, and windows clipped at screen edges).\n"
    "2. Partially occluded middle-layer windows peeking out behind foreground windows (look for distinct title bars or window controls).\n"
    "3. Maximized windows (whether filling the whole desktop alone OR sitting behind floating windows, such as Google Chrome, IntelliJ IDEA, VS Code, or PowerShell).\n"
    "Always return at least one window if any application is open. Do not treat browser tabs or internal IDE panels as separate windows.\n"
    "For each window output:\n"
    "- app: desktop application name (for a web page inside a browser, use 'Google Chrome', not the web page name).\n"
    "- maximized: true if the window fills the desktop area above the taskbar (even if partially covered by floating windows).\n"
    "- bbox_2d: [x0, y0, x1, y1] in 0..1000 coordinates for the FULL window rectangle (if maximized, [0, 0, 1000, 963]; if partially occluded, estimate its full rectangle up to its visible borders).\n"
    "- z_index: stacking depth from front to back (0 = frontmost, increasing for windows behind it).\n"
    "- active: true only for the single active foreground window.\n"
    "Order windows from frontmost (z_index 0) to backmost. Return JSON only."
)


def read_exact(stream, n: int) -> bytes:
    buf = bytearray()
    while len(buf) < n:
        chunk = stream.read(n - len(buf))
        if not chunk:
            raise EOFError("truncated frame payload")
        buf.extend(chunk)
    return bytes(buf)


def create_pipeline():
    cv2.setNumThreads(1)
    CACHE_DIR.mkdir(parents=True, exist_ok=True)
    kwargs = {"CACHE_DIR": str(CACHE_DIR)}
    if "NPU" in DEVICE.upper():
        kwargs["MAX_PROMPT_LEN"] = 2048
        kwargs["MIN_RESPONSE_LEN"] = 512
    pipe = og.VLMPipeline(str(MODELS), DEVICE, **kwargs)
    cfg = og.GenerationConfig()
    cfg.max_new_tokens = 512
    cfg.do_sample = False
    cfg.structured_output_config = og.StructuredOutputConfig(json_schema=SCHEMA)
    return pipe, cfg


def to_pixels(b1000, w: int, h: int) -> list[int]:
    x0, y0, x1, y1 = b1000
    return [
        max(0, min(w, round(x0 * w / 1000.0))),
        max(0, min(h, round(y0 * h / 1000.0))),
        max(0, min(w, round(x1 * w / 1000.0))),
        max(0, min(h, round(y1 * h / 1000.0))),
    ]


def main():
    source = sys.stdin.buffer
    pipe, gen_cfg = create_pipeline()
    print(json.dumps({"version": 1, "ready": True}), flush=True)
    for line in source:
        header = json.loads(line)
        w, h, fmt = header["width"], header["height"], header.get("format", "rgb24")
        if header.get("version") != 1 or not (0 < w * h <= 4096 * 2304 and min(w, h) > 0):
            raise ValueError("invalid frame header")
        if fmt == "rgb24":
            raw = read_exact(source, w * h * 3)
            rgb = np.frombuffer(raw, dtype=np.uint8).reshape(h, w, 3)
        elif fmt == "gray8":
            raw = read_exact(source, w * h)
            gray = np.frombuffer(raw, dtype=np.uint8).reshape(h, w)
            rgb = cv2.cvtColor(gray, cv2.COLOR_GRAY2RGB)
        else:
            raise ValueError(f"unsupported format: {fmt}")

        if SCALE_WIDTH and SCALE_WIDTH < w:
            nh = max(1, round(h * SCALE_WIDTH / w))
            rgb = cv2.resize(rgb, (SCALE_WIDTH, nh), interpolation=cv2.INTER_AREA)
        rgb = np.ascontiguousarray(rgb)

        res = pipe.generate(PROMPT, image=ov.Tensor(rgb), generation_config=gen_cfg)
        obj = json.loads(res.texts[0])
        windows = []
        for it in obj.get("windows", []):
            windows.append({
                "app": str(it["app"]),
                "maximized": bool(it["maximized"]),
                "bbox": to_pixels(it["bbox_2d"], w, h),
                "z_index": int(it["z_index"]),
                "active": bool(it["active"]),
            })
        print(json.dumps({"windows": windows}, ensure_ascii=False, allow_nan=False), flush=True)
        del rgb


if __name__ == "__main__":
    main()
