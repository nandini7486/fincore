"""Live scoring from NATS (ADR 0018).

- parse: every field of the envelope is checked; anything else is refused.
- handle: how each outcome settles the message (ack, nak with a delay, term).
- score: against generated history, the live answer for a payment equals the
  ranking rules run over everyone's payments, and a message that does not
  match the database is refused.
- end to end: a real nats-server with the real nats.conf; the service binds
  only through the imports the AI account is given.
"""

import asyncio
import json
import os
import pathlib
import random
import secrets
import socket
import subprocess
import time
import uuid
from collections.abc import Iterator
from dataclasses import dataclass, field
from datetime import UTC, datetime, timedelta
from typing import Any

import nats
import psycopg
import pytest
from conftest import ROOT
from fastapi.testclient import TestClient
from prometheus_client import CollectorRegistry
from psycopg_pool import PoolTimeout

from fincore_ai import anomaly as A
from fincore_ai import live as L
from fincore_ai.app import create_app
from fincore_ai.auth import Verifier
from fincore_ai.db import make_pool


def uid() -> str:
    return str(uuid.uuid4())


def envelope(**over: Any) -> dict[str, Any]:
    data = {
        "payment_id": uid(),
        "type": "TRANSFER",
        "sender_account_id": uid(),
        "receiver_account_id": uid(),
        "amount_minor": 2500,
        "currency": "INR",
        "initiated_by_user_id": uid(),
    }
    data.update(over.pop("data", {}))
    env = {
        "schema": 1,
        "id": uid(),
        "type": "payment.succeeded",
        "occurred_at": "2026-12-04T10:00:00Z",
        "data": data,
    }
    env.update(over)
    return env


def raw(env: Any) -> bytes:
    return json.dumps(env).encode()


# --- parse ------------------------------------------------------------------


def test_parse_accepts_what_the_worker_writes() -> None:
    env = envelope()
    ev = L.parse(raw(env))
    assert ev == L.Event(
        env["id"],
        env["data"]["payment_id"],
        env["data"]["sender_account_id"],
        env["data"]["receiver_account_id"],
        2500,
    )


def _without(key: str) -> dict[str, Any]:
    e = envelope()
    del e[key]
    return e


def _data_without(key: str) -> dict[str, Any]:
    e = envelope()
    del e["data"][key]
    return e


BAD: dict[str, bytes] = {
    "not json": b"{nope",
    "not utf-8": b"\xff\xfe",
    "an array": b"[1]",
    "a string": b'"x"',
    "too large": raw(envelope()) + b" " * L.MAX_MESSAGE,  # valid JSON, only too big
    "extra field": raw(envelope(extra=1)),
    "missing id": raw(_without("id")),
    "missing data": raw(_without("data")),
    "schema 2": raw(envelope(schema=2)),
    "schema true": raw(envelope(schema=True)),
    "schema string": raw(envelope(schema="1")),
    "top-up event": raw(envelope(type="topup.succeeded")),
    "top-up payment": raw(envelope(data={"type": "TOPUP"})),
    "other currency": raw(envelope(data={"currency": "USD"})),
    "extra data field": raw(envelope(data={"email": "a@example.com"})),
    "missing amount": raw(_data_without("amount_minor")),
    "data not an object": raw(envelope() | {"data": [1]}),
    "zero amount": raw(envelope(data={"amount_minor": 0})),
    "negative amount": raw(envelope(data={"amount_minor": -1})),
    "float amount": raw(envelope(data={"amount_minor": 25.0})),
    "bool amount": raw(envelope(data={"amount_minor": True})),
    "string amount": raw(envelope(data={"amount_minor": "2500"})),
    "bad event id": raw(envelope(id="e1")),
    "upper-case id": raw(envelope(data={"payment_id": uid().upper()})),
    "id with newline": raw(envelope(data={"sender_account_id": uid() + "\n"})),
    "id not a string": raw(envelope(data={"receiver_account_id": 7})),
}


@pytest.mark.parametrize("name", list(BAD))
def test_parse_refuses(name: str) -> None:
    with pytest.raises(L.InvalidEvent):
        L.parse(BAD[name])


