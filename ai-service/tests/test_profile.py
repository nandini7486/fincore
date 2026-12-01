"""Account history profiles over generated history (Phase 9b).

A separate database is loaded with the real generator through the real CLI
(`fincorectl seed synthetic`), then every profile field is checked against
an independent computation in plain Python over the raw rows. The anomaly
labels from the same run confirm that the profile surfaces each injected
anomaly.
"""

import json
import math
import os
import secrets
import subprocess
from collections import Counter
from collections.abc import Iterator
from dataclasses import dataclass
from datetime import UTC, datetime, timedelta
from typing import Any

import psycopg
import pytest
from conftest import ADMIN_URL, ROOT, make_user, with_db
from fastapi.testclient import TestClient
from prometheus_client import CollectorRegistry

from fincore_ai.app import create_app
from fincore_ai.auth import Verifier
from fincore_ai.db import make_pool
from fincore_ai.money import format_minor

END = datetime(2026, 11, 1, tzinfo=UTC)
SEED_ARGS = ["-seed", "42", "-users", "120", "-days", "60", "-end", "2026-11-01"]


@dataclass(frozen=True)
class Row:
    sender: str
    receiver: str
    amount: int
    status: str
    reason: str | None
    at: datetime


@pytest.fixture(scope="module")
def history(database: dict[str, str], tmp_path_factory: pytest.TempPathFactory) -> Iterator[dict[str, Any]]:
    name = "fincore_ai_syn_" + secrets.token_hex(4)
    with psycopg.connect(ADMIN_URL, autocommit=True) as admin:
        admin.execute(f'CREATE DATABASE "{name}"')
    owner_url = with_db(ADMIN_URL, name)
    labels_path = tmp_path_factory.mktemp("labels") / "labels.json"
    env = {**os.environ, "DATABASE_URL": owner_url}
    try:
        backend = ROOT / "backend"
        migrate = ["go", "run", "./cmd/migrate", "up"]
        subprocess.run(migrate, cwd=backend, env=env, check=True, capture_output=True)
        out = subprocess.run(
            ["go", "run", "./cmd/fincorectl", "seed", "synthetic", *SEED_ARGS, "-labels", str(labels_path)],
            cwd=backend,
            env=env,
            check=True,
            capture_output=True,
            text=True,
        ).stdout
        assert "the books balance" in out
        with psycopg.connect(owner_url, autocommit=True) as owner:
            owner.execute("SET TimeZone = 'UTC'")
            rows = [
                Row(str(s), str(r), a, st, fr, at)
                for s, r, a, st, fr, at in owner.execute(
                    "SELECT sender_account_id, receiver_account_id, amount, status, failure_reason,"
                    " created_at FROM payments"
                ).fetchall()
            ]
            found = owner.execute("SELECT id, type, status, created_at FROM accounts")
            accounts = {str(i): (t, st, c) for i, t, st, c in found}
            admin_id = make_user(owner, "ADMIN")
            user_id = make_user(owner, "USER")
        yield {
            "ai": with_db(ADMIN_URL, name, database["login"], database["password"]),
            "rows": rows,
            "accounts": accounts,
            "labels": json.loads(labels_path.read_text()),
            "admin": admin_id,
            "user": user_id,
        }
    finally:
        with psycopg.connect(ADMIN_URL, autocommit=True) as admin:
            admin.execute(f'DROP DATABASE IF EXISTS "{name}" WITH (FORCE)')


@pytest.fixture(scope="module")
def api(history: dict[str, Any], keys: dict[str, Any]) -> Iterator[TestClient]:
    app = create_app(make_pool(history["ai"]), Verifier(keys["public_b64"]), CollectorRegistry())
    with TestClient(app) as c:
        yield c


PATH = "/v1/analytics/accounts/"


def bearer(token: str) -> dict[str, str]:
    return {"Authorization": f"Bearer {token}"}


def profile(api: TestClient, token: str, account: str, start: datetime, end: datetime) -> Any:
    q = {"from": start.isoformat(), "to": end.isoformat()}
    return api.get(PATH + account, params=q, headers=bearer(token))


def minor(amount: str) -> int:
    return int(amount.replace(".", ""))


def pdisc(sorted_amounts: list[int], f: float) -> int:
    """PostgreSQL percentile_disc: the first value whose cumulative share >= f."""
    return sorted_amounts[max(0, math.ceil(f * len(sorted_amounts)) - 1)]


