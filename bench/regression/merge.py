#!/usr/bin/env python3
"""Merge single-trial bench-regression JSON files into one aggregate.

Usage: merge.py OUT.json IN1.json [IN2.json ...]

The runner alternates baseline/current rounds so the two revisions see the
same host noise. Each round is a one-trial bench-regression JSON; this script
concatenates the trials and recomputes the median-of-trial percentiles.
"""
from __future__ import annotations

import json
import sys
from pathlib import Path


def percentile(sorted_vals: list[float], p: float) -> float:
    if not sorted_vals:
        return 0.0
    if len(sorted_vals) == 1:
        return sorted_vals[0]
    pos = (p / 100.0) * (len(sorted_vals) - 1)
    lo = int(pos)
    hi = lo + 1
    if hi >= len(sorted_vals):
        return sorted_vals[-1]
    frac = pos - lo
    return sorted_vals[lo] * (1 - frac) + sorted_vals[hi] * frac


def median(vals: list[float]) -> float:
    return percentile(sorted(vals), 50)


def main() -> int:
    if len(sys.argv) < 3:
        print(__doc__, file=sys.stderr)
        return 1
    out_path = Path(sys.argv[1])
    inputs = [Path(p) for p in sys.argv[2:]]

    docs = []
    for path in inputs:
        with path.open() as f:
            docs.append(json.load(f))
    if not docs:
        return 1

    base = docs[0]
    trials = []
    total_errors = 0
    for doc in docs:
        for tr in doc.get("trials", []):
            tr = dict(tr)
            tr["trial"] = len(trials) + 1
            trials.append(tr)
            total_errors += tr.get("errors", 0)

    metric_names = set()
    for tr in trials:
        metric_names.update(tr.get("metrics", {}).keys())

    metrics_median = {}
    for name in sorted(metric_names):
        stats = [tr["metrics"][name] for tr in trials if name in tr.get("metrics", {})]
        fields = ("min", "mean", "p50", "p90", "p95", "p99", "max")
        out = {"count": int(median([s.get("count", 0) for s in stats]))}
        for field in fields:
            out[field] = median([s.get(field, 0.0) for s in stats])
        metrics_median[name] = out

    throughputs = [tr.get("throughput_per_s", 0.0) for tr in trials]
    throughput = {
        "count": len(throughputs),
        "min": min(throughputs),
        "mean": sum(throughputs) / len(throughputs),
        "p50": median(throughputs),
        "p90": percentile(sorted(throughputs), 90),
        "p95": percentile(sorted(throughputs), 95),
        "p99": percentile(sorted(throughputs), 99),
        "max": max(throughputs),
    }

    merged = {
        "metadata": {
            **base.get("metadata", {}),
            "merged_from": [str(p) for p in inputs],
        },
        "config": base.get("config", {}),
        "trials": trials,
        "metrics_median": metrics_median,
        "throughput_per_s": throughput,
        "total_errors": total_errors,
    }
    out_path.parent.mkdir(parents=True, exist_ok=True)
    out_path.write_text(json.dumps(merged, indent=2) + "\n")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
