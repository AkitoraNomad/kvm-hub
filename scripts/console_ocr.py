"""OCR for the 8 by 16 raster font used by classic Windows consoles."""
from itertools import product

import cv2
import numpy as np

# Foreground counts by row (16) and column (8) of individual, manually
# identified ASCII glyphs. No words, line positions or console contents.
# The alphabet is partial. An unseen signature must go to the recognizer.
_PROFILES = {
    '"': "022220000000000001211210",
    '#': "000222622262220002852850",
    "'": "021110000000000002300000",
    '(': "011111111111111000064220",
    ')': "011111111111111002246000",
    '+': "000001117111000001117111",
    ',': "000000000000211102300000",
    '-': "000000006000000001111110",
    '.': "000000000000220002200000",
    '/': "001111111111111002232310",
    '0': "000222222222220007222270",
    '1': "00013111111115000022b110",
    '2': "000422211111260005333360",
    '3': "000422112112240004233460",
    '4': "000122222271150002334b22",
    '5': "000611142112230008333340",
    '6': "000221143222230007333350",
    '7': "000621111111110002163320",
    '8': "000422222222240006433460",
    '9': "000322223411220005333370",
    ':': "000000220000220000044000",
    ';': "000000010000011100040000",
    '<': "000111111111110001222220",
    '=': "000000600600000002222220",
    '>': "000111111111110002222210",
    'A': "000112222422260014544431",
    'C': "000522111112230054222240",
    'D': "00052222222225002b222270",
    'E': "00062224221226002b337230",
    'F': "00062224221113002b326110",
    'H': "00062222622226002b3113b2",
    'I': "0005111111111500022b2200",
    'L': "00031111111127002b211120",
    'M': "00064444433335002b656b20",
    'N': "00053333333334002b3233b1",
    'O': "000322222222230072222270",
    'P': "00062222511113002b322240",
    'R': "00062225222225002b324451",
    'S': "000522112112250006333360",
    'T': "0007311111111300212b2120",
    'U': "00062222222224001a2112a1",
    'X': "000622222222260024633642",
    '[': "0411111111111140000e2220",
    '\\': "001111111111111101332320",
    ']': "04111111111111400222e000",
    '_': "000000000000000811111111",
    'a': "000000032232340003333610",
    'b': "00002113322233001a222230",
    'c': "000000032111230003222220",
    'd': "0000211522223500052223a1",
    'e': "000000042261240005333340",
    'f': "000022151111150002293310",
    'g': "000000052231422405444530",
    'h': "00002114322226002a211261",
    'i': "000220031111150002491100",
    'j': "000220031111112402124a00",
    'k': "00002114223226002a224320",
    'l': "0001311111111500022b1100",
    'm': "000000073333360027217216",
    'n': "000000053222260027211261",
    'o': "000000042222240005222250",
    'p': "000000043222331329322230",
    'q': "000000033222331303222391",
    'r': "000000063111150022722120",
    's': "000000052141250004333340",
    't': "000001151111220001182210",
    'u': "000000042222350016111271",
    'v': "000000062222110013323310",
    'w': "000000063343220024234332",
    'x': "000000052222250002444420",
    'y': "000000062222211213442321",
    '{': "021111111111112000001b22",
    '|': "11111111111111110000g000",
    '}': "021111111111112022b10000",
}
_DIGITS = "0123456789abcdefg"
_LOOKUP = {bytes(_DIGITS.index(c) for c in code): ch for ch, code in _PROFILES.items()}


def _letters(cells):
    """Index only occupied cells. Keep unrecognized ink distinct from space."""
    occupied = cells.sum(axis=(2, 3), dtype=np.uint16) >= 2
    coords = np.argwhere(occupied)
    letters = np.full(occupied.shape, " ", dtype="<U1")
    ink = cells[occupied]
    features = np.concatenate((ink.sum(axis=2, dtype=np.uint8),
                               ink.sum(axis=1, dtype=np.uint8)), axis=1)
    for (y, x), profile, glyph in zip(coords, features, ink):
        value = _LOOKUP.get(profile.tobytes())
        # The right serif of m protrudes a pixel into the next cell.
        if value is None and x and letters[y, x-1] == "m" and glyph[13, 0]:
            profile[13] -= 1
            profile[16] -= 1
            value = _LOOKUP.get(profile.tobytes())
        letters[y, x] = value or "�"
    return letters


