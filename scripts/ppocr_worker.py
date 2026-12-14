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

MODELS = Path(os.getenv("KVM_OCR_MODELS", Path(__file__).resolve().parents[1] / ".cache/ocr"))
DEVICE = os.getenv("KVM_OCR_DEVICE", "CPU")
DH, DW = 544, 960
RH, RW = 48, 320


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
        width = max(1, min(RW, round(w * RH / h)))
        x = np.zeros((1, 3, RH, RW), np.float32)
        x[0, :, :, :width] = cv2.resize(gray, (width, RH)).astype(np.float32) / 127.5 - 1
        result = self.rec(x)
        prev = 0
        chars, scores = [], []
        for i, score in zip(result[1].flat, result[0].flat):
            if i and i != prev:
                chars.append(self.chars[i])
                scores.append(float(score))
            prev = i
        return "".join(chars).strip(), min(1., sum(scores) / max(1, len(scores)))

    def recognize(self, gray):
        result = []
        for rect in self.boxes(gray)[:257]:
            x, y, right, bottom = rect
            text, confidence = self.line(gray[y:bottom, x:right])
            if text and confidence >= .35:
                result.append(dict(text=text, bounds=rect, confidence=confidence))
        return result


def main():
    source = sys.stdin.buffer
    engine = OCR(DEVICE)
    for line in source:
        header = json.loads(line)
        w, h = header["width"], header["height"]
        if header["version"] != 1 or not (0 < w*h <= 4096*2304 and min(w, h) > 0):
            raise ValueError("invalid frame header")
        frame = np.frombuffer(source.read(w*h), dtype=np.uint8).reshape(h, w)
        print(json.dumps(engine.recognize(frame), ensure_ascii=False, allow_nan=False), flush=True)
        del frame


if __name__ == "__main__":
    main()
