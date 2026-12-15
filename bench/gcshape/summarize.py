"""Summarizes a gcshape/sweep.sh log as the Markdown table in README.md.

usage: python3 gcshape/summarize.py SWEEP.txt
"""
import collections
import re
import statistics
import sys

VARIANTS = ["P1", "P2", "noidle", "idle1", "assist16k", "assist256k"]


def load(path):
    rows = collections.defaultdict(list)
    for line in open(path):
        m = re.match(r"R=\d+ V=(\S+) L=(\S+) (.*)", line)
        if not m:
            continue
        variant, label, rest = m.groups()
        d = {}
        # bench/nogcopt's line: "<wall> ms <cpu> ms cpu <n> GCs ..."
        nm = re.search(r"([\d.]+) ms\s+([\d.]+) ms cpu\s+(\d+) GCs", rest)
        if nm:
            d.update(wall=float(nm[1]), cpu=float(nm[2]), gcs=float(nm[3]))
        for k, x in re.findall(r"(\w+)=([\d.]+)", rest):
            d[{"wall_ms": "wall", "cpu_ms": "cpu"}.get(k, k)] = float(x)
        rows[(label, variant)].append(d)
    return rows


def med(runs, key):
    xs = [r[key] for r in runs if key in r]
    return statistics.median(xs) if xs else float("nan")


def main():
    rows = load(sys.argv[1])
    labels = sorted({k[0] for k in rows}, key=lambda s: (not s.startswith("opt-"), "-g1" not in s, s))
    present = [v for v in VARIANTS if any((l, v) in rows for l in labels)]
    print("| workload | wall ms | CPU ms | GCs | assist / dedicated+fractional / idle ms | " + " | ".join(present) + " |")
    print("|---|---:|---:|---:|---|" + "---:|" * len(present))
    for label in labels:
        base = rows.get((label, "base"))
        if not base:
            continue
        wall = med(base, "wall")
        cells = []
        for v in present:
            runs = rows.get((label, v))
            cells.append(f"{100 * (med(runs, 'wall') / wall - 1):+.1f}%" if runs else "")
        print(f"| {label} | {wall:.0f} | {med(base, 'cpu'):.0f} | {med(base, 'gcs'):.0f} | "
              f"{med(base, 'tr_assist'):.1f} / {med(base, 'tr_bg'):.0f} / {med(base, 'tr_idle'):.0f} | "
              + " | ".join(cells) + " |")
    for label in labels:
        if med(rows.get((label, "base"), []), "p99_ms") > 0:
            vs = ["base"] + [v for v in present if (label, v) in rows]
            print(f"\n{label} p99 latency (ms): " + ", ".join(f"{v} {med(rows[(label, v)], 'p99_ms'):.0f}" for v in vs))


main()
