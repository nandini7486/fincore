"""Scoring a ranking against ground-truth labels. Used by the quality tests
(and offline experiments); the service itself never sees labels."""

from collections.abc import Sequence
from dataclasses import dataclass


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
