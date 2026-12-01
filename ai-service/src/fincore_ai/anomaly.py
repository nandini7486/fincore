"""Anomaly detection over transfers (Phase 10, ADR 0013). Advisory only.

Each transfer attempt is described by features computed from the sender's
(and receiver's) history *before* it, never after. Baselines (median,
known payees, night habits) start 30 days before the window's `from`, so the
same payment can get slightly different features in a different window, and
the forest is fitted per window: scores rank transfers within one request,
they are not stored verdicts.

  amount_ratio    log2(amount / the sender's median earlier transfer), 0 until
                  the sender has 5 earlier transfers
  large_to_new    amount_ratio (if positive) when the receiver is someone the
                  sender has never paid: a large payment to a new payee
  velocity_10m    the sender's transfers in the last 10 minutes (this one included)
  failed_10m      the sender's FAILED transfers in the last 10 minutes
  new_peers_10m   distinct receivers the sender had never paid, last 10 minutes
  night_unusual   1 if sent 00:00-05:00 IST by a sender who rarely paid at night
                  on earlier days (so several payments in one night all count)
  inbound_3h      transfers the sender received (successfully) in the last 3 hours
  drain_ratio     amount / what the sender received in the last 3 hours (max 2);
                  explanations only, not a model input (too noisy alone)

An Isolation Forest (unsupervised: it needs no labels) ranks the transfers
by how isolated their feature vector is. Counts enter the model as
log(1 + n). Each tree sees up to 4096 transfers: with the default 256, rare
binary signals (a night payment) are usually absent from a tree's sample,
so the tree cannot split on them (ADR 0013 has the measurements). Deterministic rules then say *why*
in words a person can check ("12 transfers in 10 minutes"). The ranking is
the model's; the reasons are plain facts about the payment.
"""

import bisect
import math
from collections import deque
from collections.abc import Iterable, Sequence
from dataclasses import dataclass, field
from datetime import date, datetime, timedelta, timezone
from typing import Any

import numpy as np
from sklearn.ensemble import IsolationForest

from fincore_ai.money import format_minor

IST = timezone(timedelta(hours=5, minutes=30))
FEATURES = (
    "amount_ratio",
    "large_to_new",
    "velocity_10m",
    "failed_10m",
    "new_peers_10m",
    "night_unusual",
    "inbound_3h",
    "drain_ratio",
)
MODEL_FEATURES = tuple(f for f in FEATURES if f != "drain_ratio")
LOG_SCALED = frozenset({"velocity_10m", "failed_10m", "new_peers_10m", "inbound_3h"})
N_ESTIMATORS, MAX_SAMPLES, RANDOM_STATE = 200, 4096, 0
MODEL = {
    "name": "isolation_forest",
    "version": "3",
    "n_estimators": N_ESTIMATORS,
    "max_samples": MAX_SAMPLES,
    "random_state": RANDOM_STATE,
}
LOOKBACK = timedelta(days=30)  # history used for baselines before the scored window
SHORT = timedelta(minutes=10)
INBOUND = timedelta(hours=3)
MIN_HISTORY = 5


@dataclass(frozen=True)
class Payment:
    id: str
    type: str
    sender: str
    receiver: str
    amount: int
    status: str
    at: datetime


@dataclass
class Scored:
    payment: Payment
    features: dict[str, float]
    median_before: int | None
    inbound_amount: int
    score: float = 0.0
    reasons: list[str] = field(default_factory=list)


@dataclass
class _Sender:
    amounts: list[int] = field(default_factory=list)  # earlier attempts, sorted
    peers: set[str] = field(default_factory=set)
    recent: deque[tuple[datetime, bool, str | None]] = field(default_factory=deque)  # (at, failed, new peer)
    night: int = 0  # night transfers on earlier IST days
    night_today: tuple[date | None, int] = (None, 0)  # (IST date, night transfers that day)
    total: int = 0


def _night(at: datetime) -> bool:
    return at.astimezone(IST).hour < 5


