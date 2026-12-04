"""HTTP API: authentication, authorization and failure analysis, against a
real FinCore database through the read-only login."""

import secrets
from typing import Any

import psycopg
import pytest
from conftest import make_user, session_id
from fastapi.testclient import TestClient
from prometheus_client import CollectorRegistry

from fincore_ai.app import create_app
from fincore_ai.auth import Verifier
from fincore_ai.db import make_pool

URL = "/v1/analytics/failures"
WINDOW = "?from=2026-03-01T00:00:00Z&to=2026-03-03T00:00:00Z"


@pytest.fixture(scope="module")
def seeded(database: dict[str, str]) -> dict[str, Any]:
    """Two days of payments with known failures (March 2026, UTC):
    day 1: 4 payments, 3 FAILED (2 INSUFFICIENT_FUNDS 10.00+20.00, 1 ACCOUNT_INACTIVE 5.00)
    day 2: 3 payments, 2 FAILED (1 INSUFFICIENT_FUNDS 7.50, 1 CURRENCY_MISMATCH 1.00)
    outside the window: 1 FAILED (must be ignored)."""
    with psycopg.connect(database["owner"], autocommit=True) as owner:
        admin, user = make_user(owner, "ADMIN"), make_user(owner, "USER")
        accts = [
            str(
                owner.execute(
                    "INSERT INTO accounts (user_id, type, currency) VALUES (%s, 'USER', 'INR') RETURNING id",
                    (user,),
                ).fetchone()[0]
            )  # type: ignore[index]
            for _ in range(2)
        ]

        def pay(at: str, amount: int, status: str = "SUCCESS", reason: str | None = None) -> None:
            owner.execute(
                "INSERT INTO payments (type, sender_account_id, receiver_account_id, amount, currency,"
                " status, failure_reason, initiated_by_user_id, request_id, created_at)"
                " VALUES ('TRANSFER', %s, %s, %s, 'INR', %s, %s, %s, %s, %s)",
                (accts[0], accts[1], amount, status, reason, user, "req_" + secrets.token_hex(4), at),
            )

        pay("2026-03-01T09:00:00Z", 1000, "FAILED", "INSUFFICIENT_FUNDS")
        pay("2026-03-01T10:30:00Z", 2000, "FAILED", "INSUFFICIENT_FUNDS")
        pay("2026-03-01T11:00:00Z", 500, "FAILED", "ACCOUNT_INACTIVE")
        pay("2026-03-01T12:00:00Z", 99999)
        pay("2026-03-02T08:00:00Z", 750, "FAILED", "INSUFFICIENT_FUNDS")
        pay("2026-03-02T09:00:00Z", 100, "FAILED", "CURRENCY_MISMATCH")
        pay("2026-03-02T23:59:59Z", 1)
        pay("2026-02-28T23:59:59Z", 123, "FAILED", "INSUFFICIENT_FUNDS")  # before the window
        pay("2026-03-03T00:00:00Z", 456, "FAILED", "INSUFFICIENT_FUNDS")  # `to` is exclusive
    return {"admin": admin, "user": user}


def get(client: TestClient, path: str, token: str | None = None, **headers: str) -> Any:
    h = {"Authorization": f"Bearer {token}"} if token else {}
    return client.get(path, headers={**h, **headers})


def test_failure_analysis_exact(client: TestClient, seeded: dict[str, Any], mint: Any) -> None:
    r = get(client, URL + WINDOW, mint(seeded["admin"]))
    assert r.status_code == 200, r.text
    body = r.json()
    assert (body["payments"], body["failed"], body["failure_rate"]) == (7, 5, round(5 / 7, 4))
    assert body["by_reason"] == [
        {"reason": "INSUFFICIENT_FUNDS", "count": 3, "amount": "37.50", "share_of_failures": 0.6},
        {"reason": "ACCOUNT_INACTIVE", "count": 1, "amount": "5.00", "share_of_failures": 0.2},
        {"reason": "CURRENCY_MISMATCH", "count": 1, "amount": "1.00", "share_of_failures": 0.2},
    ]
    assert [(s["start"], s["payments"], s["failed"], s["by_reason"]) for s in body["series"]] == [
        ("2026-03-01T00:00:00+00:00", 4, 3, {"ACCOUNT_INACTIVE": 1, "INSUFFICIENT_FUNDS": 2}),
        ("2026-03-02T00:00:00+00:00", 3, 2, {"CURRENCY_MISMATCH": 1, "INSUFFICIENT_FUNDS": 1}),
    ]


def test_hourly_buckets_include_empty_hours(client: TestClient, seeded: dict[str, Any], mint: Any) -> None:
    r = get(
        client, URL + "?from=2026-03-01T08:00:00Z&to=2026-03-01T13:00:00Z&bucket=hour", mint(seeded["admin"])
    )
    assert r.status_code == 200, r.text
    series = [(s["start"][11:16], s["payments"], s["failed"]) for s in r.json()["series"]]
    assert series == [("08:00", 0, 0), ("09:00", 1, 1), ("10:00", 1, 1), ("11:00", 1, 1), ("12:00", 1, 0)]


