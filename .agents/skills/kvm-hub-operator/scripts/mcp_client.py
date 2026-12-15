#!/usr/bin/env python3
"""Persistent stdio MCP client helper for kvm-hub (`kvm-mcp -connect`).

Keeps one connection open across multiple observations/actions so the server's
OCR cache, layout cache, and diff baselines remain warm. Includes layout-aware
preflight and IME guarding, command chunking (>192 keystrokes), pure-digit
completion-sentinel waiting, and window-scoped or narrow-band OCR reading.
"""
import base64
import json
import os
from pathlib import Path
import select
import shlex
import shutil
import subprocess
import sys
import time


REPO_ROOT = Path(__file__).resolve().parents[4]
DEFAULT_TITLE_ROI = [0, 0, 500, 30]
DEFAULT_IME_ROI = [1640, 1035, 1800, 1080]
DEFAULT_READ_BANDS = [[0, 26, 850, 500], [0, 500, 850, 980]]
SENTINEL_BASE = 2222


def resolve_default_bin():
    env_bin = os.environ.get("KVM_MCP_BIN")
    if env_bin:
        return env_bin
    local_bin = REPO_ROOT / "bin" / "kvm-mcp"
    if local_bin.exists():
        return str(local_bin)
    return shutil.which("kvm-mcp") or str(local_bin)


def _ime_roi_from(status, desktop=None):
    """Derive a taskbar IME ROI from desktop.taskbar or video resolution."""
    if desktop and isinstance(desktop.get("taskbar"), dict):
        pos = desktop["taskbar"].get("position")
        if isinstance(pos, list) and len(pos) == 4:
            x0, y0, x1, y1 = pos
            return [max(x0, x1 - 280), y0, max(x0 + 1, x1 - 120), y1]
    video = status.get("video") if isinstance(status, dict) else None
    if isinstance(video, dict) and video.get("width") and video.get("height"):
        w, h = int(video["width"]), int(video["height"])
        return [max(0, w - 280), max(0, h - 45), max(1, w - 120), h]
    return list(DEFAULT_IME_ROI)


def _union_roi(boxes):
    return [
        min(b[0] for b in boxes),
        min(b[1] for b in boxes),
        max(b[2] for b in boxes),
        max(b[3] for b in boxes),
    ]


