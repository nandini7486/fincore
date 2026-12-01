"""Strict query and path parameter parsing, like the Go API: unknown or
repeated parameters, naive datetimes and oversized windows are refused, not
guessed. Every refusal is an InvalidParameter, answered with 400."""

import re
from datetime import UTC, datetime, timedelta

from starlette.datastructures import QueryParams

from fincore_ai.analytics import Window

FAILURE_PARAMS = frozenset({"from", "to", "bucket"})
PROFILE_PARAMS = frozenset({"from", "to"})
ANOMALY_PARAMS = frozenset({"from", "to", "limit"})
MAX_LIMIT = 500
# Canonical lowercase UUIDs only, as the Go API prints them: no braces, URNs,
# upper case or missing hyphens (Python's uuid.UUID would accept all of those).
ACCOUNT_ID = re.compile(r"^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$")


class InvalidParameter(Exception):
    pass


def check_account_id(account_id: str) -> None:
    if not ACCOUNT_ID.fullmatch(account_id):
        raise InvalidParameter("account_id must be a lowercase UUID.")


def parse_limit(q: QueryParams, default: int = 50) -> int:
    raw = q.get("limit")
    if raw is None:
        return default
    # ASCII digits only: int() would also take "+5", " 5", "5_0" and Unicode digits.
    if not (raw.isascii() and raw.isdigit()) or not 1 <= int(raw) <= MAX_LIMIT:
        raise InvalidParameter(f"limit must be an integer from 1 to {MAX_LIMIT}.")
    return int(raw)


def _parse_time(q: QueryParams, name: str, default: datetime) -> datetime:
    raw = q.get(name)
    if raw is None:
        return default
    try:
        t = datetime.fromisoformat(raw)
    except ValueError:
        raise InvalidParameter(f"{name} must be an ISO 8601 timestamp.") from None
    if t.tzinfo is None:
        raise InvalidParameter(f"{name} must include a time zone (e.g. Z).")
    return t.astimezone(UTC)


def parse_window(
    q: QueryParams, max_days: int, allowed: frozenset[str] = FAILURE_PARAMS, default_days: int = 7
) -> Window:
    unknown = set(q.keys()) - allowed
    if unknown:
        raise InvalidParameter(f"Unknown parameter: {sorted(unknown)[0]}.")
    for key in sorted(allowed):
        if len(q.getlist(key)) > 1:
            raise InvalidParameter(f"{key} may be given only once.")

    end = _parse_time(q, "to", datetime.now(UTC))
    start = _parse_time(q, "from", end - timedelta(days=default_days))
    bucket = q.get("bucket", "day")
    if bucket not in {"hour", "day"}:
        raise InvalidParameter("bucket must be hour or day.")
    if start >= end:
        raise InvalidParameter("from must be before to.")
    span = end - start
    if span > timedelta(days=max_days):
        raise InvalidParameter(f"The window may be at most {max_days} days.")
    if bucket == "hour" and span > timedelta(days=7):
        raise InvalidParameter("Hourly buckets are limited to 7 days.")
    return Window(start=start, end=end, bucket=bucket)
