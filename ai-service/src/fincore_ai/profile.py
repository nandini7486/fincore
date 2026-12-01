"""Account history profile (Phase 9b): how one account behaves over a window.

These are the per-account features Phase 10's anomaly detection builds on:
volumes and amounts in each direction, failures, counterparties (and how
many are new), active days, and when in the day the account sends money.
Everything is computed in SQL with exact integers: amounts are paise, the
median and p95 are actual payment amounts (percentile_disc), never averages.

Directions:
  sent      the account is the sender (transfers out; for the treasury, top-ups)
  received  the account is the receiver
Each direction counts *attempts* (SUCCESS and FAILED): failed attempts are
part of an account's behaviour. "amount" is the total that actually moved
(SUCCESS only); median, p95 and max are over all attempts.
"""

from datetime import datetime
from typing import Any

from psycopg import Connection, sql

from fincore_ai.money import format_minor

ACCOUNT_SQL = "SELECT id::text, type, status, created_at FROM ai_accounts WHERE id = %(a)s"

# One branch per direction, so each uses its own (account, created_at) index.
ROWS = sql.SQL("""
WITH rows AS (
    SELECT 'sent' AS dir, receiver_account_id AS peer, amount, status, failure_reason, created_at
    FROM ai_payments
    WHERE sender_account_id = %(a)s AND created_at >= %(start)s AND created_at < %(end)s
    UNION ALL
    SELECT 'received', sender_account_id, amount, status, failure_reason, created_at
    FROM ai_payments
    WHERE receiver_account_id = %(a)s AND created_at >= %(start)s AND created_at < %(end)s
)
""")

DIRECTIONS_SQL = ROWS + sql.SQL(
    """
SELECT dir,
       count(*),
       count(*) FILTER (WHERE status = 'SUCCESS'),
       count(*) FILTER (WHERE status = 'FAILED'),
       -- sum(bigint) is numeric: cast back to an exact integer.
       coalesce(sum(amount) FILTER (WHERE status = 'SUCCESS'), 0)::bigint,
       percentile_disc(0.5) WITHIN GROUP (ORDER BY amount),
       percentile_disc(0.95) WITHIN GROUP (ORDER BY amount),
       max(amount),
       count(DISTINCT peer)
FROM rows
GROUP BY dir
"""
)

REASONS_SQL = ROWS + sql.SQL(
    """
SELECT dir, failure_reason, count(*) FROM rows WHERE status = 'FAILED' GROUP BY 1, 2 ORDER BY 1, 2
"""
)

OVERALL_SQL = ROWS + sql.SQL(
    """
SELECT count(DISTINCT peer),
       count(DISTINCT peer) FILTER (WHERE NOT EXISTS (
           SELECT 1 FROM ai_payments q
           WHERE q.created_at < %(start)s AND q.status = 'SUCCESS'
             AND ((q.sender_account_id = %(a)s AND q.receiver_account_id = rows.peer)
               OR (q.receiver_account_id = %(a)s AND q.sender_account_id = rows.peer)))),
       count(DISTINCT date_trunc('day', created_at)),
       min(created_at),
       max(created_at)
FROM rows
"""
)

HOURS_SQL = ROWS + sql.SQL(
    """
SELECT extract(hour FROM created_at)::int, count(*) FROM rows WHERE dir = 'sent' GROUP BY 1
"""
)


def _direction(row: tuple[Any, ...] | None, reasons: dict[str, int]) -> dict[str, Any]:
    if row is None:
        return {
            "attempts": 0,
            "succeeded": 0,
            "failed": 0,
            "failure_rate": 0.0,
            "failure_reasons": {},
            "amount": format_minor(0),
            "median_amount": None,
            "p95_amount": None,
            "max_amount": None,
            "counterparties": 0,
        }
    _, attempts, ok, failed, amount, median, p95, biggest, peers = row
    return {
        "attempts": attempts,
        "succeeded": ok,
        "failed": failed,
        "failure_rate": round(failed / attempts, 4),
        "failure_reasons": reasons,
        "amount": format_minor(amount),
        "median_amount": format_minor(median),
        "p95_amount": format_minor(p95),
        "max_amount": format_minor(biggest),
        "counterparties": peers,
    }


def account_profile(
    conn: Connection[Any], account_id: str, start: datetime, end: datetime
) -> dict[str, Any] | None:
    """The profile of account_id over [start, end), or None if there is no such account.
    The session must use UTC (db.SESSION_OPTIONS): days and hours are UTC."""
    acct = conn.execute(ACCOUNT_SQL, {"a": account_id}).fetchone()
    if acct is None:
        return None
    p = {"a": account_id, "start": start, "end": end}
    reasons: dict[str, dict[str, int]] = {"sent": {}, "received": {}}
    for direction, reason, n in conn.execute(REASONS_SQL, p).fetchall():
        reasons[direction][reason] = n
    dirs = {r[0]: r for r in conn.execute(DIRECTIONS_SQL, p).fetchall()}
    overall = conn.execute(OVERALL_SQL, p).fetchone()
    if overall is None:  # pragma: no cover - an aggregate without GROUP BY always returns one row
        raise RuntimeError("profile aggregate returned no row")
    peers, new_peers, days, first, last = overall
    hours = [0] * 24
    for hour, n in conn.execute(HOURS_SQL, p).fetchall():
        hours[hour] = n

    sent = _direction(dirs.get("sent"), reasons["sent"])
    received = _direction(dirs.get("received"), reasons["received"])
    sent_ok = dirs["sent"][4] if "sent" in dirs else 0
    received_ok = dirs["received"][4] if "received" in dirs else 0
    return {
        "account": {"id": acct[0], "type": acct[1], "status": acct[2], "created_at": acct[3].isoformat()},
        "from": start.isoformat(),
        "to": end.isoformat(),
        "sent": sent,
        "received": received,
        "net_flow": format_minor(received_ok - sent_ok),
        "counterparties": peers,
        "new_counterparties": new_peers,
        "active_days": days,
        "first_payment_at": first.isoformat() if first else None,
        "last_payment_at": last.isoformat() if last else None,
        "sent_by_hour_utc": hours,
    }
