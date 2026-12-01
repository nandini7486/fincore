"""Anomaly detection: features, model, evaluation and the endpoint.

Unit tests pin each feature on hand-made sequences (including the exact
window edges and "no look-ahead"). The quality tests score the model
against the ground-truth labels of generated history it was not tuned on in
the test (seed 42, 120 users, 60 days), with margins below what it measured.
"""

import itertools
import threading
from datetime import UTC, datetime, timedelta
from typing import Any

import pytest
from conftest import END
from evaluation import evaluate
from fastapi.testclient import TestClient
from prometheus_client import CollectorRegistry

from fincore_ai import anomaly as A
from fincore_ai import app as app_module
from fincore_ai.app import create_app
from fincore_ai.auth import Verifier
from fincore_ai.db import make_pool

T0 = datetime(2026, 6, 1, 6, 0, tzinfo=UTC)  # 11:30 IST
_ids = itertools.count()


def pay(
    sender: str,
    receiver: str,
    amount: int,
    at: datetime,
    status: str = "SUCCESS",
    typ: str = "TRANSFER",
) -> A.Payment:
    return A.Payment(f"p{next(_ids):06d}", typ, sender, receiver, amount, status, at)


def feats(payments: list[A.Payment], start: datetime = T0) -> dict[str, dict[str, float]]:
    return {s.payment.id: s.features for s in A.features(payments, start)}


def history(sender: str = "a", n: int = 10, amount: int = 1000) -> list[A.Payment]:
    """n ordinary daytime transfers to a known contact, one per day."""
    return [pay(sender, "friend", amount, T0 - timedelta(days=n - i)) for i in range(n)]


# --- features ---------------------------------------------------------------


def test_amount_ratio_uses_only_earlier_transfers() -> None:
    h = history(amount=1000)
    big = pay("a", "friend", 32_000, T0)
    f = feats([*h, big])[big.id]
    assert f["amount_ratio"] == 5.0  # log2(32000 / 1000)
    assert f["large_to_new"] == 0.0  # a known payee


def test_amount_ratio_is_zero_until_five_earlier_transfers() -> None:
    h = history(n=4)
    big = pay("a", "friend", 1_000_000, T0)
    assert feats([*h, big])[big.id]["amount_ratio"] == 0.0
    h5 = history(n=5)
    big5 = pay("a", "friend", 1_000_000, T0)
    assert feats([*h5, big5])[big5.id]["amount_ratio"] > 9


def test_large_to_new_needs_a_successful_earlier_payment_to_know_a_payee() -> None:
    h = history()
    failed_first = pay("a", "stranger", 500, T0 - timedelta(hours=1), status="FAILED")
    big = pay("a", "stranger", 16_000, T0)
    f = feats([*h, failed_first, big])[big.id]
    assert f["large_to_new"] == 4.0  # a failed attempt does not make someone a payee
    paid = pay("a", "stranger2", 500, T0 - timedelta(hours=1))
    big2 = pay("a", "stranger2", 16_000, T0)
    assert feats([*h, paid, big2])[big2.id]["large_to_new"] == 0.0


def test_velocity_failures_and_new_peers_over_exactly_ten_minutes() -> None:
    h = history()
    burst = [
        pay("a", f"new{i}", 100, T0 + timedelta(minutes=i), status="FAILED" if i % 2 else "SUCCESS")
        for i in range(10)
    ]
    f = feats([*h, *burst])
    last = f[burst[-1].id]
    # At T0+9m the window (T0-1m, T0+9m] holds all ten.
    assert (last["velocity_10m"], last["failed_10m"], last["new_peers_10m"]) == (10.0, 5.0, 10.0)
    # Exactly 10 minutes later the first one has left the window.
    edge = pay("a", "friend", 100, T0 + timedelta(minutes=10))
    e = feats([*h, *burst, edge])[edge.id]
    assert e["velocity_10m"] == 10.0  # burst[1..9] + this one
    assert e["new_peers_10m"] == 9.0


