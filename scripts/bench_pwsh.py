#!/usr/bin/env python3
"""Compare dense OCR on synthetic PowerShell output. No HID or screen access."""
import argparse
from pathlib import Path
import subprocess

import cv2
import numpy as np

from bench_region import MONO, distance, normalize
from ppocr_worker import DEVICE, create_engine

LABELS = [
    r'PS C:\Users\demo> git --no-pager -c color.ui=never status --short',
    r' M src\main\java\org\demo\ConfigOfficeInfoService.java',
    r'Get-ChildItem .\src -File | Select-Object Name,Length',
    r'$p = "D:\Work\a-b_02\src"; Get-Content "$p\test.json" -Encoding UTF8',
    '  18: function Test-Output([string]$Name) { return $Name.ToLower() }',
    'a390c22  2026-10-23  fix(core): handle empty list [#224]',
    'Write-Host ("778"+"899")',
    '    + CategoryInfo          : ObjectNotFound: (abc:String) [], CommandNotFoundException',
    'if ($x -ne $null) { $x | Where-Object { $_.Id -eq 1024 } }',
    '778899',
    r'PS C:\Dev\demo>',
]


def fixture(font, width, step):
    h, w = step*len(LABELS)+8, width*100+15
    cmd = ['magick', '-size', f'{2*w}x{2*h}', 'xc:black', '-font', font,
           '-pointsize', str(round(2*width/.602)), '-fill', 'white']
    for i, row in enumerate(LABELS):
        cmd += ['-annotate', f'+12+{2*step*(i+1)}', row.replace('\\', '\\\\')]
    pixels = subprocess.check_output(cmd+['-depth', '8', 'png:-'])
    gray = cv2.imdecode(np.frombuffer(pixels, np.uint8), cv2.IMREAD_GRAYSCALE)
    gray = cv2.resize(gray, (w, h), interpolation=cv2.INTER_AREA)
    gray = cv2.GaussianBlur(gray, (3, 3), .48)
    noise = np.random.default_rng(314).normal(0, 1.5, gray.shape)
    return np.uint8(np.clip(16 + gray.astype(np.float32)*.85 + noise, 0, 255))


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--max-cer", type=float, help="fail above this whitespace-inclusive CER")
    parser.add_argument("--interpolate", action="store_true", help="simulate loss of odd-column detail")
    args = parser.parse_args()
    engine = create_engine(DEVICE)
    ref = "\n".join(LABELS)
    errors = compact = hits = total = 0
    for font in ('/usr/share/fonts/TTF/Hack-Regular.ttf',
                 '/usr/share/fonts/liberation/LiberationMono-Regular.ttf', MONO):
        for width, step in ((6, 13), (7, 14), (8, 16)):
            img = fixture(font, width, step)
            if args.interpolate:
                img[:, 1:-1:2] = cv2.addWeighted(img[:, :-2:2], .5, img[:, 2::2], .5, 0)
            text = "\n".join(r["text"] for r in engine.recognize(img, "block"))
            n = distance(ref, text)
            errors += n
            compact += distance(normalize(ref), normalize(text))
            hits += "778899" in text.splitlines()
            total += 1
            print(Path(font).stem, width, "lines", len(text.splitlines()), "errors", n)
    cer = errors / (total*len(ref))
    print(f"CER {errors}/{total*len(ref)} ({cer:.2%}), "
          f"normalized {compact}/{total*len(normalize(ref))}, standalone markers {hits}/{total}")
    if args.max_cer is not None and cer > args.max_cer:
        raise SystemExit("character error rate exceeds threshold")


if __name__ == "__main__":
    main()