def features(payments: Iterable[Payment], start: datetime) -> list[Scored]:
    """Features for every TRANSFER at or after `start`. `payments` must be in
    time order and may begin earlier (the lookback) to build baselines."""
    senders: dict[str, _Sender] = {}
    inbound: dict[str, deque[tuple[datetime, int]]] = {}
    out: list[Scored] = []
    for p in payments:
        if p.type != "TRANSFER":
            continue
        s = senders.setdefault(p.sender, _Sender())
        while s.recent and p.at - s.recent[0][0] >= SHORT:
            s.recent.popleft()
        new_peer = p.receiver not in s.peers
        s.recent.append((p.at, p.status == "FAILED", p.receiver if new_peer else None))
        inb = inbound.setdefault(p.sender, deque())
        while inb and p.at - inb[0][0] >= INBOUND:
            inb.popleft()

        today = p.at.astimezone(IST).date()
        if s.night_today[0] != today:  # a new day: earlier nights become history
            s.night += s.night_today[1]
            s.night_today = (today, 0)

        if p.at >= start:
            median = s.amounts[(len(s.amounts) - 1) // 2] if len(s.amounts) >= MIN_HISTORY else None
            received = sum(a for _, a in inb)
            night = _night(p.at)
            ratio = math.log2(p.amount / median) if median else 0.0
            out.append(
                Scored(
                    payment=p,
                    median_before=median,
                    inbound_amount=received,
                    features={
                        "amount_ratio": ratio,
                        "large_to_new": max(ratio, 0.0) if new_peer else 0.0,
                        "velocity_10m": float(len(s.recent)),
                        "failed_10m": float(sum(1 for _, failed, _ in s.recent if failed)),
                        "new_peers_10m": float(len({peer for _, _, peer in s.recent if peer})),
                        "night_unusual": 1.0
                        if night and s.total >= MIN_HISTORY and s.night / s.total < 0.05
                        else 0.0,
                        "inbound_3h": float(len(inb)),
                        "drain_ratio": min(p.amount / received, 2.0) if received else 0.0,
                    },
                )
            )

        bisect.insort(s.amounts, p.amount)
        s.total += 1
        s.night_today = (today, s.night_today[1] + _night(p.at))
        if p.status == "SUCCESS":
            s.peers.add(p.receiver)
            inbound.setdefault(p.receiver, deque()).append((p.at, p.amount))
    return out


def _reasons(x: Scored) -> list[str]:
    f, p, r = x.features, x.payment, []
    if f["amount_ratio"] >= 3 and x.median_before:
        r.append(
            f"amount {format_minor(p.amount)} is {2 ** f['amount_ratio']:.0f}x the sender's median "
            f"({format_minor(x.median_before)})"
        )
    if f["large_to_new"] >= 3:
        r.append("paid to someone the sender has never paid before")
    if f["velocity_10m"] >= 8:
        r.append(f"{f['velocity_10m']:.0f} transfers by the sender within 10 minutes")
    if f["failed_10m"] >= 3:
        r.append(f"{f['failed_10m']:.0f} failed attempts by the sender within 10 minutes")
    if f["new_peers_10m"] >= 5:
        r.append(f"{f['new_peers_10m']:.0f} new counterparties within 10 minutes")
    if f["night_unusual"]:
        r.append(f"sent at {p.at.astimezone(IST):%H:%M} IST by a sender who rarely pays at night")
    if f["inbound_3h"] >= 3 and f["drain_ratio"] >= 0.8:
        r.append(
            f"received {f['inbound_3h']:.0f} transfers ({format_minor(x.inbound_amount)}) "
            f"in the past 3 hours and sent {min(f['drain_ratio'], 1):.0%} of that on"
        )
    return r


def _model_value(name: str, v: float) -> float:
    return math.log1p(v) if name in LOG_SCALED else v


def detect(scored: list[Scored], random_state: int = RANDOM_STATE) -> list[Scored]:
    """Fit the Isolation Forest on these transfers and score them (higher is
    more anomalous), in place. Deterministic for the same input."""
    if not scored:
        return scored
    x = np.array([[_model_value(k, s.features[k]) for k in MODEL_FEATURES] for s in scored], dtype=np.float64)
    if len(scored) < 2:
        raw = np.zeros(1)
    else:
        forest = IsolationForest(
            n_estimators=N_ESTIMATORS, max_samples=min(MAX_SAMPLES, len(scored)), random_state=random_state
        )
        forest.fit(x)
        raw = -forest.score_samples(x)  # in (0, 1]: higher is more isolated
    for s, v in zip(scored, raw, strict=True):
        s.score = round(float(v), 6)
        s.reasons = _reasons(s)
    return scored


def ranked(scored: Sequence[Scored]) -> list[Scored]:
    """Most anomalous first; ties broken by payment ID, so the order is stable."""
    return sorted(scored, key=lambda s: (-s.score, s.payment.id))


@dataclass(frozen=True)
class Evaluation:
    labelled: int
    k: int
    precision_at_k: float
    recall_at_k: float
    average_precision: float
    recall_by_kind: dict[str, float]


def evaluate(order: Sequence[str], labels: dict[str, str], k: int | None = None) -> Evaluation:
    """Score a ranking (payment IDs, most anomalous first) against ground
    truth labels {payment_id: kind}. Labels for payments outside the ranking
    count as missed. k defaults to the number of labels."""
    if not labels:
        raise ValueError("no labels to evaluate against")
    k = len(labels) if k is None else k
    hits, ap_sum = 0, 0.0
    for i, pid in enumerate(order, start=1):
        if pid in labels:
            hits += 1
            ap_sum += hits / i
    top = set(order[:k])
    found = [pid for pid in labels if pid in top]
    kinds: dict[str, list[int]] = {}
    for pid, kind in labels.items():
        kinds.setdefault(kind, [0, 0])
        kinds[kind][1] += 1
        if pid in top:
            kinds[kind][0] += 1
    return Evaluation(
        labelled=len(labels),
        k=k,
        precision_at_k=round(len(found) / k, 4) if k else 0.0,
        recall_at_k=round(len(found) / len(labels), 4),
        average_precision=round(ap_sum / len(labels), 4),
        recall_by_kind={kind: round(h / n, 4) for kind, (h, n) in sorted(kinds.items())},
    )


ROWS_SQL = """
SELECT id::text, type, sender_account_id::text, receiver_account_id::text, amount, status, created_at
FROM ai_payments
WHERE created_at >= %(lookback)s AND created_at < %(end)s
ORDER BY created_at, id
LIMIT %(cap)s
"""


class WindowTooLarge(Exception):
    pass


def load(conn: Any, start: datetime, end: datetime, cap: int) -> list[Payment]:
    """Payments from LOOKBACK before start up to end, in time order. Refuses
    (WindowTooLarge) rather than silently truncating past `cap` rows."""
    rows = conn.execute(ROWS_SQL, {"lookback": start - LOOKBACK, "end": end, "cap": cap + 1}).fetchall()
    if len(rows) > cap:
        raise WindowTooLarge(f"more than {cap} payments in the window and its {LOOKBACK.days}-day lookback")
    return [Payment(*r) for r in rows]


def anomalies(payments: list[Payment], start: datetime, end: datetime, limit: int) -> dict[str, Any]:
    """Score the transfers in [start, end) of `payments` (from load) and return the top `limit`."""
    scored = detect(features(payments, start))
    top = ranked(scored)[:limit]
    return {
        "from": start.isoformat(),
        "to": end.isoformat(),
        "advisory": "Scores rank transfers for human review. They do not approve, block or reverse anything.",
        "model": {**MODEL, "features": list(MODEL_FEATURES), "lookback_days": LOOKBACK.days},
        "scored": len(scored),
        "anomalies": [
            {
                "payment_id": s.payment.id,
                "sender_account_id": s.payment.sender,
                "receiver_account_id": s.payment.receiver,
                "amount": format_minor(s.payment.amount),
                "status": s.payment.status,
                "created_at": s.payment.at.isoformat(),
                "score": s.score,
                "reasons": s.reasons,
                "features": {k: round(v, 4) for k, v in s.features.items()},
            }
            for s in top
        ],
    }
