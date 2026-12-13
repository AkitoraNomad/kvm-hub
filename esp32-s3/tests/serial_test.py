"""Exercise the real CLI including DTR/RTS setup against a pseudo-terminal."""
import os
from pathlib import Path
import pty
import select
import subprocess
import threading

master, slave = pty.openpty()
port = os.ttyname(slave)
cli = str(Path(__file__).resolve().parents[1] / 'hidctl')
seen = []
stop = threading.Event()


def worker():
    buf = b""
    while not stop.is_set():
        if not select.select([master], [], [], 0.1)[0]:
            continue
        buf += os.read(master, 4096)
        while b'\n' in buf:
            line, buf = buf.split(b'\n', 1)
            if not line:
                continue
            seen.append(line)
            response = {b"PING": b"startup\r\nOK PONG", b"BAD": b"ERR SYNTAX"}.get(line, b"OK")
            os.write(master, response + b"\n")


if __name__ == '__main__':
    thread = threading.Thread(target=worker)
    thread.start()
    try:
        def run(*args, stdin=""):
            return subprocess.run([cli, "-p", port, *args], input=stdin,
                                  capture_output=True, text=True, timeout=6)
        p = run("--size", "1920", "1080", "MOVE", "960", "540")
        assert p.returncode == 0 and p.stdout == "OK\n", p
        assert seen == [b"PING", b"SIZE 1920 1080", b"MOVE 960 540"], seen
        p = run(stdin="KEY SHIFT A\nWHEEL -2\n")
        assert p.returncode == 0 and p.stdout == "OK\nOK\n", p
        assert seen[-2:] == [b"KEY SHIFT A", b"WHEEL -2"]
        p = run("BAD")
        assert p.returncode and "ERR SYNTAX" in p.stderr, p
        p = run("MOVE 0 0\nKEY A")
        assert p.returncode and seen[-1] == b"PING", p
        print("PASS serial handshake, batch, error handling, frame validation")
    finally:
        stop.set()
        thread.join()
        os.close(slave)
        os.close(master)