def oracle(h: dict[str, Any], account: str, start: datetime, end: datetime) -> dict[str, Any]:
    rows: list[Row] = h["rows"]
    inside = [r for r in rows if start <= r.at < end]
    sent = [r for r in inside if r.sender == account]
    received = [r for r in inside if r.receiver == account]

    def direction(xs: list[Row], peer: str) -> dict[str, Any]:
        if not xs:
            return {
                "attempts": 0,
                "succeeded": 0,
                "failed": 0,
                "failure_rate": 0.0,
                "failure_reasons": {},
                "amount": "0.00",
                "median_amount": None,
                "p95_amount": None,
                "max_amount": None,
                "counterparties": 0,
            }
        amounts = sorted(r.amount for r in xs)
        failed = [r for r in xs if r.status == "FAILED"]
        return {
            "attempts": len(xs),
            "succeeded": len(xs) - len(failed),
            "failed": len(failed),
            "failure_rate": round(len(failed) / len(xs), 4),
            "failure_reasons": dict(Counter(r.reason for r in failed)),
            "amount": format_minor(sum(r.amount for r in xs if r.status == "SUCCESS")),
            "median_amount": format_minor(pdisc(amounts, 0.5)),
            "p95_amount": format_minor(pdisc(amounts, 0.95)),
            "max_amount": format_minor(amounts[-1]),
            "counterparties": len({getattr(r, peer) for r in xs}),
        }

    peers = {r.receiver for r in sent} | {r.sender for r in received}
    before = {r.receiver for r in rows if r.sender == account and r.at < start} | {
        r.sender for r in rows if r.receiver == account and r.at < start
    }
    both = sent + received
    hours = [0] * 24
    for r in sent:
        hours[r.at.hour] += 1
    typ, status, created = h["accounts"][account]
    moved = sum(r.amount for r in received if r.status == "SUCCESS") - sum(
        r.amount for r in sent if r.status == "SUCCESS"
    )
    return {
        "account": {"id": account, "type": typ, "status": status, "created_at": created.isoformat()},
        "from": start.isoformat(),
        "to": end.isoformat(),
        "sent": direction(sent, "receiver"),
        "received": direction(received, "sender"),
        "net_flow": format_minor(moved),
        "counterparties": len(peers),
        "new_counterparties": len(peers - before),
        "active_days": len({r.at.date() for r in both}),
        "first_payment_at": min(r.at for r in both).isoformat() if both else None,
        "last_payment_at": max(r.at for r in both).isoformat() if both else None,
        "sent_by_hour_utc": hours,
    }


def interesting_accounts(h: dict[str, Any]) -> list[str]:
    """The treasury, the busiest receiver, every frozen account, one account
    per anomaly kind and a spread of ordinary ones."""
    rows: list[Row] = h["rows"]
    accounts: dict[str, Any] = h["accounts"]
    busiest = Counter(r.receiver for r in rows).most_common(1)[0][0]
    treasury = next(a for a, (t, _, _) in accounts.items() if t == "TREASURY")
    frozen = [a for a, (_, st, _) in accounts.items() if st == "FROZEN"]
    anomalous = list({lab["kind"]: lab["account_id"] for lab in h["labels"]["labels"]}.values())
    ordinary = sorted(accounts)[::15]
    picked = list(dict.fromkeys([treasury, busiest, *frozen, *anomalous, *ordinary]))
    assert frozen and len(anomalous) == 5, (frozen, anomalous)
    return picked


WINDOWS = [
    (END - timedelta(days=30), END),  # the last month
    (END - timedelta(days=60), END),  # everything
    (END - timedelta(days=45), END - timedelta(days=44, hours=12)),  # half a day
    (datetime(2026, 1, 1, tzinfo=UTC), datetime(2026, 2, 1, tzinfo=UTC)),  # before the history
]


@pytest.mark.parametrize("window", range(len(WINDOWS)))
def test_profile_matches_an_independent_computation(
    api: TestClient, history: dict[str, Any], mint: Any, window: int
) -> None:
    start, end = WINDOWS[window]
    token = mint(history["admin"])
    checked = 0
    for account in interesting_accounts(history):
        r = profile(api, token, account, start, end)
        assert r.status_code == 200, r.text
        assert r.json() == oracle(history, account, start, end), account
        checked += 1
    assert checked >= 12


