#!/usr/bin/env python3
"""Exercise the read-only Java tools over stdio on a generated fixture."""
import argparse
import json
from pathlib import Path
import tempfile

from bench_region import draw, MONO
from mcp_smoke import Client

LINES = [
    "package demo;",
    "import java.util.List;",
    "import demo.BookStore;",
    "public class BookService {",
    "    private final BookStore store;",
    "    public List<Book> findBooks(String author) {",
    "        String key = author.trim();",
    "        if (key.isEmpty()) {",
    "            return List.of();",
    "        }",
    "        return store.findByAuthor(key);",
    "    }",
    "    public int countBooks(String author) {",
    "        List<Book> books = findBooks(author);",
    "        int count = 0;",
    "        for (Book book : books) {",
    "            if (book.isAvailable()) {",
    "                count++;",
    "            }",
    "        }",
    "        return count;",
    "    }",
    "}",
]


def benchmark(client, encoding):
    def read(tool, **kwargs):
        out = client.tool(tool, **kwargs)["structuredContent"]
        data = json.dumps(out, ensure_ascii=False, separators=(",", ":"))
        print(tool, kwargs.get("section", ""), len(data.encode()), "bytes",
              f"{len(encoding.encode(data))} tokens" if encoding else "")
        return out

    raw = read("kvm_read", mode="block")
    outline = read("kvm_code")
    methods = read("kvm_code", section="methods")
    deps = read("kvm_code", section="dependencies")
    print(outline)
    assert outline.get("types") == ["public class BookService"], raw
    assert "types" not in methods and len(methods.get("methods", [])) == 2, raw
    assert len(deps.get("imports", [])) == 2 and len(deps.get("fields", [])) == 1, raw
    existing = read("kvm_wait_symbol", kind="type", name="BookService", after_frame_id=deps["frame_id"])
    assert existing == {"status": "already_visible"}
    match = read("kvm_wait_symbol", kind="method", name="findBooks")
    assert match["status"] == "visible" and "findBooks(" in match["evidence"]
    missing = read("kvm_wait_symbol", kind="type", name="BookStore", timeout_ms=300)
    assert missing == {"status": "timed_out"}, missing


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("--binary", default="./bin/kvm-mcp")
    parser.add_argument("--worker", default="./scripts/ppocr_worker.py")
    parser.add_argument("--tokens", action="store_true", help="optional tiktoken, o200k_base")
    args = parser.parse_args()
    encoding = None
    if args.tokens:
        import tiktoken
        encoding = tiktoken.get_encoding("o200k_base")
    with tempfile.TemporaryDirectory() as tmp:
        img = Path(tmp)/"editor.png"
        draw(img, MONO, 14, 21, False, LINES)
        client = Client([args.binary, "-image", str(img), "-ocr-worker", args.worker])
        try:
            benchmark(client, encoding)
        finally:
            client.close()
