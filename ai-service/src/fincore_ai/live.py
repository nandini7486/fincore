"""Live scoring: each payment, as it happens, from NATS JetStream (ADR 0018).

The Go worker publishes every successful transfer to the FINCORE_EVENTS
stream. This service reads them through its durable consumer, ai-scorer, and
checks each against the sender's last 30 days with the same rules that
explain the anomaly ranking (ADR 0013). A payment that trips a rule is kept
in a short in-memory list for an admin (GET /v1/analytics/live), logged and
counted. Like everything here it is advisory: nothing is blocked or stored.

The message is a pointer, not the truth: the payment is read again from the
database, and a message that does not match it is refused. Delivery is at
least once, so a payment seen twice is scored once.
"""

import asyncio
import contextlib
import json
import logging
import re
import threading
from collections import OrderedDict, deque
from collections.abc import Callable
from dataclasses import dataclass
from datetime import UTC, datetime
from typing import Any, Protocol

import nats
import nats.errors
import nats.js.errors
import psycopg
from prometheus_client import CollectorRegistry, Counter, Gauge
from psycopg_pool import ConnectionPool, PoolTimeout

from fincore_ai.anomaly import LOOKBACK, Payment, _reasons, features

log = logging.getLogger("fincore_ai")

STREAM = "FINCORE_EVENTS"
CONSUMER = "ai-scorer"
API_PREFIX = "events.api"  # the imports in devops/docker/nats/nats.conf
INBOX_PREFIX = "_INBOX_ai"
SUBJECT = "fincore.events.payment.succeeded"
UUID = re.compile(r"^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$")
DATA_KEYS = {
    "payment_id",
    "type",
    "sender_account_id",
    "receiver_account_id",
    "amount_minor",
    "currency",
    "initiated_by_user_id",
}
ENVELOPE_KEYS = {"schema", "id", "type", "occurred_at", "data"}
MAX_MESSAGE = 64 * 1024
RECENT = 200  # flagged payments kept for GET /v1/analytics/live
SEEN = 10_000  # payment IDs remembered to drop redeliveries
HISTORY_CAP = 20_000  # rows of one sender's lookback; more is refused, never truncated


class InvalidEvent(Exception):
    """The message is not a payment event this service can trust."""


@dataclass(frozen=True)
class Event:
    id: str
    payment_id: str
    sender: str
    receiver: str
    amount: int


def parse(data: bytes) -> Event:
    """A strict reading of the envelope stream.Envelope writes (schema 1)."""
    if len(data) > MAX_MESSAGE:
        raise InvalidEvent("message too large")
    try:
        env = json.loads(data)
    except (ValueError, UnicodeDecodeError):
        raise InvalidEvent("not JSON") from None
    if not isinstance(env, dict) or set(env) != ENVELOPE_KEYS:
        raise InvalidEvent("unexpected envelope fields")
    if env["schema"] != 1 or isinstance(env["schema"], bool):
        raise InvalidEvent("unknown schema")
    if env["type"] != "payment.succeeded":
        raise InvalidEvent("not a payment event")
    d = env["data"]
    if not isinstance(d, dict) or set(d) != DATA_KEYS:
        raise InvalidEvent("unexpected payment fields")
    ids = [env["id"], d["payment_id"], d["sender_account_id"], d["receiver_account_id"]]
    if not all(isinstance(v, str) and UUID.fullmatch(v) for v in ids):
        raise InvalidEvent("bad ID")
    amount = d["amount_minor"]
    if type(amount) is not int or amount <= 0:
        raise InvalidEvent("bad amount")
    if d["type"] != "TRANSFER" or d["currency"] != "INR":
        raise InvalidEvent("not an INR transfer")
    return Event(env["id"], d["payment_id"], d["sender_account_id"], d["receiver_account_id"], amount)


PAYMENT_SQL = """
SELECT id::text, type, sender_account_id::text, receiver_account_id::text, amount, status, created_at
FROM ai_payments WHERE id = %(id)s
"""

