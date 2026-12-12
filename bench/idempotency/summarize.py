#!/usr/bin/env python3
"""Render P11 create/idempotency results as Markdown.

Usage: summarize.py RESULTS_DIR
"""
from __future__ import annotations

import json
import sys
from pathlib import Path


def load(root: Path, name: str) -> dict | None:
    path = root / f"{name}.json"
    if not path.exists():
        return None
    with path.open() as f:
        return json.load(f)


def stat(doc: dict, section: str, name: str, field: str = "p50") -> float | None:
    block = doc.get(section, {}).get(name)
    if not block:
        return None
    return block.get(field)


def fmt(v: float | None, digits: int = 1) -> str:
    if v is None:
        return "-"
    return f"{v:.{digits}f}"


def main() -> int:
    if len(sys.argv) != 2:
        print(__doc__, file=sys.stderr)
        return 1
    root = Path(sys.argv[1])

    create_cases = ["create-c16-none", "create-c16-unique", "create-c64-none"]
    print("## Create throughput")
    print()
    print("| case | concurrency | trials | creates/s p50 (min–max) | create_ms p50 | p95 | errors |")
    print("|---|---:|---:|---:|---:|---:|---:|")
    for name in create_cases:
        doc = load(root, name)
        if not doc:
            continue
        cfg = doc.get("config", {})
        thr = doc.get("throughput_per_s", {})
        print(
            f"| {name} | {cfg.get('concurrency', '-')} | {len(doc.get('trials', []))} | "
            f"{fmt(thr.get('p50'))} ({fmt(thr.get('min'))}–{fmt(thr.get('max'))}) | "
            f"{fmt(stat(doc, 'metrics_median', 'create_ms', 'p50'), 2)} | "
            f"{fmt(stat(doc, 'metrics_median', 'create_ms', 'p95'), 2)} | "
            f"{doc.get('total_errors', 0)} |"
        )

    idem_cases = ["idem-same-8", "idem-same-32", "idem-same-64", "idem-diff-32"]
    print()
    print("## Concurrent idempotency")
    print()
    print("| case | requests | status 201 | status 409 | distinct response ids | sessions in DB | duplicate sessions | request_ms p50 | errors |")
    print("|---|---:|---:|---:|---:|---:|---:|---:|---:|")
    for name in idem_cases:
        doc = load(root, name)
        if not doc:
            continue
        cfg = doc.get("config", {})
        print(
            f"| {name} ({cfg.get('idem_mode', '-')}) | {cfg.get('sessions', '-')} | "
            f"{fmt(stat(doc, 'details_median', 'status_201'), 0)} | "
            f"{fmt(stat(doc, 'details_median', 'status_409'), 0)} | "
            f"{fmt(stat(doc, 'details_median', 'distinct_response_sessions'), 0)} | "
            f"{fmt(stat(doc, 'details_median', 'sessions_in_db'), 0)} | "
            f"{fmt(stat(doc, 'details_median', 'duplicate_sessions'), 0)} | "
            f"{fmt(stat(doc, 'metrics_median', 'request_ms', 'p50'), 2)} | "
            f"{doc.get('total_errors', 0)} |"
        )
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
