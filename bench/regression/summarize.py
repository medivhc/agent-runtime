#!/usr/bin/env python3
"""Render bench/regression JSON results as a Markdown comparison table.

Usage: summarize.py RESULTS_DIR

Reads RESULTS_DIR/{baseline,current}/<case>.json and prints a table with the
median-of-trial percentiles produced by bench-regression. Missing files are
skipped so partial runs still produce useful output.
"""
from __future__ import annotations

import json
import sys
from pathlib import Path

CASES = ["create-64", "stream-1", "stream-8", "stream-32"]
EXTRA = ["stream-8-shipped-default"]


def load(root: Path, rev: str, case: str) -> dict | None:
    path = root / rev / f"{case}.json"
    if not path.exists():
        return None
    with path.open() as f:
        return json.load(f)


def metric(doc: dict, name: str, field: str) -> float | None:
    stats = doc.get("metrics_median", {}).get(name)
    if not stats:
        return None
    return stats.get(field)


def throughput(doc: dict, field: str = "p50") -> float | None:
    stats = doc.get("throughput_per_s") or {}
    return stats.get(field)


def delta(base: float | None, cur: float | None) -> str:
    if base in (None, 0) or cur is None:
        return "-"
    pct = (cur - base) / base * 100.0
    return f"{pct:+.1f}%"


def fmt(v: float | None, digits: int = 2) -> str:
    if v is None:
        return "-"
    return f"{v:.{digits}f}"


def main() -> int:
    if len(sys.argv) != 2:
        print(__doc__, file=sys.stderr)
        return 1
    root = Path(sys.argv[1])

    rows: list[tuple[str, str, str, str, str]] = []
    for case in CASES:
        b = load(root, "baseline", case)
        c = load(root, "current", case)
        if not b or not c:
            continue
        if case.startswith("create"):
            specs = [("create_ms", "p50"), ("create_ms", "p95")]
        else:
            specs = [
                ("ttft_ms", "p50"),
                ("ttft_ms", "p95"),
                ("turn_ms", "p50"),
                ("turn_ms", "p95"),
            ]
        for name, field in specs:
            bv = metric(b, name, field)
            cv = metric(c, name, field)
            rows.append((case, f"{name} {field} (ms)", fmt(bv), fmt(cv), delta(bv, cv)))
        bt = throughput(b)
        ct = throughput(c)
        rows.append((case, "throughput p50 (ops/s)", fmt(bt, 1), fmt(ct, 1), delta(bt, ct)))

    print("| case | metric | baseline | current | Δ current vs baseline |")
    print("|---|---|---:|---:|---:|")
    for row in rows:
        print("| " + " | ".join(row) + " |")

    extra = load(root, "current", EXTRA[0]) if EXTRA else None
    if extra:
        print()
        print("Shipped p7 defaults (single client, global cap 8, per-client 4 sessions / 16 requests):")
        print()
        print("| metric | value |")
        print("|---|---:|")
        for name in ("ttft_ms", "turn_ms"):
            p50 = metric(extra, name, "p50")
            p95 = metric(extra, name, "p95")
            print(f"| {name} p50 / p95 (ms) | {fmt(p50)} / {fmt(p95)} |")
        print(f"| throughput p50 (ops/s) | {fmt(throughput(extra), 1)} |")
        print(f"| errors | {extra.get('total_errors', 0)} |")

    return 0


if __name__ == "__main__":
    raise SystemExit(main())