HISTORY_SQL = """
SELECT id::text, type, sender_account_id::text, receiver_account_id::text, amount, status, created_at
FROM ai_payments
WHERE (sender_account_id = %(acct)s OR receiver_account_id = %(acct)s)
  AND created_at >= %(lookback)s AND created_at <= %(at)s
ORDER BY created_at, id
LIMIT %(cap)s
"""


@dataclass(frozen=True)
class Result:
    payment: Payment
    reasons: list[str]
    scored_at: datetime

    @property
    def flagged(self) -> bool:
        return bool(self.reasons)

    def to_json(self) -> dict[str, Any]:
        p = self.payment
        return {
            "payment_id": p.id,
            "sender_account_id": p.sender,
            "receiver_account_id": p.receiver,
            "amount_minor": p.amount,
            "created_at": p.at.isoformat(),
            "scored_at": self.scored_at.isoformat(),
            "reasons": self.reasons,
        }


def score(conn: Any, ev: Event) -> Result:
    """Score one transfer with the sender's history up to and including it."""
    row = conn.execute(PAYMENT_SQL, {"id": ev.payment_id}).fetchone()
    if row is None:
        raise InvalidEvent("no such payment")
    p = Payment(*row)
    if (p.type, p.status, p.sender, p.receiver, p.amount) != (
        "TRANSFER",
        "SUCCESS",
        ev.sender,
        ev.receiver,
        ev.amount,
    ):
        raise InvalidEvent("message does not match the payment")
    # The sender's payments both ways: their own sending history and what
    # they received (for the "passed money straight on" rule).
    rows = conn.execute(
        HISTORY_SQL, {"acct": p.sender, "lookback": p.at - LOOKBACK, "at": p.at, "cap": HISTORY_CAP + 1}
    ).fetchall()
    if len(rows) > HISTORY_CAP:
        raise InvalidEvent("sender history too large to score")
    history = [Payment(*r) for r in rows]
    for s in features(history, p.at):
        if s.payment.id == p.id:
            return Result(p, _reasons(s), datetime.now(UTC))
    raise InvalidEvent("payment missing from its own history")


class Message(Protocol):
    data: bytes

    async def ack(self) -> None: ...
    async def nak(self, delay: float | None = None) -> None: ...
    async def term(self) -> None: ...


