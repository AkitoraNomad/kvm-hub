#!/usr/bin/env python3
"""Synthetic luma stress test for thin annotation prefixes, no live video."""
import argparse
from pathlib import Path
import tempfile

import cv2
import numpy as np

from bench_region import MONO, draw, normalize, distance
from mcp_smoke import Client

LABELS = ["@Service", "@RequiredArgsConstructor", "@Slf4j", "@Override",
          "@Transactional", "@Autowired", "@Nullable", "@Component",
          "getService", "BTree", "public class OrderService {"]


def fixtures(tmp):
    # A deterministic approximation of resampling/blur and noise. This
    # does not implement ClearType or reproduce a specific capture device.
    rng = np.random.default_rng(314)
    for font in (MONO, "/usr/share/fonts/TTF/Hack-Regular.ttf"):
        for size in (9, 10, 11, 12):
            path = Path(tmp)/f"{Path(font).stem}-{size}.png"
            draw(path, font, size, size+6, False, LABELS, "#e8e1bd")
            gray = cv2.imread(str(path), cv2.IMREAD_GRAYSCALE)
            gray = cv2.GaussianBlur(gray, (3, 3), .65, sigmaY=.48)
            gray = 16 + gray.astype(np.float32)*219/255 + rng.normal(0, 1.6, gray.shape)
            cv2.imwrite(str(path), np.clip(gray.round(), 0, 255).astype(np.uint8))
            yield path, size


def main(args):
    count = exact = hits = errors = total = false_prefix = 0
    ref = normalize("".join(LABELS))
    with tempfile.TemporaryDirectory() as tmp:
        for path, size in fixtures(tmp):
            client = Client([args.binary, "-image", str(path), "-ocr-worker", args.worker])
            try:
                text = client.tool("kvm_read", mode="block", centers=True)["structuredContent"].get("text", "")
            finally:
                client.close()
            # Match by vertical center. Missing/extra lines must not shift the
            # reference labels, or turn an extra @ on a control into a hit.
            lines = [""] * len(LABELS)
            for row in text.splitlines():
                center, _, line = row.split(" ", 2)
                y = int(center.split(",")[1])
                i = round((y - (size/2 + 5)) / (size+6))
                if 0 <= i < len(lines):
                    lines[i] += normalize(line)
            if args.verbose:
                print(path.stem, lines)
            for label, line in zip(LABELS, lines):
                if label.startswith("@"):
                    count += 1
                    hits += line.startswith("@")
                    exact += line == label
                else:
                    false_prefix += line.startswith("@")
            errors += distance(ref, "".join(lines))
            total += len(ref)
    print(f"@ prefixes {hits}/{count}, exact {exact}/{count}, false prefixes {false_prefix}, "
          f"CER {errors}/{total} ({errors/total:.1%})")
    if args.max_cer is not None and errors/total > args.max_cer:
        raise SystemExit("character error rate exceeds threshold")


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("--binary", default="./bin/kvm-mcp")
    parser.add_argument("--worker", default="./scripts/ppocr_worker.py")
    parser.add_argument("--max-cer", type=float, help="fail above this error fraction, e.g. 0.06")
    parser.add_argument("-v", "--verbose", action="store_true")
    main(parser.parse_args())
