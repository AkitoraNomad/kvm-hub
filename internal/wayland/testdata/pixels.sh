#!/bin/sh
set -eu
cd "$(dirname "$0")"
testbin=$(mktemp)
trap 'rm -f "$testbin"' EXIT
cc -O2 pixels.c ../native_linux.c -o "$testbin" -lm \
    $(pkg-config --cflags --libs gtk+-3.0 wayland-client wayland-egl egl glesv2)
"$testbin"