# --- handle -----------------------------------------------------------------


@dataclass
class Msg:
    data: bytes
    settled: list[tuple[str, float | None]] = field(default_factory=list)

    async def ack(self) -> None:
        self.settled.append(("ack", None))

    async def nak(self, delay: float | None = None) -> None:
        self.settled.append(("nak", delay))

    async def term(self) -> None:
        self.settled.append(("term", None))


def payment(ev: L.Event) -> A.Payment:
    return A.Payment(
        ev.payment_id, "TRANSFER", ev.sender, ev.receiver, ev.amount, "SUCCESS", datetime.now(UTC)
    )


def make_live(score: Any) -> L.Live:
    lv = L.Live(None, CollectorRegistry(), "nats://127.0.0.1:1", "", "")  # type: ignore[arg-type]
    lv._score = score  # type: ignore[method-assign]
    return lv


def counts(lv: L.Live) -> dict[str, float]:
    return {
        r: lv.events.labels(r)._value.get() for r in ("clean", "flagged", "duplicate", "invalid", "error")
    }


def run(coro: Any) -> Any:
    return asyncio.run(coro)


def test_handle_outcomes() -> None:
    reasons: dict[str, list[str]] = {}
    failures: dict[str, Exception] = {}

    def score(ev: L.Event) -> L.Result:
        if ev.payment_id in failures:
            raise failures.pop(ev.payment_id)
        return L.Result(payment(ev), reasons.get(ev.payment_id, []), datetime.now(UTC))

    lv = make_live(score)
    clean, flagged = envelope(), envelope()
    reasons[flagged["data"]["payment_id"]] = ["12 transfers by the sender within 10 minutes"]

    m = Msg(raw(clean))
    assert run(lv.handle(m)) == "clean" and m.settled == [("ack", None)]
    m = Msg(raw(flagged))
    assert run(lv.handle(m)) == "flagged" and m.settled == [("ack", None)]
    # Seen before (redelivered after a lost ack): acknowledged, not rescored.
    m = Msg(raw(clean))
    assert run(lv.handle(m)) == "duplicate" and m.settled == [("ack", None)]
    # Garbage is never delivered again.
    m = Msg(b"{nope")
    assert run(lv.handle(m)) == "invalid" and m.settled == [("term", None)]
    # The database says the message is wrong: never again either.
    bad = envelope()
    failures[bad["data"]["payment_id"]] = L.InvalidEvent("message does not match the payment")
    m = Msg(raw(bad))
    assert run(lv.handle(m)) == "invalid" and m.settled == [("term", None)]
    # The database is down: retry soon, and the payment is not marked seen.
    down = envelope()
    failures[down["data"]["payment_id"]] = PoolTimeout("no connection")
    m = Msg(raw(down))
    assert run(lv.handle(m)) == "error" and m.settled == [("nak", 5)]
    m = Msg(raw(down))
    assert run(lv.handle(m)) == "clean", "a retried payment was dropped as a duplicate"
    # A bug: retry much later, also not marked seen.
    boom = envelope()
    failures[boom["data"]["payment_id"]] = RuntimeError("bug")
    m = Msg(raw(boom))
    assert run(lv.handle(m)) == "error" and m.settled == [("nak", 30)]
    m = Msg(raw(boom))
    assert run(lv.handle(m)) == "clean"
    failures[(op := envelope())["data"]["payment_id"]] = psycopg.OperationalError("gone")
    m = Msg(raw(op))
    assert run(lv.handle(m)) == "error" and m.settled == [("nak", 5)]

    assert counts(lv) == {"clean": 3, "flagged": 1, "duplicate": 1, "invalid": 2, "error": 3}
    recent = lv.recent()
    assert recent["connected"] is False
    assert [f["payment_id"] for f in recent["flagged"]] == [flagged["data"]["payment_id"]]
    assert recent["flagged"][0]["reasons"] == ["12 transfers by the sender within 10 minutes"]