def test_night_unusual() -> None:
    night = T0.replace(hour=20, minute=30)  # 02:00 IST next day
    h = history()
    p = pay("a", "friend", 1000, night)
    assert feats([*h, p])[p.id]["night_unusual"] == 1.0
    # A habitual night sender is not unusual.
    owl = [pay("b", "friend", 1000, night - timedelta(days=i + 1)) for i in range(10)]
    q = pay("b", "friend", 1000, night)
    assert feats([*owl, q])[q.id]["night_unusual"] == 0.0
    # Nor is a sender without history.
    r = pay("c", "friend", 1000, night)
    assert feats([r])[r.id]["night_unusual"] == 0.0
    # Several payments in the same unusual night are all unusual: the first
    # one does not make the sender a night payer.
    same_night = [pay("a", f"x{i}", 1000, night + timedelta(minutes=20 * i)) for i in range(5)]
    f = feats([*h, *same_night])
    assert [f[x.id]["night_unusual"] for x in same_night] == [1.0] * 5
    # 05:00 IST is no longer night.
    s = pay("a", "friend", 1000, T0.replace(hour=23, minute=30))
    assert feats([*h, s])[s.id]["night_unusual"] == 0.0


def test_inbound_and_drain_count_successful_transfers_within_three_hours() -> None:
    ins = [
        pay("x", "mule", 10_000, T0 - timedelta(hours=2)),
        pay("y", "mule", 10_000, T0 - timedelta(hours=1)),
        pay("z", "mule", 10_000, T0 - timedelta(minutes=5), status="FAILED"),  # not received
        pay("w", "mule", 10_000, T0 - timedelta(hours=3)),  # exactly 3 h: outside
        pay("treasury", "mule", 99_000, T0 - timedelta(minutes=1), typ="TOPUP"),  # not a transfer
    ]
    out = pay("mule", "fresh", 19_000, T0)
    f = feats([*sorted(ins, key=lambda p: p.at), out])[out.id]
    assert f["inbound_3h"] == 2.0 and f["drain_ratio"] == 0.95


def test_no_look_ahead() -> None:
    """A payment's features do not change when later payments are added."""
    base = [*history(), pay("a", "new", 50_000, T0), pay("a", "new2", 100, T0 + timedelta(minutes=1))]
    later = [pay("a", f"n{i}", 100, T0 + timedelta(minutes=2, seconds=i)) for i in range(20)]
    before = feats(base)
    after = feats(base + later)
    assert all(after[k] == v for k, v in before.items())


def test_only_transfers_in_the_window_are_scored() -> None:
    h = history()
    top = pay("treasury", "a", 5000, T0, typ="TOPUP")
    p = pay("a", "friend", 1000, T0)
    assert list(feats([*h, top, p])) == [p.id]


# --- model and reasons ------------------------------------------------------


def test_detect_edge_cases_and_determinism() -> None:
    assert A.detect([]) == []
    one = A.detect(A.features([pay("a", "b", 100, T0)], T0))
    assert len(one) == 1 and one[0].score == 0.0
    data = [*history(n=40), *[pay("a", f"n{i}", 100, T0 + timedelta(seconds=i)) for i in range(12)]]
    first = [(s.payment.id, s.score) for s in A.ranked(A.detect(A.features(data, T0 - timedelta(days=50))))]
    again = [(s.payment.id, s.score) for s in A.ranked(A.detect(A.features(data, T0 - timedelta(days=50))))]
    assert first == again