def test_window_edges_on_payment_timestamps(api: TestClient, history: dict[str, Any], mint: Any) -> None:
    """`from` is inclusive and `to` exclusive, to the microsecond: windows that
    start or end exactly on a payment. Starting on an account's very first
    payment makes every counterparty new."""
    token = mint(history["admin"])
    rows: list[Row] = history["rows"]
    edges = 0
    for account in interesting_accounts(history):
        times = sorted({r.at for r in rows if account in (r.sender, r.receiver)})
        if len(times) < 6:
            continue
        for start, end in [(times[0], times[-1]), (times[1], times[len(times) // 2]), (times[2], times[3])]:
            r = profile(api, token, account, start, end)
            assert r.status_code == 200
            assert r.json() == oracle(history, account, start, end), (account, start, end)
            edges += 1
        first = profile(api, token, account, times[0], END).json()
        assert first["new_counterparties"] == first["counterparties"] > 0
    assert edges >= 30


def test_the_loaded_history_is_substantial(history: dict[str, Any]) -> None:
    rows: list[Row] = history["rows"]
    assert len(rows) > 3000
    assert {r.status for r in rows} == {"SUCCESS", "FAILED"}
    assert {r.reason for r in rows if r.reason} == {"INSUFFICIENT_FUNDS", "ACCOUNT_INACTIVE"}
    assert history["labels"]["seed"] == 42 and len(history["labels"]["digest"]) == 64


def labelled(history: dict[str, Any], kind: str) -> tuple[str, datetime]:
    lab = next(lab for lab in history["labels"]["labels"] if lab["kind"] == kind)
    return lab["account_id"], datetime.fromisoformat(lab["at"])


def test_profile_surfaces_each_anomaly(api: TestClient, history: dict[str, Any], mint: Any) -> None:
    """Over the day of each injected anomaly, the profile shows it."""
    token = mint(history["admin"])

    def day(kind: str) -> dict[str, Any]:
        account, at = labelled(history, kind)
        r = profile(api, token, account, at - timedelta(hours=12), at + timedelta(hours=12))
        assert r.status_code == 200
        body: dict[str, Any] = r.json()
        return body

    storm = day("failure_storm")
    assert storm["sent"]["failure_reasons"].get("INSUFFICIENT_FUNDS", 0) >= 8
    burst = day("burst")
    assert burst["sent"]["attempts"] >= 15 and burst["new_counterparties"] >= 10
    odd = day("odd_hour")
    assert sum(odd["sent_by_hour_utc"][19:23]) >= 3  # 01:00-04:00 IST is 19:30-22:30 UTC
    drain = day("rapid_drain")
    assert drain["received"]["attempts"] >= 3 and drain["sent"]["attempts"] >= 1
    large = day("large_amount")
    month = profile(api, token, labelled(history, "large_amount")[0], END - timedelta(days=60), END).json()
    assert minor(large["sent"]["max_amount"]) >= 8 * minor(month["sent"]["median_amount"])


@pytest.mark.parametrize(
    "bad",
    [
        "00000000-0000-4000-8000-00000000000",  # one digit short
        "00000000-0000-4000-8000-0000000000000",  # one digit long
        "ABCDEF00-0000-4000-8000-000000000000",  # upper case
        "{00000000-0000-4000-8000-000000000000}",
        "urn:uuid:00000000-0000-4000-8000-000000000000",
        "00000000000040008000000000000000",  # no hyphens
        "' OR 1=1 --",
        "x" * 5000,
        "%00",
    ],
)
def test_malformed_account_ids(api: TestClient, history: dict[str, Any], mint: Any, bad: str) -> None:
    r = api.get(PATH + bad, headers=bearer(mint(history["admin"])))
    assert r.status_code == 400, r.text
    err = r.json()["error"]
    assert err["code"] == "INVALID_PARAMETER" and "lowercase UUID" in err["message"]


def test_upper_case_id_is_refused(api: TestClient, history: dict[str, Any], mint: Any) -> None:
    """Not silently resolved (PostgreSQL would match it): one spelling per account."""
    acct = next(a for a in history["accounts"] if any(c.isalpha() for c in a))
    token = mint(history["admin"])
    assert api.get(PATH + acct, headers=bearer(token)).status_code == 200
    assert api.get(PATH + acct.upper(), headers=bearer(token)).status_code == 400


def test_unknown_account_is_404(api: TestClient, history: dict[str, Any], mint: Any) -> None:
    unknown = "00000000-0000-4000-8000-000000000000"
    r = profile(api, mint(history["admin"]), unknown, END - timedelta(days=1), END)
    assert r.status_code == 404 and r.json()["error"]["code"] == "NOT_FOUND"


@pytest.mark.parametrize(
    ("query", "fragment"),
    [
        ("?bucket=day", "Unknown parameter"),  # failures' parameter, not the profile's
        ("?from=2026-01-01T00:00:00Z&to=2026-06-01T00:00:00Z", "at most 92 days"),
        ("?to=2026-01-01T00:00:00", "time zone"),
        ("?from=2026-01-01T00:00:00Z&from=2026-01-02T00:00:00Z", "only once"),
    ],
)
def test_profile_parameters(
    api: TestClient, history: dict[str, Any], mint: Any, query: str, fragment: str
) -> None:
    acct = next(iter(history["accounts"]))
    r = api.get(PATH + acct + query, headers=bearer(mint(history["admin"])))
    assert r.status_code == 400 and fragment in r.json()["error"]["message"], r.text


def test_profile_default_window_is_30_days(api: TestClient, history: dict[str, Any], mint: Any) -> None:
    acct = next(iter(history["accounts"]))
    r = api.get(PATH + acct, headers=bearer(mint(history["admin"])))
    body = r.json()
    span = datetime.fromisoformat(body["to"]) - datetime.fromisoformat(body["from"])
    assert r.status_code == 200 and span == timedelta(days=30)


def test_profile_needs_an_admin(api: TestClient, history: dict[str, Any], mint: Any) -> None:
    acct = next(iter(history["accounts"]))
    assert api.get(PATH + acct).status_code == 401
    r = api.get(PATH + acct, headers=bearer(mint(history["user"])))
    assert r.status_code == 403
    # Authorization is checked before the account: a user cannot probe IDs.
    r = api.get(PATH + "not-a-uuid", headers=bearer(mint(history["user"])))
    assert r.status_code == 403