def test_memory_is_bounded() -> None:
    lv = make_live(lambda ev: L.Result(payment(ev), ["r"], datetime.now(UTC)))
    first = envelope()
    run(lv.handle(Msg(raw(first))))
    for _ in range(L.SEEN + 5):
        run(lv.handle(Msg(raw(envelope()))))
    assert len(lv.recent()["flagged"]) == L.RECENT
    assert len(lv._seen) == L.SEEN
    # The oldest was forgotten: a very late redelivery is scored again
    # (harmless: scoring has no side effect but this list).
    assert run(lv.handle(Msg(raw(first)))) == "flagged"


# --- score against the database -----------------------------------------------


@pytest.fixture(scope="module")
def payments(history: dict[str, Any]) -> list[A.Payment]:
    with psycopg.connect(history["ai"]) as conn:
        rows = conn.execute(
            "SELECT id::text, type, sender_account_id::text, receiver_account_id::text, amount, status,"
            " created_at FROM ai_payments ORDER BY created_at, id"
        ).fetchall()
    return [A.Payment(*r) for r in rows]


def event_for(p: A.Payment) -> L.Event:
    return L.Event(uid(), p.id, p.sender, p.receiver, p.amount)


def test_live_reasons_equal_the_rules_over_everyone(
    history: dict[str, Any], payments: list[A.Payment]
) -> None:
    """The live query reads only the sender's own payments (both ways). For
    each sampled transfer that must give exactly the reasons the rules give
    with every account's payments in the same 30 days."""
    labelled = {lab["payment_id"] for lab in history["labels"]["labels"]}
    transfers = [p for p in payments if p.type == "TRANSFER" and p.status == "SUCCESS"]
    rng = random.Random(7)  # noqa: S311 (a sample, not a secret)
    sample = [p for p in transfers if p.id in labelled] + rng.sample(transfers, 150)
    flagged_labelled = 0
    with psycopg.connect(history["ai"]) as conn:
        for p in sample:
            res = L.score(conn, event_for(p))
            window = [q for q in payments if p.at - A.LOOKBACK <= q.at <= p.at]
            want = next(s for s in A.features(window, p.at) if s.payment.id == p.id)
            assert res.reasons == A._reasons(want), p.id
            assert res.payment == p
            flagged_labelled += p.id in labelled and res.flagged
    # The rules catch most planted anomalies one at a time, as they happen
    # (the forest is not used live: it ranks a whole window).
    n_labelled = len([p for p in sample if p.id in labelled])
    assert n_labelled > 20
    assert flagged_labelled / n_labelled > 0.5, (flagged_labelled, n_labelled)


def test_score_refuses_messages_the_database_contradicts(
    history: dict[str, Any], payments: list[A.Payment]
) -> None:
    ok = next(p for p in payments if p.type == "TRANSFER" and p.status == "SUCCESS")
    failed = next(p for p in payments if p.status == "FAILED")
    topup = next(p for p in payments if p.type == "TOPUP")
    other = next(p for p in payments if p.type == "TRANSFER" and p.sender != ok.sender)
    cases = {
        "no such payment": L.Event(uid(), uid(), ok.sender, ok.receiver, ok.amount),
        "wrong amount": L.Event(uid(), ok.id, ok.sender, ok.receiver, ok.amount + 1),
        "wrong sender": L.Event(uid(), ok.id, other.sender, ok.receiver, ok.amount),
        "wrong receiver": L.Event(uid(), ok.id, ok.sender, other.sender, ok.amount),
        "a failed payment": event_for(failed),
        "a top-up": event_for(topup),
    }
    with psycopg.connect(history["ai"]) as conn:
        for name, ev in cases.items():
            with pytest.raises(L.InvalidEvent):
                L.score(conn, ev)
                pytest.fail(name)
        assert L.score(conn, event_for(ok)).payment.id == ok.id


def test_history_cap_refuses_rather_than_truncates(
    history: dict[str, Any], payments: list[A.Payment], monkeypatch: pytest.MonkeyPatch
) -> None:
    busiest: dict[str, int] = {}
    for p in payments:
        if p.type == "TRANSFER":
            busiest[p.sender] = busiest.get(p.sender, 0) + 1
    sender = max(busiest, key=lambda s: busiest[s])
    last = [p for p in payments if p.sender == sender and p.type == "TRANSFER" and p.status == "SUCCESS"][-1]
    monkeypatch.setattr(L, "HISTORY_CAP", 3)
    with psycopg.connect(history["ai"]) as conn, pytest.raises(L.InvalidEvent, match="too large"):
        L.score(conn, event_for(last))