def test_the_burst_outranks_ordinary_payments_and_says_why() -> None:
    normal = [
        pay(f"u{i % 30}", f"u{(i + 1) % 30}", 1000 + (i * 37) % 500, T0 - timedelta(hours=i))
        for i in range(600)
    ]
    burst = [pay("u3", f"new{i}", 900, T0 + timedelta(seconds=20 * i)) for i in range(12)]
    ranked = A.ranked(
        A.detect(A.features(sorted(normal, key=lambda p: p.at) + burst, T0 - timedelta(days=10)))
    )
    top = ranked[:6]
    assert all(s.payment.sender == "u3" and s.payment.receiver.startswith("new") for s in top)
    last = next(s for s in ranked if s.payment.id == burst[-1].id)
    assert "12 transfers by the sender within 10 minutes" in last.reasons
    assert "12 new counterparties within 10 minutes" in last.reasons


def test_reason_texts() -> None:
    s = A.Scored(
        payment=pay("a", "b", 3_200_000, T0.replace(hour=21)),  # 02:30 IST
        features={
            "amount_ratio": 5.0,
            "large_to_new": 5.0,
            "velocity_10m": 9,
            "failed_10m": 4,
            "new_peers_10m": 6,
            "night_unusual": 1.0,
            "inbound_3h": 4,
            "drain_ratio": 0.97,
        },
        median_before=100_000,
        inbound_amount=3_300_000,
    )
    assert A._reasons(s) == [
        "amount 32000.00 is 32x the sender's median (1000.00)",
        "paid to someone the sender has never paid before",
        "9 transfers by the sender within 10 minutes",
        "4 failed attempts by the sender within 10 minutes",
        "6 new counterparties within 10 minutes",
        "sent at 02:30 IST by a sender who rarely pays at night",
        "received 4 transfers (33000.00) in the past 3 hours and sent 97% of that on",
    ]


# --- evaluation -------------------------------------------------------------


def test_evaluate_by_hand() -> None:
    order = ["a", "x", "b", "y", "z", "c"]
    labels = {"a": "burst", "b": "burst", "c": "odd_hour", "missing": "odd_hour"}
    ev = evaluate(order, labels)
    assert ev.k == 4 and ev.precision_at_k == 0.5 and ev.recall_at_k == 0.5
    assert ev.average_precision == round((1 / 1 + 2 / 3 + 3 / 6) / 4, 4)
    assert ev.recall_by_kind == {"burst": 1.0, "odd_hour": 0.0}
    assert evaluate(order, labels, k=6).recall_at_k == 0.75
    with pytest.raises(ValueError):
        evaluate(order, {})


# --- against generated history (seed 42, ground-truth labels) ---------------


@pytest.fixture(scope="module")
def api(history: dict[str, Any], keys: dict[str, Any]) -> Any:
    app = create_app(make_pool(history["ai"]), Verifier(keys["public_b64"]), CollectorRegistry())
    with TestClient(app) as c:
        yield c


URL = "/v1/analytics/anomalies"
FULL = {"from": (END - timedelta(days=60)).isoformat(), "to": END.isoformat()}


def get(api: TestClient, token: str, **params: Any) -> Any:
    return api.get(URL, params=params, headers={"Authorization": f"Bearer {token}"})


def test_quality_against_ground_truth(api: TestClient, history: dict[str, Any], mint: Any) -> None:
    """Measured 0.71 precision at k, 0.76 AP and 9/10 incidents (ADR 0013)."""
    labels = {lab["payment_id"]: lab["kind"] for lab in history["labels"]["labels"]}
    r = get(api, mint(history["admin"]), limit=500, **FULL)
    assert r.status_code == 200, r.text
    order = [a["payment_id"] for a in r.json()["anomalies"]]
    ev = evaluate(order, labels)
    assert ev.precision_at_k >= 0.65, ev
    assert ev.average_precision >= 0.65, ev
    # Incidents: one flagged payment per (kind, account) leads a reviewer to it.
    top = set(order[: len(labels)])
    incidents: dict[tuple[str, str], bool] = {}
    for lab in history["labels"]["labels"]:
        key = (lab["kind"], lab["account_id"])
        incidents[key] = incidents.get(key, False) or lab["payment_id"] in top
    found = {kind for (kind, _), hit in incidents.items() if hit}
    assert found == set(A_KINDS), incidents
    assert sum(incidents.values()) / len(incidents) >= 0.9, incidents
    # And the model beats chance by far: labels are ~1% of transfers.
    assert ev.precision_at_k > 20 * len(labels) / r.json()["scored"]


