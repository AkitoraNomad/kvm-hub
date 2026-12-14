#!/usr/bin/env python3
"""Measure OCR errors on synthetic downscaled desktop text. No capture device."""
import argparse
from pathlib import Path
import subprocess
import tempfile
import unicodedata

from mcp_smoke import Client

CJK = "/usr/share/fonts/noto-cjk/NotoSansCJK-Regular.ttc"
MONO = "/usr/share/fonts/noto/NotoSansMono-Regular.ttf"
CASES = [
    ("menu", CJK, 10, 17, True, [
        "项目设置", "打开最近的文件", "编辑运行配置", "检查更新"]),
    ("mixed", CJK, 11, 18, False, [
        "设备连接正常，当前视频采集分辨率为 1920×1080，画面刷新率为 60 FPS。",
        "请选择要识别的屏幕区域，然后点击右上角的复制按钮。",
        "在 IntelliJ IDEA 中打开项目，检查编译结果并保存修改。"]),
    ("terminal", MONO, 10, 15, True, [
        "func main() { fmt.Println(\"Hello, world!\") }",
        "config.Video.Width = 1920",
        "go test -race -count=1 ./internal/vision ./internal/ocr",
        "ERROR: device /dev/video0 is unavailable (code 107)"]),
    ("long", CJK, 13, 21, True, [
        "区域识别应当保留完整的文字内容，不能因为窗口较宽就把整段长句压缩到非常窄的识别输入中。",
        "The quick brown fox jumps over the lazy dog. The second sentence contains 0123456789."]),
    ("tiny", CJK, 8, 13, True, [
        "文件管理器", "配置网络连接", "正在查找可用的设备", "显示与亮度"]),
]


def draw(path, font, size, step, dark, labels, faint=None):
    bg, fg = ("#1e2026", "#cbd2dc") if dark else ("#fcfcfd", "#25292e")
    cmd = ["magick", "-size", f"1600x{2*(step*len(labels)+12)}", "xc:"+bg,
           "-font", font, "-pointsize", str(size*2), "-fill", fg]
    for i, label in enumerate(labels):
        color = faint if faint and not label.startswith("public ") else fg
        cmd += ["-fill", color, "-annotate", f"+16+{2*(size+5+step*i)}", label]
    subprocess.run(cmd+["-filter", "box", "-resize", "50%", "-depth", "8", str(path)], check=True)


def normalize(s):
    return "".join(unicodedata.normalize("NFKC", s).split())


def distance(a, b):
    prev = list(range(len(b)+1))
    for i, x in enumerate(a, 1):
        row = [i]
        for j, y in enumerate(b, 1):
            row.append(min(row[-1]+1, prev[j]+1, prev[j-1]+int(x != y)))
        prev = row
    return prev[-1]


def code_cases():
    for dark in (False, True):
        theme = "dark" if dark else "light"
        yield theme+"-code", MONO, 12, 18, dark, [
            "@Override", "public class ConfirmFlowServiceImpl {",
            "    private final List<Item> items;", "    int lineIndex = 1;", "}"]
        for label in ("ConfirmFlowServiceImpl", "@Autowired", "List<Item> id1"):
            yield theme+"-edge", MONO, 12, 18, dark, [label]


def contrast_cases():
    for dark, color in [(False, "#e8e1bd"), (True, "#454534")]:
        for size in (10, 12, 14):
            name = ("dark" if dark else "light") + f"-{size}"
            yield name, MONO, size, size+6, dark, [
                "@Service", "@Transactional", "public class CommandManager {",
                "@Autowired", "MinimumCount", "CommonName", "CommandManager",
                "@Component", "PaymentAmount", "AnnotationMapping"], color


def run(args):
    total = errors = 0
    annotations = identifiers = exact = examples = prefixes = 0
    cases = contrast_cases() if args.contrast else code_cases() if args.code else CASES
    with tempfile.TemporaryDirectory() as tmp:
        img = Path(tmp)/"fixture.png"
        for name, font, size, step, dark, labels, *colors in cases:
            draw(img, font, size, step, dark, labels, *colors)
            if name.endswith("-edge"):
                subprocess.run(["magick", str(img), "-trim", "+repage", str(img)], check=True)
            cmd = [args.binary, "-image", str(img)]
            if args.worker:
                cmd.extend(["-ocr-worker", args.worker])
            if args.lang:
                cmd.extend(["-ocr", args.lang])
            c = Client(cmd)
            try:
                o = c.tool("kvm_read", mode="block" if args.block else "")["structuredContent"]
                ref, got = normalize("".join(labels)), normalize(o.get("text", ""))
                d = distance(ref, got)
                total += len(ref)
                errors += d
                if args.contrast:
                    lines = [normalize(line) for line in o.get("text", "").splitlines()]
                    prefixes += sum(line.startswith("@") for line in lines)
                    for label in labels:
                        if label.startswith("@"):
                            annotations += 1
                            exact += label in lines
                        elif not label.startswith("public "):
                            examples += 1
                            identifiers += label in lines
                print(name, f"{d}/{len(ref)}", repr(o.get("text", "")) if args.verbose else "")
            finally:
                c.close()
    print(f"CER: {errors}/{total} ({errors/total:.1%})")
    if args.contrast:
        print(f"@ prefixes: {prefixes}/{annotations}, exact annotations: {exact}/{annotations}, "
              f"identifiers: {identifiers}/{examples}")
    if args.max_cer is not None and errors/total > args.max_cer:
        raise SystemExit("character error rate exceeds threshold")


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("--binary", default="./bin/kvm-mcp")
    parser.add_argument("--worker")
    parser.add_argument("--lang")
    suite = parser.add_mutually_exclusive_group()
    suite.add_argument("--code", action="store_true", help="light/dark code and tightly cropped identifiers")
    suite.add_argument("--contrast", action="store_true", help="pale annotations and ambiguous identifiers")
    parser.add_argument("--block", action="store_true")
    parser.add_argument("--max-cer", type=float, help="fail above this error fraction, e.g. 0.05")
    parser.add_argument("-v", "--verbose", action="store_true")
    run(parser.parse_args())