# --- end to end with NATS -------------------------------------------------------


@pytest.fixture(scope="session")
def nats_server_bin(tmp_path_factory: pytest.TempPathFactory) -> pathlib.Path:
    """nats-server built from the version in backend/go.mod."""
    out = tmp_path_factory.mktemp("bin") / "nats-server"
    subprocess.run(
        ["go", "build", "-o", str(out), "github.com/nats-io/nats-server/v2"],
        cwd=ROOT / "backend",
        check=True,
        capture_output=True,
    )
    return out


def free_port() -> int:
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return int(s.getsockname()[1])


@dataclass
class Server:
    url: str
    worker: str
    ai: str
    proc: subprocess.Popen[bytes]


@pytest.fixture
def nats_server(nats_server_bin: pathlib.Path, tmp_path: pathlib.Path) -> Iterator[Server]:
    """The real nats.conf, moved to a free port and a temporary store."""
    conf = (ROOT / "devops/docker/nats/nats.conf").read_text()
    port = free_port()
    conf = conf.replace("listen: 0.0.0.0:4222", f"listen: 127.0.0.1:{port}")
    conf = conf.replace("http: 127.0.0.1:8222", f"http: 127.0.0.1:{free_port()}")
    conf = conf.replace("store_dir: /data", f"store_dir: {tmp_path / 'js'}")
    path = tmp_path / "nats.conf"
    path.write_text(conf)
    worker, ai = secrets.token_urlsafe(12), secrets.token_urlsafe(12)
    env = {**os.environ, "NATS_WORKER_PASSWORD": worker, "NATS_AI_PASSWORD": ai}
    proc = subprocess.Popen([str(nats_server_bin), "-c", str(path)], env=env)  # noqa: S603
    deadline = time.monotonic() + 10
    while time.monotonic() < deadline:
        with socket.socket() as s:
            if s.connect_ex(("127.0.0.1", port)) == 0:
                break
        time.sleep(0.05)
    try:
        yield Server(f"nats://127.0.0.1:{port}", worker, ai, proc)
    finally:
        proc.terminate()
        proc.wait(10)


async def provision(srv: Server) -> Any:
    """What the Go worker does before its first publish (stream.StreamConfig,
    stream.AIConsumer), as the worker user."""
    from nats.js.api import AckPolicy, ConsumerConfig, DeliverPolicy, StreamConfig

    nc = await nats.connect(srv.url, user="worker", password=srv.worker, inbox_prefix="_INBOX_worker")
    js = nc.jetstream()
    await js.add_stream(StreamConfig(name=L.STREAM, subjects=["fincore.events.>"], duplicate_window=600))
    await js.add_consumer(
        L.STREAM,
        ConsumerConfig(
            name=L.CONSUMER,
            durable_name=L.CONSUMER,
            filter_subject=L.SUBJECT,
            deliver_policy=DeliverPolicy.ALL,
            ack_policy=AckPolicy.EXPLICIT,
            ack_wait=30,
            max_deliver=-1,
        ),
    )
    return nc


async def publish(nc: Any, env: dict[str, Any], subject: str = L.SUBJECT) -> None:
    await nc.jetstream().publish(subject, raw(env), headers={"Nats-Msg-Id": str(env.get("id", uid()))})


def env_for(p: A.Payment) -> dict[str, Any]:
    return envelope(
        data={
            "payment_id": p.id,
            "sender_account_id": p.sender,
            "receiver_account_id": p.receiver,
            "amount_minor": p.amount,
        }
    )


async def wait_for(cond: Any, timeout: float = 15) -> None:
    deadline = asyncio.get_running_loop().time() + timeout
    while not cond():
        if asyncio.get_running_loop().time() > deadline:
            raise AssertionError("timed out")
        await asyncio.sleep(0.05)


