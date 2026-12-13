"""Render a summary from a single run or a series of repetitions."""
import gzip
import json
import re
import sys
from pathlib import Path
from statistics import median

path = Path(sys.argv[1])
rows = [json.loads(line) for line in path.read_text().splitlines()]
first = rows[0]
if any((r["Headless"], r["Source"], r["Seconds"]) !=
       (first["Headless"], first["Source"], first["Seconds"]) for r in rows):
    raise ValueError("不能混合不同数据源、窗口模式或时长")

print("# MyGo 视频预处理回放" if first["Headless"] else "# MyGo 窗口取帧测试")
print(f'\n输入为 `{first["Source"]}`，每轮 {first["Seconds"]} 秒。{first["GoVersion"]}。')
print("\n各列取重复轮次的中位数。延迟单位为 ms，CPU 100% 对应一个逻辑核。")
print("\n| 路径 | 轮次 | 处理 FPS | 预处理 P50 | P95 | P99 | CPU % | 峰值 RSS MiB |")
print("|---|---:|---:|---:|---:|---:|---:|---:|")
groups = {m: [r for r in rows if r["Mode"] == m] for m in ("rgba", "nv12", "packed")}
for mode, group in groups.items():
    if not group:
        continue
    values = [median(r["PreparedFPS"] for r in group)]
    values.extend(median(r["PrepareMS"][q] for r in group) for q in ("P50", "P95", "P99"))
    values.extend(median(r[k] for r in group) for k in ("CPUPercent", "PeakRSSMiB"))
    print(f"| {mode} | {len(group)} | " + " | ".join(f"{x:.3f}" for x in values) + " |")

if first["Headless"]:
    print("\n未启动 MyGo 窗口，不含纹理上传和显示。")
else:
    print("\n取帧延迟从 DQBUF 返回或回放唤醒到 Bitmap 更新结束，不含最终呈现。")
    print("\n| 路径 | 窗口取帧 FPS | 取帧 P95 | 取帧间隔 P95 | 被替换 | 无效帧 | 序号缺口 |")
    print("|---|---:|---:|---:|---:|---:|---:|")
    for r in rows:
        gap = r["ViewIntervalMS"]
        gap = f'{gap["P95"]:.3f}' if gap else "—"
        print(f'| {r["Mode"]} | {r["ViewFPS"]:.2f} | {r["ViewAgeMS"]["P95"]:.3f} | '
              f'{gap} | {r["Replaced"]} | {r["Invalid"]} | {r["SequenceGaps"]} |')
    print("\n### MyGo 日志核查（含预热）\n")
    for mode in groups:
        logfile = path.parent / (mode + ".log")
        if logfile.exists():
            log = logfile.read_text(errors="replace")
        elif logfile.with_suffix(".log.gz").exists():
            with gzip.open(logfile.with_suffix(".log.gz"), "rt", errors="replace") as f:
                log = f.read()
        else:
            continue
        gpu = len(re.findall("drawn on the GPU", log))
        cpu = len(re.findall("drawn on the CPU", log))
        present = sorted(float(x) for x in re.findall(r'\bpresent (\d+(?:\.\d+)?)', log))
        p95 = f"{present[(len(present)*95-1)//100]:.2f} ms" if present else "无匹配"
        print(f"- {mode} 匹配 GPU {gpu} 行，CPU {cpu} 行，present 字段 P95 为 {p95}。")
    print("\n无匹配时请检查日志格式。present 含潜在的同步等待，无法推断 GPU 利用率或屏幕实际刷新率。")
for r in rows:
    if "Cadence" in r:
        c = r["Cadence"]
        print(f'\n- {r["Mode"]} 驱动时间戳估计 {c["DriverFPS"]:.3f} fps，'
              f'出队估计 {c["DequeueFPS"]:.3f} fps，重复序号 {c["RepeatedSeq"]}，'
              f'回退序号 {c["BackwardSeq"]}，非递增时间戳 {c["BadTimestamps"]}。')
print("\n### 输入协商\n")
for fmt in dict.fromkeys(r["Format"] for r in rows):
    print(f"- `{fmt}`")
