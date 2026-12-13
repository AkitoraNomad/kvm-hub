"""Opt-in foreground test for a single Wayland desktop. Moves the pointer and holds Shift."""
from pathlib import Path
import subprocess
import sys
import time

import gi
gi.require_version("Gtk", "4.0")
gi.require_version("Gdk", "4.0")
from gi.repository import Gdk, GLib, Gtk


class DesktopTest:
    def __init__(self):
        self.app = Gtk.Application()
        self.app.connect("activate", self.activate)
        self.passed = False
        self.child = None
        self.point = None
        self.events = []

    def activate(self, app):
        self.window = Gtk.ApplicationWindow(application=app, title="ESP32-S3 HID")
        self.window.set_decorated(False)
        self.window.fullscreen()
        self.label = Gtk.Label(label="ESP32-S3  ·  USB HID 测试\n\n正在检查鼠标定位和 Shift 释放")
        self.window.set_child(self.label)
        motion = Gtk.EventControllerMotion()
        motion.connect("enter", self.motion)
        motion.connect("motion", self.motion)
        self.label.add_controller(motion)
        key = Gtk.EventControllerKey()
        key.connect("key-pressed", self.key_event, "down")
        key.connect("key-released", self.key_event, "up")
        self.window.add_controller(key)
        self.window.present()
        tester = self.steps()
        GLib.timeout_add(100, self.advance, tester)

    def advance(self, tester):
        try:
            next(tester)
            return True
        except StopIteration:
            self.passed = True
        except Exception as exc:
            print(f"FAIL {exc}", file=sys.stderr)
        self.window.close()
        return False

    def motion(self, controller, x, y):
        self.point = (x, y)

    def key_event(self, controller, key, code, state, event):
        if key == Gdk.KEY_Shift_L:
            self.events.append((event, time.monotonic()))
        return False

    def send(self, cmd):
        if not self.window.is_active() or not self.window.is_fullscreen():
            raise RuntimeError("Test window lost focus or fullscreen")
        self.child.stdin.write(cmd + "\n")
        self.child.stdin.flush()
        reply = self.child.stdout.readline().strip()
        if not reply.startswith("OK"):
            raise RuntimeError(f"{cmd} failed: {reply}")
        return reply

    def steps(self):
        for _ in range(25):
            if self.window.is_active() and self.window.is_fullscreen():
                break
            yield
        cli = Path(__file__).resolve().parents[1] / "hidctl"
        self.child = subprocess.Popen([str(cli)], stdin=subprocess.PIPE,
                                      stdout=subprocess.PIPE, text=True)
        w, h = self.label.get_width(), self.label.get_height()
        print("desktop", w, h)
        self.send(f"SIZE {w} {h}")
        for _ in range(4):
            yield
        self.send(f"MOVE {w//2-8} {h//2}")
        yield
        yield
        for x, y in [(18,18), (w-19,18), (w-19,h-19), (18,h-19), (w//2,h//2)]:
            self.point = None
            self.send(f"MOVE {x} {y}")
            for _ in range(6):
                yield
                if self.point and tuple(map(int, self.point)) == (x,y):
                    break
            print("target", (x,y), "received", self.point)
            if self.point is None or (int(self.point[0]), int(self.point[1])) != (x,y):
                raise RuntimeError("Pointer pixel mismatch")
        self.events.clear()
        self.send("KEYDOWN SHIFT")
        for _ in range(30):
            yield
            if len(self.events) >= 2:
                break
        if [event for event, _ in self.events] != ["down","up"]:
            raise RuntimeError("Expected a Shift press followed by watchdog release")
        duration = self.events[1][1] - self.events[0][1]
        if not 1.75 < duration < 2.5:
            raise RuntimeError(f"Unexpected Shift duration {duration:.3f}")
        print(f"Shift released after {duration:.3f} s")
        print(self.send("STATUS"))

    def run(self):
        try:
            self.app.run([])
        finally:
            if self.child:
                self.child.stdin.close()
                self.child.wait(timeout=4)
        return 0 if self.passed else 1


if __name__ == "__main__":
    sys.exit(DesktopTest().run())