def _align(mask):
    """Quiet seams predict the grid origin. Verify it against actual glyphs."""
    h, w = mask.shape
    row = np.bincount(np.arange(h) % 16, weights=np.sqrt(mask.sum(axis=1)), minlength=16)
    col = np.bincount(np.arange(w) % 8, weights=mask.sum(axis=0), minlength=8)
    # Short strings (especially numbers) have several equally quiet seams.
    # Limit candidate grids for large, non-terminal selections.
    small = h*w <= 65536
    xs = np.argsort(col + np.roll(col, 1))[:3 if small else 1]
    ys = np.argsort(row)[:8 if small else 3]
    for x, y in product(xs.tolist(), ys.tolist()):
        # Allow a crop to start in the top margin of its first row.
        if y > 12:
            y -= 16
        top, left = max(0, -y), (8-x) % 8
        padded = np.pad(mask[max(0, y):], ((top, (y-h) % 16), (left, (x-w) % 8)))
        cells = padded.reshape(padded.shape[0]//16, 16, -1, 8).transpose(0, 2, 1, 3)
        letters = _letters(cells)
        matched = (letters != " ") & (letters != "�")
        n = np.count_nonzero(matched)
        if n < 4 or n < np.count_nonzero(letters != " ")*.40:
            continue
        unique = set(letters[matched])
        if len(unique) >= 3 or all(c.isdigit() for c in unique):
            return -left, y, letters
    return None


def _clear_pointer(mask):
    # A white arrow straddling two rows is easily mistaken for text.
    # Only remove an isolated, solid, triangular head with a narrow stem.
    _, labels, boxes, _ = cv2.connectedComponentsWithStats(mask, connectivity=8)
    for i in np.flatnonzero((boxes[:, 2] == 10) & (boxes[:, 3] == 16)):
        if not i:
            continue
        x, y, w, h, _ = boxes[i]
        obj = labels[y:y+h, x:x+w] == i
        if (np.array_equal(obj[:10], np.tri(10, dtype=bool))
                and obj[10:].sum(axis=1).tolist() == [6, 5, 4, 3, 2, 2]):
            mask[y:y+h, x:x+w][obj] = 0


def _decode(row, letters, offset, read_line):
    # Preserve spacing from the grid. Unknown spans may contain CJK or
    # unsupported ASCII. OCR them without passing neighboring punctuation.
    out = []
    # An exact projection match is evidence, not a calibrated probability.
    quality = .95
    start = 0
    while start < len(letters):
        if letters[start] != "�":
            out.append(letters[start])
            start += 1
            continue
        end = start+1
        while end < len(letters) and letters[end] == "�":
            end += 1
        patch = row[:, max(0, offset+8*start):offset+8*end]
        text, score = read_line(cv2.copyMakeBorder(patch, 1, 1, 3, 3, cv2.BORDER_CONSTANT))
        out.append(text or "�")
        quality = min(quality, score)
        start = end
    return "".join(out), quality


def read_raster(gray, read_line):
    """Return None for ordinary text so the usual block path stays intact."""
    h, w = gray.shape
    if h < 13 or w < 32:
        return None
    bg = int(np.median(gray))
    if 48 < bg < 207:
        return None
    mask = (cv2.absdiff(gray, bg) > 110).astype(np.uint8)
    count = np.count_nonzero(mask)
    if count < 24 or count > mask.size*.25:
        return None
    # Exclude a continuous scroll bar when the whole desktop is selected.
    if h >= 64:
        bar = mask.sum(axis=0) > h*.90
        edges = np.flatnonzero(np.diff(np.pad(bar.astype(np.int8), 1)))
        for a, b in edges.reshape(-1, 2):
            if b-a >= 6 and (a <= 8 or w-b <= 8):
                mask[:, a:b] = 0
    _clear_pointer(mask)
    grid = _align(mask)
    if grid is None:
        return None
    x0, y0, letters = grid
    # Non-console UI (including title and task bars) may share this ROI.
    # Include unfamiliar output between recognized rows, even if entirely CJK.
    occupied = letters != " "
    known = occupied & (letters != "�")
    anchors = np.flatnonzero((known.sum(axis=1) >= 1) &
                             (known.sum(axis=1)*5 >= occupied.sum(axis=1)))
    if not len(anchors):
        return None
    # Keep adjacent rows made up entirely of unfamiliar glyphs (e.g. CJK).
    # Stop at empty rows, partial rows or a different window background.
    first, last = int(anchors[0]), int(anchors[-1])

    def adjacent(i):
        top = y0+i*16
        return (0 <= i < len(letters) and 0 <= top <= h-16 and occupied[i].any()
                and abs(int(np.median(gray[top:top+16]))-bg) <= 24)

    while adjacent(first-1):
        first -= 1
    while adjacent(last+1):
        last += 1
    selected = letters[first:min(last+1, first+257)]
    # Many isolated misses on a degraded capture could turn into thousands
    # of model invocations. Prefer the normal line reader in that case.
    unknown = selected == "�"
    if np.count_nonzero(unknown[:, 0]) + np.count_nonzero(unknown[:, 1:] & ~unknown[:, :-1]) > 257:
        return None
    origin = int(np.flatnonzero(occupied[first:last+1].any(axis=0))[0])
    results = []
    for index, row in enumerate(selected, first):
        cols = np.flatnonzero(row != " ")
        if not len(cols):
            continue
        start, end = int(cols[0]), int(cols[-1]+1)
        lo, hi = max(0, y0+index*16), min(h, y0+index*16+16)
        if hi-lo < 12:
            continue
        left, right = max(0, x0+8*start), min(w, x0+8*end)
        part = row[start:end].tolist()
        clean = mask[lo:hi, left:right]*255
        text, score = _decode(clean, part, x0+8*start-left, read_line)
        if text and text != "�":
            text = " "*max(0, start-origin) + text
            results.append(dict(text=text, bounds=[left, lo, right, hi], confidence=score))
    return results or None
