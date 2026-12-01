"""Failure analysis (blueprint §9): FAILED payments grouped by reason and time.

Deterministic SQL, not ML: it answers "what is failing, how much, since
when". Amounts are decimal strings computed from integer paise.
"""

from dataclasses import dataclass
from datetime import datetime
from typing import Any

from psycopg import Connection

from fincore_ai.money import format_minor


@dataclass(frozen=True)
class Window:
    start: datetime
    end: datetime
    bucket: str  # "hour" or "day" (validated by the caller)


SERIES_SQL = """
WITH buckets AS (
    SELECT generate_series(date_trunc(%(bucket)s, %(start)s::timestamptz),
                           %(end)s::timestamptz - interval '1 microsecond',
                           ('1 ' || %(bucket)s)::interval) AS start
)
SELECT b.start,
       count(p.id) AS payments,
       count(p.id) FILTER (WHERE p.status = 'FAILED') AS failed
FROM buckets b
LEFT JOIN ai_payments p
       ON p.created_at >= %(start)s AND p.created_at < %(end)s
      AND date_trunc(%(bucket)s, p.created_at) = b.start
GROUP BY b.start
ORDER BY b.start
"""

REASONS_SQL = """
-- sum(bigint) is numeric in PostgreSQL; cast back so money stays an exact int
-- (an overflow raises an error instead of rounding).
SELECT date_trunc(%(bucket)s, created_at) AS start, failure_reason, count(*), sum(amount)::bigint
FROM ai_payments
WHERE status = 'FAILED' AND created_at >= %(start)s AND created_at < %(end)s
GROUP BY 1, 2
ORDER BY 1, 2
"""


def failure_analysis(conn: Connection[Any], w: Window) -> dict[str, Any]:
    params = {"bucket": w.bucket, "start": w.start, "end": w.end}
    series_rows = conn.execute(SERIES_SQL, params).fetchall()
    reason_rows = conn.execute(REASONS_SQL, params).fetchall()

    per_bucket: dict[datetime, dict[str, int]] = {}
    totals: dict[str, list[int]] = {}  # reason -> [count, amount]
    for start, reason, count, amount in reason_rows:
        per_bucket.setdefault(start, {})[reason] = count
        t = totals.setdefault(reason, [0, 0])
        t[0] += count
        t[1] += amount

    payments = sum(r[1] for r in series_rows)
    failed = sum(r[2] for r in series_rows)
    by_reason = [
        {
            "reason": reason,
            "count": count,
            "amount": format_minor(amount),
            "share_of_failures": round(count / failed, 4) if failed else 0.0,
        }
        for reason, (count, amount) in sorted(totals.items(), key=lambda kv: (-kv[1][0], kv[0]))
    ]
    return {
        "from": w.start.isoformat(),
        "to": w.end.isoformat(),
        "bucket": w.bucket,
        "payments": payments,
        "failed": failed,
        "failure_rate": round(failed / payments, 4) if payments else 0.0,
        "by_reason": by_reason,
        "series": [
            {"start": start.isoformat(), "payments": n, "failed": f, "by_reason": per_bucket.get(start, {})}
            for start, n, f in series_rows
        ],
    }
