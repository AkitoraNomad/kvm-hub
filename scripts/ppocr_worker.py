#!/usr/bin/env python3
"""Local PP-OCRv5 Mobile adapter for the KVM grayscale worker protocol."""
import json
import os
from pathlib import Path
import sys

os.environ["OPENVINO_TELEMETRY_OPTOUT"] = "1"
import cv2
import numpy as np
import openvino as ov

MODELS = Path(os.getenv("KVM_OCR_MODELS") or Path(__file__).resolve().parents[1] / ".cache/ocr")
DEVICE = os.getenv("KVM_OCR_DEVICE", "CPU")
DH, DW = 544, 960
RH, RW, WIDE = 48, 320, 960


class OCR:
    def __init__(self, device):
        cv2.setNumThreads(1)
        core = ov.Core()
        self.chars = [""] + (MODELS / "ppocrv5_dict.txt").read_text(encoding="utf-8").splitlines() + [" "]

        def compile_stage(stage, h, w):
            model = core.read_model(MODELS / f"ch_PP-OCRv5_{stage}_mobile.onnx")
            model.reshape([1, 3, h, w])
            if stage == "rec":
                if model.output().shape[-1] != len(self.chars):
                    raise ValueError("dictionary does not match model")
                # Return just the winning symbol and score for each CTC timestep.
                top = ov.opset13.topk(model.get_result().input_value(0), ov.opset13.constant(1, np.int32),
                                     2, "max", "none", "i32")
                model = ov.Model([top.output(0), top.output(1)], model.get_parameters())
            return core.compile_model(model, device, {"PERFORMANCE_HINT": "LATENCY"})

        self.det = compile_stage("det", DH, DW)
        self.rec = compile_stage("rec", RH, RW)
        self.wide = None
        self.compile_wide = lambda: compile_stage("rec", RH, WIDE)

    def boxes(self, gray):
        h, w = gray.shape
        scale = min(DW / w, DH / h, 3.0)
        nw, nh = max(1, round(w * scale)), max(1, round(h * scale))
        small = cv2.resize(gray, (nw, nh), interpolation=cv2.INTER_LINEAR)
        x = np.zeros((1, 3, DH, DW), np.float32)
        data = small.astype(np.float32) / 255.0
        for i, (mean, std) in enumerate(zip((.485, .456, .406), (.229, .224, .225))):
            x[0, i, :nh, :nw] = (data - mean) / std
        score = self.det(x)[0][0, 0, :nh, :nw]
        contours, _ = cv2.findContours((score > .3).astype(np.uint8), cv2.RETR_EXTERNAL,
                                       cv2.CHAIN_APPROX_SIMPLE)
        boxes = []
        for contour in contours:
            x, y, dx, dy = cv2.boundingRect(contour)
            if dx < 3 or dy < 2 or score[y:y+dy, x:x+dx].mean() < .45:
                continue
            pad = .75 * dx * dy / (dx + dy)
            rect = [max(0, int((x-pad)/scale)), max(0, int((y-pad)/scale)),
                    min(w, int(np.ceil((x+dx+pad)/scale))), min(h, int(np.ceil((y+dy+pad)/scale)))]
            boxes.append(rect)
        return sorted(boxes, key=lambda r: ((r[1]+r[3]) // 16, r[0]))

    def line(self, gray):
        h, w = gray.shape
        # A width of 320 yields just 40 CTC timesteps. Never squeeze a
        # whole terminal row into that budget. Compile the wide graph lazily.
        target = round(w * RH / h)
        model, limit = self.rec, RW
        if target > RW:
            if self.wide is None:
                self.wide = self.compile_wide()
            model, limit = self.wide, WIDE
        width = max(1, min(limit, target))
        x = np.zeros((1, 3, RH, limit), np.float32)
        x[0, :, :, :width] = cv2.resize(gray, (width, RH)).astype(np.float32) / 127.5 - 1
        result = model(x)
        prev = 0
        chars, scores = [], []
        for i, score in zip(result[1].flat, result[0].flat):
            if i and i != prev:
                chars.append(self.chars[i])
                scores.append(float(score))
            prev = i
        return "".join(chars).strip(), min(1., sum(scores) / max(1, len(scores)))

    def read_line(self, gray):
        h, w = gray.shape
        # Expand only low-contrast lines. Leave near-flat capture noise and
        # normal text alone. Never infer characters from a Java dictionary.
        lo, hi, _, _ = cv2.minMaxLoc(gray)
        if 16 <= hi-lo < 96:
            gray = enhance_faint(gray)
        if w <= 32*h:
            return self.line(gray)
        # Prefer a column of background near a natural word boundary.
        mask = foreground(gray)
        ink = np.count_nonzero(mask, axis=0)
        chunks = []
        start = 0
        while w - start > 32*h:
            left, right = start + 14*h, start + 24*h
            gaps = runs(ink[left:right] == 0)
            if gaps:
                lo, hi = max(gaps, key=lambda pair: pair[1]-pair[0])
                cut, space = left + (hi+lo)//2, hi-lo >= h*.22
            else:
                cut, space = left + int(ink[left:right].argmin()), False
            chunks.append((*self.line(gray[:, start:cut]), space))
            start = cut
        chunks.append((*self.line(gray[:, start:]), False))
        total = sum(len(t) for t, _, _ in chunks)
        return ("".join(t + (" " if space else "") for t, _, space in chunks).strip(),
                sum(len(t)*c for t, c, _ in chunks) / max(1, total))


class TextPipeline:
    """Compose a model with an optional dense text reader at the worker boundary."""

    def __init__(self, model, block_reader=None):
        self.model = model
        self.block_reader = block_reader

    def recognize(self, gray, mode="sparse"):
        rects = None

        def lines(image):
            nonlocal rects
            if rects is None:
                rects = block_boxes(image)
            return rects

        if mode == "block" and self.block_reader:
            result = self.block_reader(gray, self.model.read_line, lines)
            if result is not None:
                return result
        rects = lines(gray) if mode == "block" else []
        if not rects:
            rects = self.model.boxes(gray)
        if not rects and gray.shape[0] <= 96:
            rects = lines(gray)
        result = []
        for rect in rects[:257]:
            x, y, right, bottom = rect
            text, confidence = self.model.read_line(gray[y:bottom, x:right])
            if text and confidence >= .35:
                result.append(dict(text=text, bounds=rect, confidence=confidence))
        return result


def create_engine(device):
    if __package__:
        from .console_ocr import read_console
    else:
        from console_ocr import read_console
    return TextPipeline(OCR(device), read_console)


def enhance_faint(gray):
    """Limit noise amplification on faint strokes without guessing glyphs."""
    pixels = gray.astype(np.float32)
    bg = np.median(pixels)
    delta = bg - pixels
    # A clean, flat background needs no smoothing.
    if np.median(np.abs(delta)) < 1:
        return cv2.normalize(gray, None, 20, 240, cv2.NORM_MINMAX)
    dark_ink = bg >= 128
    if not dark_ink:
        delta = -delta
    # Single outliers should not determine contrast. Remove a small noise
    # floor and preserve polarity for light-on-dark editors.
    contrast = np.percentile(delta, 99)
    if contrast < 12:
        return gray
    delta = cv2.GaussianBlur(delta, (3, 3), .5)
    ink = np.clip((delta/contrast - .10)/.90, 0, 1)
    return np.uint8(240 - 220*ink if dark_ink else 20 + 220*ink)


def runs(active):
    edges = np.flatnonzero(np.diff(np.pad(active.astype(np.int8), 1)))
    return [(int(a), int(b)) for a, b in edges.reshape(-1, 2)]


def foreground(gray, dense=False):
    # Relative contrast handles light and dark text blocks identically.
    bg = int(np.median(gray))
    delta = cv2.absdiff(gray, bg)
    level, _ = cv2.threshold(delta, 0, 255, cv2.THRESH_OTSU)
    threshold = max(12, level*.7)
    if dense:
        # A dark declaration can dominate Otsu's global threshold and
        # erase adjacent pale annotations. Limit it per row on flat backgrounds.
        if np.count_nonzero(delta <= 6) >= gray.size * .7:
            threshold = np.clip(delta.max(axis=1, keepdims=True)*.35, 12, threshold)
    return delta > threshold


def block_boxes(gray):
    """Project lines before detection downscaling for dense, single-column text."""
    h, w = gray.shape
    mask = foreground(gray, dense=True)
    # A lone closing brace may have just one foreground pixel per row.
    rows = mask.any(axis=1)
    rows[1:-1] |= rows[:-2] & rows[2:]
    spans = [(a, b) for a, b in runs(rows) if b-a >= 3 and np.count_nonzero(mask[a:b]) >= 5]
    rects = []
    for i, (top, bottom) in enumerate(spans):
        height = bottom-top
        if height > 64:
            return []
        cols = np.flatnonzero(mask[top:bottom].any(axis=0))
        pad = max(2, round(height*.3))
        above = (spans[i-1][1]+top)//2 if i else 0
        below = (bottom+spans[i+1][0])//2 if i+1 < len(spans) else h
        rects.append([max(0, int(cols[0])-pad), max(above, top-pad),
                      min(w, int(cols[-1])+1+pad), min(below, bottom+pad)])
    return rects


def main():
    source = sys.stdin.buffer
    engine = create_engine(DEVICE)
    for line in source:
        header = json.loads(line)
        w, h = header["width"], header["height"]
        if header["version"] != 1 or not (0 < w*h <= 4096*2304 and min(w, h) > 0):
            raise ValueError("invalid frame header")
        frame = np.frombuffer(source.read(w*h), dtype=np.uint8).reshape(h, w)
        print(json.dumps(engine.recognize(frame, header["mode"]), ensure_ascii=False, allow_nan=False), flush=True)
        del frame


if __name__ == "__main__":
    main()