def test_empty_window(client: TestClient, seeded: dict[str, Any], mint: Any) -> None:
    r = get(client, URL + "?from=2025-01-01T00:00:00Z&to=2025-01-02T00:00:00Z", mint(seeded["admin"]))
    assert r.status_code == 200
    body = r.json()
    assert (body["payments"], body["failed"], body["failure_rate"], body["by_reason"]) == (0, 0, 0.0, [])
    assert len(body["series"]) == 1 and body["series"][0]["payments"] == 0


@pytest.mark.parametrize(
    "header", [None, "Basic abc", "Bearer ", "Bearer fct_" + "a" * 43, "Bearer not.a.jwt"]
)
def test_unauthenticated(client: TestClient, seeded: dict[str, Any], header: str | None) -> None:
    r = client.get(URL, headers={"Authorization": header} if header else {})
    assert r.status_code == 401
    assert r.json()["error"]["code"] == "UNAUTHENTICATED"
    assert r.headers["WWW-Authenticate"].startswith("Bearer")


def test_non_admin_is_forbidden(client: TestClient, seeded: dict[str, Any], mint: Any) -> None:
    r = get(client, URL, mint(seeded["user"]))
    assert r.status_code == 403 and r.json()["error"]["code"] == "FORBIDDEN"


def test_unknown_user_is_unauthenticated(client: TestClient, seeded: dict[str, Any], mint: Any) -> None:
    r = get(client, URL, mint("00000000-0000-4000-8000-000000000000"))
    assert r.status_code == 401


def test_revocation_applies_immediately(
    client: TestClient, seeded: dict[str, Any], mint: Any, owner: psycopg.Connection[Any]
) -> None:
    """logout-all / password change bump auth_version in the Go API; a token
    carrying the old version must stop working here too, at once."""
    admin = make_user(owner, "ADMIN")
    token = mint(admin, ver=1)
    assert get(client, URL, token).status_code == 200
    owner.execute("UPDATE users SET auth_version = auth_version + 1 WHERE id = %s", (admin,))
    assert get(client, URL, token).status_code == 401
    assert get(client, URL, mint(admin, ver=2)).status_code == 200


def test_sign_out_applies_immediately(
    client: TestClient, seeded: dict[str, Any], mint: Any, owner: psycopg.Connection[Any]
) -> None:
    """Signing out in the Go API revokes the session's refresh tokens; its
    access tokens must stop working here too, at once."""
    admin = make_user(owner, "ADMIN")
    token = mint(admin)
    assert get(client, URL, token).status_code == 200
    owner.execute("UPDATE refresh_tokens SET revoked_at = now() WHERE user_id = %s", (admin,))
    assert get(client, URL, token).status_code == 401


def test_expired_session_is_refused(
    client: TestClient, seeded: dict[str, Any], mint: Any, owner: psycopg.Connection[Any]
) -> None:
    admin = make_user(owner, "ADMIN")
    owner.execute(
        "UPDATE refresh_tokens SET expires_at = now() - interval '1 second',"
        " created_at = now() - interval '2 days' WHERE user_id = %s",
        (admin,),
    )
    assert get(client, URL, mint(admin)).status_code == 401


def test_another_users_session_is_refused(
    client: TestClient, seeded: dict[str, Any], mint: Any, owner: psycopg.Connection[Any]
) -> None:
    admin, other = make_user(owner, "ADMIN"), make_user(owner)
    assert get(client, URL, mint(admin, sid=session_id(other))).status_code == 401
    assert get(client, URL, mint(admin, sid="00000000-0000-4000-8000-000000000000")).status_code == 401


def test_role_is_read_live(client: TestClient, mint: Any, owner: psycopg.Connection[Any]) -> None:
    admin = make_user(owner, "ADMIN")
    token = mint(admin)
    assert get(client, URL, token).status_code == 200
    owner.execute("UPDATE users SET role = 'USER' WHERE id = %s", (admin,))
    assert get(client, URL, token).status_code == 403


@pytest.mark.parametrize(
    ("query", "fragment"),
    [
        ("?bucket=week", "bucket"),
        ("?bucket=hour&bucket=day", "only once"),
        ("?from=2026-03-01T00:00:00Z&from=2026-03-02T00:00:00Z", "only once"),
        ("?region=eu", "Unknown parameter"),
        ("?from=2026-03-01T00:00:00", "time zone"),
        ("?from=yesterday", "ISO 8601"),
        ("?from=2026-03-02T00:00:00Z&to=2026-03-01T00:00:00Z", "before"),
        ("?from=2026-03-01T00:00:00Z&to=2026-03-01T00:00:00Z", "before"),
        ("?from=2025-01-01T00:00:00Z&to=2026-01-01T00:00:00Z", "at most 92 days"),
        ("?from=2026-03-01T00:00:00Z&to=2026-03-09T00:00:00Z&bucket=hour", "7 days"),
        ("?from=%27%3B%20DROP%20TABLE%20payments%3B--", "ISO 8601"),
    ],
)
def test_invalid_parameters(
    client: TestClient, seeded: dict[str, Any], mint: Any, query: str, fragment: str
) -> None:
    r = get(client, URL + query, mint(seeded["admin"]))
    assert r.status_code == 400, r.text
    err = r.json()["error"]
    assert err["code"] == "INVALID_PARAMETER" and fragment in err["message"]