def test_end_to_end_through_the_real_nats_config(
    nats_server: Server, history: dict[str, Any], payments: list[A.Payment]
) -> None:
    labelled = {lab["payment_id"] for lab in history["labels"]["labels"]}
    transfers = [p for p in payments if p.type == "TRANSFER" and p.status == "SUCCESS"]
    chosen = [p for p in transfers if p.id in labelled][:10] + transfers[-10:]

    async def scenario() -> None:
        pool = make_pool(history["ai"])
        pool.open(wait=True)
        lv = L.Live(pool, CollectorRegistry(), nats_server.url, "ai", nats_server.ai)
        stop = asyncio.Event()
        # Started before the worker made the stream: it waits and retries.
        task = asyncio.create_task(lv.run(stop))
        await asyncio.sleep(1)
        assert not lv.connected
        nc = await provision(nats_server)
        await wait_for(lambda: lv.connected)
        for p in chosen:
            await publish(nc, env_for(p))
        await publish(nc, env_for(chosen[0]) | {"id": uid()})  # same payment, new message: a duplicate
        await publish(nc, {"junk": True})  # never delivered again
        await publish(
            nc, env_for(chosen[1]), subject="fincore.events.topup.succeeded"
        )  # not for this consumer
        await wait_for(lambda: sum(counts(lv).values()) >= len(chosen) + 2)
        c = counts(lv)
        assert c["invalid"] == 1 and c["duplicate"] == 1 and c["error"] == 0, c
        assert c["clean"] + c["flagged"] == len(chosen), c
        assert c["flagged"] >= 5, c
        flagged = {f["payment_id"] for f in lv.recent()["flagged"]}
        assert flagged <= {p.id for p in chosen}
        # Everything was acknowledged or terminated: nothing waits in NATS.
        # (As the AI user: the worker may not read consumer state.)
        ai = await nats.connect(
            nats_server.url, user="ai", password=nats_server.ai, inbox_prefix=L.INBOX_PREFIX
        )
        await asyncio.sleep(0.5)  # the last acknowledgement reaches the server
        info = await ai.jetstream(prefix=L.API_PREFIX).consumer_info(L.STREAM, L.CONSUMER)
        assert info.num_pending == 0 and info.num_ack_pending == 0, info
        await ai.close()
        stop.set()
        await asyncio.wait_for(task, 10)
        assert not lv.connected
        await nc.close()
        pool.close()

    asyncio.run(scenario())


def test_wrong_password_never_connects(nats_server: Server, history: dict[str, Any]) -> None:
    async def scenario() -> None:
        pool = make_pool(history["ai"])
        lv = L.Live(pool, CollectorRegistry(), nats_server.url, "ai", "wrong")
        stop = asyncio.Event()
        task = asyncio.create_task(lv.run(stop))
        await asyncio.sleep(2)
        assert not lv.connected
        stop.set()
        await asyncio.wait_for(task, 10)

    asyncio.run(scenario())


def test_ai_user_cannot_publish_or_read_around_its_consumer(nats_server: Server) -> None:
    async def scenario() -> None:
        worker = await provision(nats_server)
        await publish(worker, envelope())
        nc = await nats.connect(
            nats_server.url, user="ai", password=nats_server.ai, inbox_prefix=L.INBOX_PREFIX
        )
        js = nc.jetstream(prefix=L.API_PREFIX)
        with pytest.raises(Exception):  # noqa: B017 (timeout or permission error, depending on the path)
            await js.publish(L.SUBJECT, raw(envelope()), timeout=1)
        with pytest.raises(Exception):  # noqa: B017
            await js.delete_stream(L.STREAM)
        with pytest.raises(Exception):  # noqa: B017
            await nc.jetstream().stream_info(L.STREAM)
        sub = await js.pull_subscribe_bind(durable=L.CONSUMER, stream=L.STREAM)
        msgs = await sub.fetch(1, timeout=15)  # generous: the suite runs in parallel with CI load
        assert len(msgs) == 1
        await msgs[0].ack()
        info = await worker.jetstream().stream_info(L.STREAM)
        assert info.state.messages == 1
        await nc.close()
        await worker.close()

    asyncio.run(scenario())


