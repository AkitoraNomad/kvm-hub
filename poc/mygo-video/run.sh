#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")"
export CGO_ENABLED=0
args=(-warmup "${WARMUP:-3s}" -duration "${DURATION:-30s}")
if [[ -n ${REPLAY:-} ]]; then
    args+=(-replay "$REPLAY")
else
    device=${DEVICE:-/dev/video4}
    [[ -c "$device" && -r "$device" && -w "$device" ]] || { echo "无法读写采集设备 $device" >&2; exit 1; }
    args+=(-device "$device")
fi
tags=()
if [[ ${HEADLESS:-0} = 1 ]]; then
    args+=(-headless)
else
    tags=(-tags mygo -mod=mod)
    export MYGO_FRAME_STATS=${MYGO_FRAME_STATS:-all}
fi
out=$(mktemp -d "results-$(date +%Y%m%d-%H%M%S)-XXXX")
echo "结果目录 $PWD/$out"
bin=$(mktemp -d)
trap 'rm -f "$bin/preview"; rmdir "$bin"' EXIT
go build -buildvcs=false "${tags[@]}" -o "$bin/preview" .
go version -m "$bin/preview" > "$out/build.txt"
for mode in rgba nv12 packed; do
    echo "正在测量 $mode"
    "$bin/preview" "${args[@]}" -mode "$mode" >"$out/$mode.json" 2>"$out/$mode.log" || {
        tail -n 15 "$out/$mode.log" >&2
        exit 1
    }
    cat "$out/$mode.json" >> "$out/metrics.jsonl"
done
python3 summary.py "$out/metrics.jsonl" | tee "$out/report.md"
