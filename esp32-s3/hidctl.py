#!/usr/bin/env python3
"""Control the S3 via its independent USB-to-UART bridge."""
import argparse
import os
import sys
import time

import serial


class Bridge:
    """One synchronous request at a time. Never retry an input event."""

    def __init__(self, port="/dev/ttyUSB0", timeout=1.0):
        self.timeout = timeout
        self.uart = serial.Serial(
            port=None, baudrate=115200, timeout=0.1, write_timeout=timeout,
            exclusive=True if os.name == "posix" else None,
        )
        # The development board's auto-download circuit uses both modem lines.
        # Keep both asserted together. Dropping DTR first pulses EN on this CH340.
        self.uart.dtr = self.uart.rts = True
        self.uart.port = port
        self.uart.open()
        try:
            if os.name == "posix":
                import termios
                attrs = termios.tcgetattr(self.uart.fileno())
                attrs[2] &= ~termios.HUPCL
                termios.tcsetattr(self.uart.fileno(), termios.TCSANOW, attrs)
            self.uart.reset_input_buffer()
            # Only PING may be retried while the board finishes booting.
            until = time.monotonic() + 3
            while True:
                self.uart.write(b"\nPING\n")
                if self._read(0.35, sync=True):
                    break
                if time.monotonic() >= until:
                    raise TimeoutError(f"No PONG from {port}. Check firmware and UART port.")
        except BaseException:
            self.close()
            raise

    def _read(self, timeout, sync=False):
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            line = self.uart.read_until(b"\n", size=256)
            if not line.endswith(b"\n"):
                continue
            text = line.decode("ascii", errors="replace").strip()
            if sync:
                if text == "OK PONG":
                    return text
                continue
            if text.startswith("ERR "):
                raise RuntimeError(text)
            if text == "OK" or text.startswith("OK "):
                return text
        return None

    def command(self, line):
        """Send one ASCII line. A timeout means delivery is unknown."""
        raw = line.encode("ascii")
        if (not raw.strip() or len(raw) > 96 or
                any(c != 9 and not 32 <= c <= 126 for c in raw)):
            raise ValueError("Expected one command of at most 96 printable ASCII bytes")
        try:
            self.uart.write(raw + b"\n")
            result = self._read(self.timeout)
            if result is None:
                raise TimeoutError("No response; command may have been applied")
            return result
        except (OSError, TimeoutError):
            self.close()
            raise

    def hold(self, seconds):
        """Maintain a long key press or drag without disabling the watchdog."""
        end = time.monotonic() + seconds
        while (remaining := end - time.monotonic()) > 0:
            self.command("KEEP")
            time.sleep(min(0.5, remaining))

    def close(self):
        self.uart.close()

    def __enter__(self):
        return self

    def __exit__(self, *exc):
        self.close()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("-p", "--port", default=os.getenv("S3_PORT", "/dev/ttyUSB0"))
    parser.add_argument("--size", type=int, nargs=2, metavar=("WIDTH", "HEIGHT"))
    parser.add_argument("command", nargs=argparse.REMAINDER,
                        help="e.g. STATUS, MOVE 100 200, KEY SHIFT A. Omit to read stdin.")
    args = parser.parse_args()
    try:
        with Bridge(args.port) as bridge:
            if args.size:
                bridge.command("SIZE %d %d" % tuple(args.size))
            if args.command:
                print(bridge.command(" ".join(args.command)))
            else:
                for line in sys.stdin:
                    if line.strip():
                        print(bridge.command(line.strip()), flush=True)
    except (OSError, RuntimeError, ValueError) as exc:
        parser.exit(1, f"hidctl: {exc}\n")


if __name__ == "__main__":
    main()