# --- the endpoint -------------------------------------------------------------------


def test_live_endpoint(history: dict[str, Any], keys: dict[str, Any], mint: Any) -> None:
    off = create_app(make_pool(history["ai"]), Verifier(keys["public_b64"]), CollectorRegistry())
    lv = make_live(lambda ev: L.Result(payment(ev), ["night"], datetime.now(UTC)))
    run(lv.handle(Msg(raw(envelope()))))
    on = create_app(make_pool(history["ai"]), Verifier(keys["public_b64"]), CollectorRegistry(), live=lv)
    lv.run = _idle  # type: ignore[method-assign]
    admin = {"Authorization": f"Bearer {mint(history['admin'])}"}
    user = {"Authorization": f"Bearer {mint(history['user'])}"}
    with TestClient(off) as c:
        r = c.get("/v1/analytics/live", headers=admin)
        assert r.status_code == 503 and r.json()["error"]["code"] == "LIVE_SCORING_OFF"
    with TestClient(on) as c:
        assert c.get("/v1/analytics/live").status_code == 401
        assert c.get("/v1/analytics/live", headers=user).status_code == 403
        r = c.get("/v1/analytics/live", headers=admin)
        assert r.status_code == 200
        body = r.json()
        assert set(body) == {"connected", "flagged"} and len(body["flagged"]) == 1
        assert set(body["flagged"][0]) == {
            "payment_id",
            "sender_account_id",
            "receiver_account_id",
            "amount_minor",
            "created_at",
            "scored_at",
            "reasons",
        }
        assert r.headers["cache-control"] == "no-store"


async def _idle(stop: asyncio.Event) -> None:
    await stop.wait()


def test_shutdown_stops_the_reader(history: dict[str, Any], keys: dict[str, Any]) -> None:
    lv = L.Live(make_pool(history["ai"]), CollectorRegistry(), "nats://127.0.0.1:1", "", "")
    app = create_app(make_pool(history["ai"]), Verifier(keys["public_b64"]), CollectorRegistry(), live=lv)
    start = time.monotonic()
    with TestClient(app) as c:
        assert c.get("/healthz").status_code == 200
        time.sleep(0.5)
    assert time.monotonic() - start < 8, "shutdown waited on an unreachable NATS"


def test_config(monkeypatch: pytest.MonkeyPatch) -> None:
    from fincore_ai.config import ConfigError, Settings

    monkeypatch.setenv("DATABASE_URL", "postgres://x")
    monkeypatch.setenv("JWT_PUBLIC_KEY", "k")
    assert Settings.from_env().nats_url == ""
    monkeypatch.setenv("NATS_URL", "nats://nats:4222")
    monkeypatch.setenv("NATS_USER", "ai")
    monkeypatch.setenv("NATS_PASSWORD", "pw")
    s = Settings.from_env()
    assert (s.nats_url, s.nats_user, s.nats_password) == ("nats://nats:4222", "ai", "pw")
    for bad in [
        "nats:4222",
        "http://nats:4222",
        "nats://nats",
        "nats://ai:hunter2@nats:4222",
        "nats://nats:4222/x",
        "nats://nats:4222?a=1",
        "nats://nats:4222,nats://b:4222",
        "nats://nats:99999",
    ]:
        monkeypatch.setenv("NATS_URL", bad)
        with pytest.raises(ConfigError) as e:
            Settings.from_env()
        assert "hunter2" not in str(e.value)
    monkeypatch.setenv("NATS_URL", "nats://nats:4222")
    monkeypatch.setenv("NATS_PASSWORD", "")
    with pytest.raises(ConfigError):
        Settings.from_env()


def test_now_is_utc() -> None:
    r = L.Result(
        A.Payment("p", "TRANSFER", "a", "b", 1, "SUCCESS", datetime(2026, 1, 1, tzinfo=UTC)),
        [],
        datetime.now(UTC),
    )
    assert r.to_json()["created_at"].endswith("+00:00")
    assert timedelta(0) <= datetime.now(UTC) - r.scored_at < timedelta(seconds=5)
