#!/usr/bin/env python3
"""Explicit, checksum-pinned downloads. No network access at inference time."""
import argparse
import hashlib
from pathlib import Path
import shutil
import tempfile
import urllib.request

ROOT = Path(__file__).resolve().parents[1] / ".cache/ocr"
BASE = "https://www.modelscope.cn/models/RapidAI/RapidOCR/resolve/v3.10.0/"
FILES = {
    "onnx/PP-OCRv5/det/ch_PP-OCRv5_det_mobile.onnx":
        "4d97c44a20d30a81aad087d6a396b08f786c4635742afc391f6621f5c6ae78ae",
    "onnx/PP-OCRv5/rec/ch_PP-OCRv5_rec_mobile.onnx":
        "5825fc7ebf84ae7a412be049820b4d86d77620f204a041697b0494669b1742c5",
    "paddle/PP-OCRv5/rec/ch_PP-OCRv5_rec_mobile/ppocrv5_dict.txt":
        "d1979e9f794c464c0d2e0b70a7fe14dd978e9dc644c0e71f14158cdf8342af1b",
}


def fetch(url, dest, digest):
    dest.parent.mkdir(parents=True, exist_ok=True)
    if dest.is_file() and hashlib.sha256(dest.read_bytes()).hexdigest() == digest:
        return
    with tempfile.TemporaryDirectory(dir=dest.parent) as tmp:
        path = Path(tmp) / "model"
        with urllib.request.urlopen(url, timeout=90) as source, path.open("wb") as out:
            shutil.copyfileobj(source, out)
        if hashlib.sha256(path.read_bytes()).hexdigest() != digest:
            raise ValueError(f"unexpected checksum for {dest.name}")
        path.replace(dest)


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("--tessdata", type=Path, help="system tessdata directory for a bilingual baseline")
    args = parser.parse_args()
    for name, digest in FILES.items():
        fetch(BASE+name, ROOT/Path(name).name, digest)
    if args.tessdata:
        fetch("https://raw.githubusercontent.com/tesseract-ocr/tessdata_fast/main/eng.traineddata",
              ROOT/"tessdata/eng.traineddata",
              "7d4322bd2a7749724879683fc3912cb542f19906c83bcc1a52132556427170b2")
        for name in ("chi_sim.traineddata", "configs"):
            dest = ROOT/"tessdata"/name
            if not dest.exists():
                dest.symlink_to((args.tessdata/name).resolve(strict=True))
    print("Verified OCR files in", ROOT)