A_KINDS = ("burst", "failure_storm", "large_amount", "odd_hour", "rapid_drain")


def test_every_flag_in_the_top_has_a_reason_or_a_high_score(
    api: TestClient, history: dict[str, Any], mint: Any
) -> None:
    body = get(api, mint(history["admin"]), limit=50, **FULL).json()
    with_reasons = sum(1 for a in body["anomalies"] if a["reasons"])
    assert with_reasons >= 40  # explainable: most of the top 50 say why in words


def test_response_shape_order_and_determinism(api: TestClient, history: dict[str, Any], mint: Any) -> None:
    token = mint(history["admin"])
    a = get(api, token, limit=20, **FULL).json()
    b = get(api, token, limit=20, **FULL).json()
    assert a == b
    assert len(a["anomalies"]) == 20 and a["scored"] > 3000
    assert "do not approve, block or reverse" in a["advisory"]
    assert a["model"]["name"] == "isolation_forest" and "drain_ratio" not in a["model"]["features"]
    scores = [x["score"] for x in a["anomalies"]]
    assert scores == sorted(scores, reverse=True) and 0 < scores[-1] <= scores[0] <= 1
    first = a["anomalies"][0]
    assert set(first) == {
        "payment_id", "sender_account_id", "receiver_account_id", "amount",
        "status", "created_at", "score", "reasons", "features",
    }  # fmt: skip
    assert set(first["features"]) == set(A.FEATURES)


def test_nothing_after_the_window_is_read(history: dict[str, Any]) -> None:
    """The endpoint's rows end at `to`, and a payment's features are the same
    whether the data stops at `to` or runs on to the end of the history."""
    import psycopg

    to = END - timedelta(days=20)
    start = to - timedelta(days=20)
    with psycopg.connect(history["ai"]) as conn:
        rows = A.load(conn, start, to, 10**6)
        everything = A.load(conn, start, END, 10**6)
    assert rows and max(p.at for p in rows) < to and len(everything) > len(rows)
    cut = {s.payment.id: s.features for s in A.features(rows, start)}
    full = {s.payment.id: s.features for s in A.features(everything, start)}
    assert cut and all(full[k] == v for k, v in cut.items())


def test_default_window_and_limit(api: TestClient, history: dict[str, Any], mint: Any) -> None:
    body = get(api, mint(history["admin"])).json()
    span = datetime.fromisoformat(body["to"]) - datetime.fromisoformat(body["from"])
    assert span == timedelta(days=7) and len(body["anomalies"]) <= 50


@pytest.mark.parametrize(
    ("params", "fragment"),
    [
        ({"limit": "0"}, "limit"),
        ({"limit": "501"}, "limit"),
        ({"limit": "-1"}, "limit"),
        ({"limit": "+5"}, "limit"),
        ({"limit": " 5"}, "limit"),
        ({"limit": "5_0"}, "limit"),
        ({"limit": "٥"}, "limit"),  # Arabic-Indic five: int() would accept it
        ({"limit": "1e2"}, "limit"),
        ({"bucket": "day"}, "Unknown parameter"),
        ({"from": "2026-01-01T00:00:00"}, "time zone"),
        ({"from": "2025-01-01T00:00:00Z", "to": "2026-01-01T00:00:00Z"}, "at most 92 days"),
    ],
)
def test_invalid_parameters(
    api: TestClient, history: dict[str, Any], mint: Any, params: dict[str, str], fragment: str
) -> None:
    r = get(api, mint(history["admin"]), **params)
    assert r.status_code == 400 and fragment in r.json()["error"]["message"], r.text