def test_health_and_readiness(client: TestClient) -> None:
    assert client.get("/healthz").json() == {"status": "ok"}
    assert client.get("/readyz").json() == {"status": "ready"}


def test_database_down(keys: dict[str, Any], mint: Any) -> None:
    pool = make_pool("postgres://x:y@127.0.0.1:1/db?connect_timeout=1")
    app = create_app(pool, Verifier(keys["public_b64"]), CollectorRegistry())
    with TestClient(app) as c:
        assert c.get("/healthz").status_code == 200
        r = c.get("/readyz")
        assert r.status_code == 503 and r.json()["error"]["code"] == "NOT_READY"
        r = c.get(URL, headers={"Authorization": f"Bearer {mint('00000000-0000-4000-8000-000000000000')}"})
        assert r.status_code == 503 and r.json()["error"]["code"] == "DATABASE_UNAVAILABLE"
        assert r.headers["Retry-After"] == "2"
        assert "127.0.0.1" not in r.text  # no internal detail leaks


def test_no_schema_or_docs_endpoints(client: TestClient) -> None:
    for path in ("/docs", "/redoc", "/openapi.json"):
        r = client.get(path)
        assert r.status_code == 404 and r.json()["error"]["code"] == "NOT_FOUND"


def test_request_id(client: TestClient) -> None:
    assert client.get("/healthz", headers={"X-Request-ID": "abc-123"}).headers["X-Request-ID"] == "abc-123"
    generated = client.get("/healthz", headers={"X-Request-ID": "bad id\nwith newline"}).headers[
        "X-Request-ID"
    ]
    assert generated.startswith("req_") and len(generated) == 28


def test_metrics_use_route_templates(database: dict[str, str], keys: dict[str, Any]) -> None:
    registry = CollectorRegistry()
    app = create_app(make_pool(database["ai"]), Verifier(keys["public_b64"]), registry)
    with TestClient(app) as c:
        c.get("/healthz")
        for i in range(5):
            c.get(f"/no/such/path/{i}")
        c.request("BREW", "/healthz")
    series = {
        (s.labels["method"], s.labels["route"], s.labels["status"])
        for m in registry.collect()
        if m.name == "fincore_ai_http_requests"
        for s in m.samples
        if s.name.endswith("_total")
    }
    assert series == {("GET", "/healthz", "200"), ("GET", "unmatched", "404"), ("OTHER", "/healthz", "405")}


SECURE_HEADERS = {
    "cache-control": "no-store",
    "x-content-type-options": "nosniff",
    "content-security-policy": "default-src 'none'; frame-ancestors 'none'",
}


def test_every_response_is_not_cacheable_or_sniffable(
    client: TestClient, seeded: dict[str, Any], mint: Any, owner: psycopg.Connection[Any]
) -> None:
    """VAPT finding 3: answers carry payment data; no browser or proxy may
    store them, sniff them into something else, or frame them. Like the Go API."""
    admin = make_user(owner, "ADMIN")
    for path, token in [(URL, mint(admin)), (URL, None), ("/healthz", None), ("/nope", None)]:
        r = get(client, path, token)
        for name, value in SECURE_HEADERS.items():
            assert r.headers.get(name) == value, (path, r.status_code, name, r.headers.get(name))


def test_server_does_not_announce_itself(monkeypatch: pytest.MonkeyPatch) -> None:
    """No "server: uvicorn" banner: the version helps only an attacker."""
    import fincore_ai.__main__ as entry

    seen: dict[str, Any] = {}
    monkeypatch.setattr(entry.uvicorn, "run", lambda *a, **kw: seen.update(kw))
    monkeypatch.setattr(entry, "start_http_server", lambda *a, **kw: None)
    monkeypatch.setattr(entry, "make_pool", lambda *a, **kw: None)
    monkeypatch.setattr(entry.Settings, "from_env", classmethod(lambda cls: FakeSettings()))
    monkeypatch.setattr(entry, "Verifier", lambda key: None)
    monkeypatch.setattr(entry, "create_app", lambda *a, **kw: object())
    entry.main()
    assert seen.get("server_header") is False


class FakeSettings:
    jwt_public_key = "unused"
    metrics_port = 0
    database_url = "unused"
    max_window_days = 92
    nats_url = ""
    nats_user = ""
    nats_password = ""