class KvmMCPClient:
    def __init__(self, command=None, timeout=60):
        if command is None:
            extra = shlex.split(os.environ.get("KVM_MCP_ARGS", "-connect"))
            command = [resolve_default_bin(), *extra]
        self.command = command
        self.timeout = timeout
        self.proc = subprocess.Popen(
            self.command,
            stdin=subprocess.PIPE,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
        )
        self.seq = 0
        self._cmd_idx = 0
        self.call(
            "initialize",
            {
                "protocolVersion": "2025-11-25",
                "capabilities": {},
                "clientInfo": {"name": "kvm-hub-operator", "version": "1.2"},
            },
        )
        self.call("notifications/initialized", {}, notification=True)

    def _drain_stderr(self, limit=4096):
        """Read currently buffered stderr without blocking on a live process."""
        if not self.proc.stderr:
            return ""
        fd = self.proc.stderr.fileno()
        chunks = []
        remaining = limit
        while remaining > 0 and select.select([fd], [], [], 0)[0]:
            data = os.read(fd, min(1024, remaining))
            if not data:
                break
            chunks.append(data)
            remaining -= len(data)
        return b"".join(chunks).decode("utf-8", errors="replace").strip()

    def call(self, method, params, notification=False, timeout=None):
        self.seq += 1
        req = {"jsonrpc": "2.0", "method": method, "params": params}
        if not notification:
            req["id"] = self.seq
        self.proc.stdin.write(json.dumps(req).encode("utf-8") + b"\n")
        self.proc.stdin.flush()
        if notification:
            return None
        wait = self.timeout if timeout is None else timeout
        deadline = time.monotonic() + wait
        while True:
            rem = max(0.0, deadline - time.monotonic())
            if not select.select([self.proc.stdout], [], [], rem)[0]:
                err = self._drain_stderr()
                raise TimeoutError(f"{method} timed out after {wait}s. stderr: {err}")
            line = self.proc.stdout.readline()
            if not line:
                err = self._drain_stderr()
                raise RuntimeError(f"MCP server disconnected. stderr: {err}")
            msg = json.loads(line)
            if msg.get("id") != self.seq:
                continue
            if "error" in msg:
                raise RuntimeError(f"RPC error: {msg['error']}")
            return msg["result"]

    def tool(self, tool_name, arguments=None, timeout=None):
        res = self.call(
            "tools/call",
            {"name": tool_name, "arguments": arguments or {}},
            timeout=timeout,
        )
        if res.get("isError"):
            text = ""
            if res.get("content"):
                text = res["content"][0].get("text", "")
            raise RuntimeError(f"{tool_name} failed: {text or res}")
        return res.get("structuredContent", res)

    def desktop(self, force=False):
        args = {"force": True} if force else {}
        return self.tool("kvm_desktop", args)

    @staticmethod
    def find_window(desktop, hints=("powershell", "pwsh", "terminal", "cmd")):
        """Find a matching visible window from kvm_desktop output, preferring active."""
        windows = desktop.get("windows") or []
        scored = []
        for w in windows:
            hay = f"{w.get('app', '')} {w.get('windowName', '')}".lower()
            if any(h in hay for h in hints):
                scored.append((0 if w.get("active") else 1, w.get("index") if w.get("index") is not None else 99, w))
        if not scored:
            return None
        scored.sort(key=lambda item: (item[0], item[1]))
        return scored[0][2]

    def with_retry(self, observe_fn, action_fn, retries=5, delay=0.2):
        """Re-observe and retry when transient caret/highlight invalidates frame_id."""
        for attempt in range(retries):
            obs = observe_fn()
            fid = obs["frame_id"]
            try:
                return fid, action_fn(fid)
            except RuntimeError as e:
                msg = str(e)
                if "delivery uncertain" in msg or "duplicate or out-of-order" in msg:
                    raise
                if ("observe again" in msg or "rate limited" in msg or "busy" in msg) and attempt < retries - 1:
                    time.sleep(delay)
                    continue
                raise

    def preflight(self, ime_roi=None):
        """Inspect kvm_status, kvm_desktop layout, and taskbar IME state."""
        status = self.tool("kvm_status")
        layout = None
        layout_err = None
        try:
            layout = self.desktop()
        except RuntimeError as e:
            layout_err = str(e)
        resolved_ime_roi = ime_roi or _ime_roi_from(status, layout)
        ime_res = self.tool("kvm_read", {"roi": resolved_ime_roi, "limit": 10})
        ime_text = " ".join(ime_res.get("text", "").split())
        is_chinese = "中" in ime_text
        is_english = ("英" in ime_text or "ENG" in ime_text.upper()) and not is_chinese
        windows = []
        if layout:
            for w in layout.get("windows") or []:
                windows.append(
                    {
                        "id": w.get("id"),
                        "app": w.get("app"),
                        "windowName": w.get("windowName"),
                        "active": w.get("active"),
                        "index": w.get("index"),
                        "ocrMode": w.get("ocrMode"),
                        "source": w.get("source"),
                    }
                )
        out = {
            "status": status,
            "layout_revision": layout.get("layout_revision") if layout else None,
            "windows": windows,
            "ime": ime_text,
            "ime_roi": resolved_ime_roi,
            "ime_english": is_english,
            "ime_chinese": is_chinese,
        }
        if layout_err:
            out["layout_error"] = layout_err
        return out

    def assert_english_ime(self, ime_roi=None, status=None, desktop=None):
        """Abort before typing if Chinese IME (`中`) is detected on taskbar."""
        roi = ime_roi or _ime_roi_from(status, desktop)
        ime_res = self.tool("kvm_read", {"roi": roi, "limit": 10})
        ime_text = " ".join(ime_res.get("text", "").split())
        if "中" in ime_text:
            raise RuntimeError(
                f"Target IME is in Chinese mode ('{ime_text}'); switch to English ('英') before typing."
            )
        return ime_text

    def type_chunked(self, text, title_roi=None, chunk_size=180):
        """Type arbitrarily long ASCII text in <=180-char chunks before ENTER."""
        title_roi = title_roi or DEFAULT_TITLE_ROI
        for start in range(0, len(text), chunk_size):
            chunk = text[start : start + chunk_size]
            self.with_retry(
                lambda: self.tool("kvm_read", {"roi": title_roi}),
                lambda fid, ch=chunk: self.tool(
                    "kvm_type_text", {"frame_id": fid, "text": ch, "skip_wait": True}
                ),
            )

    def run_pwsh(
        self,
        cmd,
        title_roi=None,
        read_bands=None,
        wait_ms=8000,
        use_sentinel=True,
        check_ime=False,
    ):
        """Execute a PowerShell command and read output cleanly.

        When `title_roi` / `read_bands` are omitted, discovers the terminal via
        `kvm_desktop` and reads via window-scoped `kvm_read(window_id, layout_revision)`
        (falling back to narrow ROI bands if no terminal window is detected or the
        layout shifts). Uses `clear; <cmd>; Write-Host ("77..."+"...")` +
        `kvm_wait_for` so slow commands finish cleanly before reading.
        """
        win = None
        layout_rev = None
        layout = None
        if title_roi is None or read_bands is None:
            try:
                layout = self.desktop()
                layout_rev = layout.get("layout_revision")
                win = self.find_window(layout)
            except RuntimeError:
                win = None

        if check_ime:
            self.assert_english_ime(desktop=layout)

        regions = (win or {}).get("regions") or {}
        if title_roi is None:
            title_roi = regions.get("titleBar") or DEFAULT_TITLE_ROI
        content_roi = regions.get("content")
        wait_roi = _union_roi(read_bands) if read_bands else (content_roi or _union_roi(DEFAULT_READ_BANDS))

        if use_sentinel:
            # Unique pure-digit sentinel (digits 2-9 only) split in two so neither
            # the typed command line nor the previous command's output can false-match.
            self._cmd_idx += 1
            code = str(SENTINEL_BASE + (self._cmd_idx % 700)).replace("0", "8").replace("1", "9")
            sentinel = f"77{code}"
            mid = len(sentinel) // 2
            full_cmd = f'clear; {cmd}; Write-Host ("{sentinel[:mid]}"+"{sentinel[mid:]}")'
        else:
            sentinel = None
            full_cmd = f"clear; {cmd}"

        self.type_chunked(full_cmd, title_roi=title_roi)
        fid, _ = self.with_retry(
            lambda: self.tool("kvm_read", {"roi": title_roi}),
            lambda f: self.tool("kvm_key_combo", {"frame_id": f, "keys": "ENTER", "skip_wait": True}),
        )

        if use_sentinel:
            wait_res = self.tool(
                "kvm_wait_for",
                {
                    "query": sentinel,
                    "roi": wait_roi,
                    "timeout_ms": wait_ms,
                    "ignore_spaces": True,
                },
            )
            timed_out = bool(wait_res.get("timed_out"))
        else:
            self.tool(
                "kvm_wait_change",
                {
                    "frame_id": fid,
                    "roi": wait_roi,
                    "min_ratio": 0.0005,
                    "stable_ms": 350,
                    "timeout_ms": wait_ms,
                },
            )
            timed_out = False

        parts = []
        if timed_out:
            parts.append(f"[WARN: sentinel '{sentinel}' timed out after {wait_ms}ms; partial screen follows]")

        def _filter_lines(text):
            return "\n".join(
                ln for ln in text.splitlines() if not (sentinel and sentinel in ln.replace(" ", ""))
            ).strip()

        if read_bands is None and win and layout_rev:
            try:
                res = self.tool(
                    "kvm_read",
                    {"window_id": win["id"], "layout_revision": layout_rev, "mode": "block", "limit": 80},
                )
                txt = _filter_lines(res.get("text", ""))
                if txt:
                    parts.append(txt)
                return "\n".join(parts)
            except RuntimeError as e:
                if "stale window layout" not in str(e):
                    raise

        bands = read_bands or ([content_roi] if content_roi else DEFAULT_READ_BANDS)
        for band in bands:
            res = self.tool("kvm_read", {"roi": band, "mode": "block", "limit": 60})
            txt = _filter_lines(res.get("text", ""))
            if txt:
                parts.append(txt)
        return "\n".join(parts)

    def bootstrap_pwsh(self, cols=105):
        """Verify English IME and configure UTF-8, no-pager, Black/White, and wrapped width."""
        info = self.preflight()
        if info["ime_chinese"]:
            raise RuntimeError(
                f"Target IME is in Chinese mode ('{info['ime']}'); switch to English before bootstrap."
            )
        self.run_pwsh(
            'chcp 65001; [Console]::OutputEncoding=[Text.Encoding]::UTF8; $env:LC_ALL="C.UTF-8"; $env:GIT_PAGER="cat"',
            use_sentinel=False,
            wait_ms=4000,
        )
        self.run_pwsh(
            f'$r=$Host.UI.RawUI;$s=$r.WindowSize;$s.Width={cols};$r.WindowSize=$s;$b=$r.BufferSize;$b.Width={cols};$r.BufferSize=$b;$r.BackgroundColor="Black";$r.ForegroundColor="White";clear',
            use_sentinel=True,
            wait_ms=4000,
        )
        return info

    def screenshot_roi(self, out_path, roi=None):
        res = self.call("tools/call", {"name": "kvm_screenshot", "arguments": {"roi": roi} if roi else {}})
        if res.get("isError"):
            raise RuntimeError(f"kvm_screenshot failed: {res}")
        for item in res.get("content", []):
            if item.get("type") == "image":
                with open(out_path, "wb") as f:
                    f.write(base64.b64decode(item["data"]))
                return out_path
        raise RuntimeError("No image returned by kvm_screenshot")

    def close(self):
        try:
            self.proc.stdin.close()
        except Exception:
            pass
        try:
            self.proc.wait(timeout=5)
        except Exception:
            self.proc.kill()


def main():
    if len(sys.argv) < 2:
        print(
            "Usage: mcp_client.py status | desktop [--force] | preflight | bootstrap | pwsh '<cmd1>' ['<cmd2>' ...]",
            file=sys.stderr,
        )
        sys.exit(2)
    mode = sys.argv[1]
    client = KvmMCPClient()
    try:
        if mode == "status":
            print(json.dumps(client.tool("kvm_status"), ensure_ascii=False, indent=2))
        elif mode == "desktop":
            force = "--force" in sys.argv[2:]
            print(json.dumps(client.desktop(force=force), ensure_ascii=False, indent=2))
        elif mode == "preflight":
            print(json.dumps(client.preflight(), ensure_ascii=False, indent=2))
        elif mode == "bootstrap":
            print(json.dumps(client.bootstrap_pwsh(), ensure_ascii=False, indent=2))
        elif mode == "pwsh":
            client.assert_english_ime()
            for cmd in sys.argv[2:]:
                print(f"=== {cmd} ===")
                print(client.run_pwsh(cmd))
        else:
            raise ValueError(f"Unknown mode: {mode}")
    finally:
        client.close()


if __name__ == "__main__":
    main()