def test_repeated_limit_refused(api: TestClient, history: dict[str, Any], mint: Any) -> None:
    r = api.get(URL + "?limit=5&limit=500", headers={"Authorization": f"Bearer {mint(history['admin'])}"})
    assert r.status_code == 400 and "only once" in r.json()["error"]["message"]


def test_admin_only(api: TestClient, history: dict[str, Any], mint: Any) -> None:
    assert api.get(URL).status_code == 401
    assert get(api, mint(history["user"])).status_code == 403


def test_refuses_windows_over_the_row_cap(history: dict[str, Any], keys: dict[str, Any], mint: Any) -> None:
    """Never a silently truncated (and so wrongly scored) window."""
    app = create_app(
        make_pool(history["ai"]), Verifier(keys["public_b64"]), CollectorRegistry(), anomaly_row_cap=1000
    )
    with TestClient(app) as c:
        r = get(c, mint(history["admin"]), **FULL)
        assert r.status_code == 400 and "shorter window" in r.json()["error"]["message"]
        # The first hours of the history: no lookback rows, well under the cap.
        first = END - timedelta(days=60)
        small = {"from": first.isoformat(), "to": (first + timedelta(hours=6)).isoformat()}
        assert get(c, mint(history["admin"]), **small).status_code == 200


def test_window_edges_on_payment_timestamps(api: TestClient, history: dict[str, Any], mint: Any) -> None:
    """`from` inclusive, `to` exclusive, to the microsecond: a window that
    starts and ends exactly on transfers scores exactly the transfers inside."""
    import psycopg

    with psycopg.connect(history["ai"]) as conn:
        rows = [p for p in A.load(conn, END - timedelta(days=30), END, 10**6) if p.type == "TRANSFER"]
    times = sorted({p.at for p in rows})
    start, end = times[len(times) // 2], times[len(times) // 2 + 150]
    want = {p.id for p in rows if start <= p.at < end}
    r = get(api, mint(history["admin"]), limit=500, **{"from": start.isoformat(), "to": end.isoformat()})
    assert r.status_code == 200
    got = {a["payment_id"] for a in r.json()["anomalies"]}
    assert r.json()["scored"] == len(want) and got == want
    assert any(p.at == start for p in rows if p.id in got)
    assert all(p.id not in got for p in rows if p.at == end)


def test_one_ranking_at_a_time_and_no_connection_held_while_scoring(
    history: dict[str, Any], keys: dict[str, Any], mint: Any, monkeypatch: pytest.MonkeyPatch
) -> None:
    """Scoring is CPU and memory heavy: a second ranking gets 503 BUSY instead
    of queueing, and the database connection is back in the pool while scoring
    runs, so the other endpoints are unaffected."""
    started, release = threading.Event(), threading.Event()
    real = app_module.anomalies

    def slow(*args: Any) -> Any:
        started.set()
        release.wait(10)
        return real(*args)

    monkeypatch.setattr(app_module, "anomalies", slow)
    pool = make_pool(history["ai"])
    app = create_app(pool, Verifier(keys["public_b64"]), CollectorRegistry())
    token = mint(history["admin"])
    with TestClient(app) as c:
        first: list[Any] = []
        t = threading.Thread(target=lambda: first.append(get(c, token, **FULL)))
        t.start()
        try:
            assert started.wait(10)
            stats = pool.get_stats()
            assert stats.get("pool_size", 0) == stats.get("pool_available", 0), stats  # nothing checked out
            busy = get(c, token, **FULL)
            assert busy.status_code == 503 and busy.json()["error"]["code"] == "BUSY"
            assert c.get("/readyz").status_code == 200
        finally:
            release.set()
            t.join(30)
        assert first[0].status_code == 200
        assert get(c, token, limit=1, **FULL).status_code == 200  # the lock was released
