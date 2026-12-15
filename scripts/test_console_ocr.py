"""Offline raster OCR tests. No model, screen access or production data."""
import unittest

import numpy as np

if __package__:
    from .console_ocr import read_raster
else:
    from console_ocr import read_raster


# A few test glyphs as rows of pixels. Vary the sequence, position and contrast.
GLYPHS = {
    " ": "00"*16,
    "0": "00000018244242424242424224180000",
    "1": "000000083808080808080808083e0000",
    "l": "000000107010101010101010107c0000",
    "I": "0000007c1010101010101010107c0000",
    "O": "00000038448282828282828244380000",
    ":": "00000000000018180000000018180000",
    ";": "00000000000000100000000000101010",
    "m": "00000000000000fe4949494949ed0000",
    "(": "00020408081010101010100808040200",
    ")": "00402010100808080808081010204000",
    "?": "00ff"*8,  # deliberately unknown
}


def raster(*lines):
    width = max(map(len, lines))
    data = bytes.fromhex("".join(GLYPHS[c] for line in lines for c in line.ljust(width)))
    tiles = np.unpackbits(np.frombuffer(data, np.uint8)).reshape(len(lines), width, 16, 8)
    return tiles.transpose(0, 2, 1, 3).reshape(-1, width*8)*255


class ConsoleTests(unittest.TestCase):
    def test_offsets_and_contrast(self):
        lines = ["1: 0O l1I;", "   m();", "100101"]
        img = raster(*lines)
        img[16+13, 32] = 255  # m overhang
        for x in range(8):
            for y in range(16):
                g = np.pad(img, ((y, 16-y), (x, 8-x)))
                g = np.where(g, 230, 16).astype(np.uint8)
                g[::5, 1::3] += 18
                if x % 2:
                    g = 255-g
                data = read_raster(g, self.fail)
                self.assertIsNotNone(data, (x, y))
                self.assertEqual([r["text"] for r in data], lines)
                self.assertEqual(data[1]["bounds"], [x+24, y+16, x+56, y+32])

    def test_unknown_spans(self):
        calls = []

        def recognize(patch):
            calls.append(patch.shape)
            return "汉", .75

        data = read_raster(raster("0O1l:??;", "??", "100101"), recognize)
        self.assertEqual([r["text"] for r in data], ["0O1l:汉;", "汉", "100101"])
        self.assertEqual(calls, [(18, 22), (18, 22)])
        self.assertEqual(data[0]["confidence"], .75)

    def test_unknown_edges_and_title(self):
        img = raster("??", "0O1l:;", "100101", "??")
        img = np.pad(img, ((16, 0), (0, 48)))
        img[:16] = 90
        img[3:12, 4:8] = 255
        data = read_raster(img, lambda patch: ("汉", .8))
        self.assertEqual([r["text"] for r in data], ["汉", "0O1l:;", "100101", "汉"])

    def test_worker_limits(self):
        self.assertIsNone(read_raster(raster(*["0O1lI?"*12]*24), self.fail))
        self.assertEqual(len(read_raster(raster(*["0O1lI"]*265), self.fail)), 257)

    def test_pointer_and_scrollbar(self):
        lines = ["0O1lI", "100101", "1: m();", "lI: 0O"]
        img = np.pad(raster(*lines), ((0, 0), (0, 96)))
        img[:, -16:] = 255
        for i, width in enumerate([*range(1, 11), 6, 5, 4, 3, 2, 2]):
            left = 80 + max(0, i-10)
            img[i+7, left:left+width] = 255
        self.assertEqual([r["text"] for r in read_raster(img, self.fail)], lines)

    def test_reject_other_content(self):
        for image in (raster("????"), raster(":::::"), raster("1:??????"), raster("   "),
                      np.zeros((80, 400), np.uint8), np.eye(128, dtype=np.uint8)*255):
            self.assertIsNone(read_raster(image, self.fail))


if __name__ == "__main__":
    unittest.main()
