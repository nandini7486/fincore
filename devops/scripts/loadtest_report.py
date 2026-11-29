#!/usr/bin/env python3
"""Turn a k6 run into docs: timeline.csv (10 s buckets) and report.md.

Usage: loadtest_report.py RAW_CSV_GZ SUMMARY_JSON RUN_TXT SAMPLES_CSV OUT_DIR

RAW_CSV_GZ is k6's --out csv file (one row per metric sample). Only
http_req_duration, http_req_failed and dropped_iterations rows are read.
The raw file is not committed; the derived files are.
"""
import csv
import gzip
import json
import math
import sys
from collections import defaultdict

BUCKET = 10  # seconds


def pct(sorted_vals, p):
    if not sorted_vals:
        return float("nan")
    k = (len(sorted_vals) - 1) * p
    lo, hi = math.floor(k), math.ceil(k)
    return sorted_vals[lo] + (sorted_vals[hi] - sorted_vals[lo]) * (k - lo)


def main(raw, summary_path, run_txt, samples_path, out):
    dur = defaultdict(list)
    failed = defaultdict(int)
    dropped = defaultdict(int)
    by_name = defaultdict(list)
    t0 = None
    with gzip.open(raw, "rt", newline="") as f:
        for row in csv.DictReader(f):
            m = row["metric_name"]
            if m not in ("http_req_duration", "http_req_failed", "dropped_iterations"):
                continue
            t = float(row["timestamp"])
            t0 = t if t0 is None else min(t0, t)
            if m == "http_req_duration":
                dur[t].append(float(row["metric_value"]))
                by_name[row.get("name", "")].append(float(row["metric_value"]))
            elif m == "http_req_failed":
                failed[t] += int(float(row["metric_value"]))
            else:
                dropped[t] += int(float(row["metric_value"]))

    buckets = defaultdict(lambda: {"d": [], "f": 0, "x": 0})
    for t, vals in dur.items():
        buckets[int((t - t0) // BUCKET)]["d"].extend(vals)
    for t, n in failed.items():
        buckets[int((t - t0) // BUCKET)]["f"] += n
    for t, n in dropped.items():
        buckets[int((t - t0) // BUCKET)]["x"] += n

    rows = []
    for b in sorted(buckets):
        d = sorted(buckets[b]["d"])
        rows.append({
            "t_start_s": b * BUCKET,
            "req_per_s": round(len(d) / BUCKET, 1),
            "p50_ms": round(pct(d, .50), 2), "p95_ms": round(pct(d, .95), 2),
            "p99_ms": round(pct(d, .99), 2), "max_ms": round(d[-1], 2) if d else "",
            "failed": buckets[b]["f"], "dropped_iterations": buckets[b]["x"],
        })
    with open(f"{out}/timeline.csv", "w", newline="") as f:
        w = csv.DictWriter(f, fieldnames=list(rows[0].keys()), lineterminator="\n")
        w.writeheader()
        w.writerows(rows)

    s = json.load(open(summary_path))
    met = s["metrics"]
    scenarios = sorted({k.split("{scenario:")[1].rstrip("}") for k in met if "{scenario:" in k})

    def v(name, key):
        x = met.get(name, {}).get("values", {})
        return x.get(key, float("nan"))

    lines = ["# Load test run", "", "```", open(run_txt).read().rstrip(), "```", ""]
    lines += ["## Per stage", "",
              "Fixed stages last 60 s; `ramp` 180 s and `hot` 120 s (averages over a ramp). *Achieved* counts HTTP requests (a retry iteration sends two).",
              "", "| Stage | Achieved req/s | p50 ms | p95 ms | p99 ms | max ms | Transfer p99 ms | Read p99 ms | Failed |",
              "|---|---|---|---|---|---|---|---|---|"]
    for sc in scenarios:
        d = f"http_req_duration{{scenario:{sc}}}"
        n = v(f"http_reqs{{scenario:{sc}}}", "count")
        secs = {"ramp": 180, "hot": 120}.get(sc, 60)
        lines.append("| {} | {:.0f} | {:.2f} | {:.2f} | {:.2f} | {:.1f} | {:.2f} | {:.2f} | {:.3%} |".format(
            sc, n / secs, v(d, "med"), v(d, "p(95)"), v(d, "p(99)"), v(d, "max"),
            v(f"fincore_transfer_ms{{scenario:{sc}}}", "p(99)"), v(f"fincore_read_ms{{scenario:{sc}}}", "p(99)"),
            v(f"http_req_failed{{scenario:{sc}}}", "rate")))
    lines += ["", "## Per endpoint (whole run)", "", "| Endpoint | Requests | p50 ms | p95 ms | p99 ms |", "|---|---|---|---|---|"]
    for name, vals in sorted(by_name.items()):
        vals.sort()
        lines.append(f"| `{name}` | {len(vals)} | {pct(vals,.5):.2f} | {pct(vals,.95):.2f} | {pct(vals,.99):.2f} |")
    lines += ["", "## Correctness", "",
              f"- checks: {int(v('checks','passes'))} passed, {int(v('checks','fails'))} failed",
              f"- unexpected responses: {int(v('fincore_unexpected_responses','count') if 'fincore_unexpected_responses' in met else 0)}",
              f"- dropped iterations (load generator could not keep the rate): {int(met.get('dropped_iterations',{}).get('values',{}).get('count',0))}",
              "", "## Timeline (10 s buckets)", "", "| t (s) | req/s | p50 | p95 | p99 | max | failed | dropped |", "|---|---|---|---|---|---|---|---|"]
    for r in rows:
        lines.append("| {t_start_s} | {req_per_s} | {p50_ms} | {p95_ms} | {p99_ms} | {max_ms} | {failed} | {dropped_iterations} |".format(**r))
    lines += ["", "Pool, lock and outbox samples (every 2 s): [`samples.csv`](samples.csv).", ""]
    open(f"{out}/report.md", "w").write("\n".join(lines))


if __name__ == "__main__":
    main(*sys.argv[1:6])