class Live:
    """Reads the stream, scores, and keeps the recent flags. One per process;
    the flagged list is per process (an admin view, not a record)."""

    def __init__(
        self,
        pool: ConnectionPool,
        registry: CollectorRegistry,
        url: str,
        user: str,
        password: str,
        clock: Callable[[], datetime] = lambda: datetime.now(UTC),
    ) -> None:
        self.pool, self.url, self.user, self.password = pool, url, user, password
        self._lock = threading.Lock()
        self._recent: deque[Result] = deque(maxlen=RECENT)
        self._seen: OrderedDict[str, None] = OrderedDict()
        self.connected = False
        self.events = Counter(
            "fincore_ai_live_events_total",
            "Payment events read from NATS, by result: clean, flagged, duplicate, invalid, error (retried).",
            ["result"],
            registry=registry,
        )
        for r in ("clean", "flagged", "duplicate", "invalid", "error"):
            self.events.labels(r)
        self.pending = Gauge(
            "fincore_ai_live_pending_events",
            "Payment events waiting for the AI service in NATS (not yet delivered or not yet acknowledged).",
            registry=registry,
        )
        self.up = Gauge(
            "fincore_ai_live_connected", "1 if the live scorer is reading from NATS.", registry=registry
        )

    def recent(self) -> dict[str, Any]:
        with self._lock:
            flagged = [r.to_json() for r in reversed(self._recent)]
        return {"connected": self.connected, "flagged": flagged}

    def _first_time(self, payment_id: str) -> bool:
        with self._lock:
            if payment_id in self._seen:
                return False
            self._seen[payment_id] = None
            if len(self._seen) > SEEN:
                self._seen.popitem(last=False)
            return True

    def _forget(self, payment_id: str) -> None:
        with self._lock:
            self._seen.pop(payment_id, None)

    def _score(self, ev: Event) -> Result:
        with self.pool.connection() as conn:
            return score(conn, ev)

    async def handle(self, msg: Message) -> str:
        """Score one message and settle it: ack, nak (retry later) or term
        (never deliver again). Returns the result counted."""
        try:
            ev = parse(msg.data)
        except InvalidEvent as e:
            log.warning("live scoring: refused a message: %s", e)
            return await self._settle(msg, "invalid")
        if not self._first_time(ev.payment_id):
            return await self._settle(msg, "duplicate")
        try:
            res = await asyncio.to_thread(self._score, ev)
        except InvalidEvent as e:
            log.warning("live scoring: refused event %s: %s", ev.id, e)
            return await self._settle(msg, "invalid")
        except (PoolTimeout, psycopg.OperationalError) as e:
            self._forget(ev.payment_id)
            log.warning("live scoring: database unavailable, will retry: %s", e)
            return await self._settle(msg, "error", delay=5)
        except Exception:
            self._forget(ev.payment_id)
            log.exception("live scoring failed for event %s", ev.id)
            return await self._settle(msg, "error", delay=30)
        if res.flagged:
            with self._lock:
                self._recent.append(res)
            log.warning(
                "live scoring: payment flagged for review",
                extra={"payment_id": res.payment.id, "reasons": res.reasons},
            )
            return await self._settle(msg, "flagged")
        return await self._settle(msg, "clean")

    async def _settle(self, msg: Message, result: str, delay: float | None = None) -> str:
        if result == "invalid":
            await msg.term()
        elif result == "error":
            await msg.nak(delay=delay)
        else:
            await msg.ack()
        self.events.labels(result).inc()
        return result

    async def run(self, stop: asyncio.Event) -> None:
        """Read until stop is set, reconnecting (and waiting for the worker to
        create the stream) as needed. Stopping never waits on NATS: a
        connection attempt or a fetch in progress is cancelled (a message being
        scored is then delivered again later)."""
        stopped = asyncio.create_task(stop.wait())
        try:
            while not stop.is_set():
                session = asyncio.create_task(self._session(stop))
                await asyncio.wait({session, stopped}, return_when=asyncio.FIRST_COMPLETED)
                if not session.done():
                    session.cancel()
                    with contextlib.suppress(asyncio.CancelledError, Exception):
                        await session
                    return
                if (e := session.exception()) is not None and not stop.is_set():
                    log.warning("live scoring: not reading from NATS, retrying: %s", e)
                with contextlib.suppress(TimeoutError):
                    await asyncio.wait_for(asyncio.shield(stopped), timeout=2)
        finally:
            stopped.cancel()

    async def _session(self, stop: asyncio.Event) -> None:
        nc = None
        try:
            nc = await nats.connect(
                self.url,
                user=self.user or None,
                password=self.password or None,
                name="fincore-ai",
                inbox_prefix=INBOX_PREFIX,  # the only replies nats.conf lets this user read
                connect_timeout=5,
                max_reconnect_attempts=-1,
                reconnect_time_wait=1,
                allow_reconnect=True,
            )
            js = nc.jetstream(prefix=API_PREFIX)
            sub = await js.pull_subscribe_bind(durable=CONSUMER, stream=STREAM)
            await self._read(sub, stop)
        finally:
            self.connected = False
            self.up.set(0)
            if nc is not None:
                with contextlib.suppress(Exception):  # closing a broken connection
                    await nc.close()

    async def _read(self, sub: Any, stop: asyncio.Event) -> None:
        info_due = 0.0
        loop = asyncio.get_running_loop()
        while not stop.is_set():
            if loop.time() >= info_due:
                info = await sub.consumer_info()  # also proves the consumer exists
                self.pending.set((info.num_pending or 0) + (info.num_ack_pending or 0))
                info_due = loop.time() + 10
                if not self.connected:
                    log.info("live scoring: reading payments from NATS")
                self.connected = True
                self.up.set(1)
            try:
                msgs = await sub.fetch(batch=16, timeout=1)
            except nats.errors.TimeoutError:
                continue
            for m in msgs:
                await self.handle(m)
