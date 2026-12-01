"""Test fixtures: a fresh, fully migrated FinCore database per test session,
and a dedicated read-only login, exactly as in production (ADR 0011).

Database tests need FINCORE_TEST_DATABASE_URL (a server where the user may
CREATE DATABASE and CREATE ROLE), the same variable the Go tests use.
Migrations are applied by FinCore's own Go migrator, so the views tested
here are the real ones.
"""

import base64
import hashlib
import json
import os
import pathlib
import secrets
import subprocess
import time
import uuid
from collections.abc import Iterator
from dataclasses import dataclass
from datetime import UTC, datetime
from typing import Any
from urllib.parse import urlsplit, urlunsplit

import jwt
import psycopg
import pytest
from cryptography.hazmat.primitives import serialization
from cryptography.hazmat.primitives.asymmetric.ed25519 import Ed25519PrivateKey
from fastapi.testclient import TestClient
from prometheus_client import CollectorRegistry

from fincore_ai.app import create_app
from fincore_ai.auth import Verifier
from fincore_ai.db import make_pool

ROOT = pathlib.Path(__file__).resolve().parents[2]
ADMIN_URL = os.environ.get("FINCORE_TEST_DATABASE_URL", "")


def with_db(url: str, db: str, user: str | None = None, password: str | None = None) -> str:
    p = urlsplit(url)
    netloc = p.netloc
    if user:
        netloc = f"{user}:{password}@{p.hostname}:{p.port}"
    return urlunsplit(p._replace(netloc=netloc, path="/" + db))


@pytest.fixture(scope="session")
def database() -> Iterator[dict[str, str]]:
    if not ADMIN_URL:
        if os.environ.get("FINCORE_REQUIRE_DB"):  # CI: a lost variable must fail, not skip
            pytest.fail("FINCORE_TEST_DATABASE_URL not set and FINCORE_REQUIRE_DB is set")
        pytest.skip("FINCORE_TEST_DATABASE_URL not set")
    name = "fincore_ai_test_" + secrets.token_hex(4)
    login, password = "fincore_ai_t_" + secrets.token_hex(4), secrets.token_urlsafe(16)
    with psycopg.connect(ADMIN_URL, autocommit=True) as admin:
        admin.execute(f'CREATE DATABASE "{name}"')
    owner_url = with_db(ADMIN_URL, name)
    subprocess.run(
        ["go", "run", "./cmd/migrate", "up"],
        cwd=ROOT / "backend",
        env={**os.environ, "DATABASE_URL": owner_url},
        check=True,
        capture_output=True,
    )
    # The login the service uses: member of fincore_ai, read-only by default
    # (devops/docker/postgres-init does the same in Compose).
    with psycopg.connect(owner_url, autocommit=True) as owner:
        owner.execute(f"CREATE ROLE \"{login}\" LOGIN PASSWORD '{password}'")
        owner.execute(f'GRANT fincore_ai TO "{login}"')
        owner.execute(f'ALTER ROLE "{login}" SET default_transaction_read_only = on')
    try:
        yield {
            "owner": owner_url,
            "ai": with_db(ADMIN_URL, name, login, password),
            "login": login,
            "password": password,
        }
    finally:
        with psycopg.connect(ADMIN_URL, autocommit=True) as admin:
            admin.execute(f'DROP DATABASE IF EXISTS "{name}" WITH (FORCE)')
            admin.execute(f'DROP ROLE IF EXISTS "{login}"')


@pytest.fixture(scope="session")
def keys() -> dict[str, Any]:
    priv = Ed25519PrivateKey.generate()
    raw_pub = priv.public_key().public_bytes(serialization.Encoding.Raw, serialization.PublicFormat.Raw)
    return {
        "private": priv,
        "public_b64": base64.b64encode(raw_pub).decode(),
        "kid": hashlib.sha256(raw_pub).digest()[:8].hex(),
    }


@pytest.fixture
def mint(keys: dict[str, Any]) -> Any:
    """Mint a token like the Go API does (tests only: the service never can)."""

    def _mint(sub: str, ver: int = 1, **overrides: Any) -> str:
        now = int(time.time())
        claims: dict[str, Any] = {
            "iss": "fincore",
            "aud": ["fincore-api"],
            "sub": sub,
            "ver": ver,
            "sid": session_id(sub),
            "iat": now,
            "nbf": now,
            "exp": now + 900,
            "jti": secrets.token_hex(8),
        }
        for k, v in overrides.items():
            if v is None:
                claims.pop(k, None)
            else:
                claims[k] = v
        return jwt.encode(claims, keys["private"], algorithm="EdDSA", headers={"kid": keys["kid"]})

    return _mint


@pytest.fixture
def owner(database: dict[str, str]) -> Iterator[psycopg.Connection[Any]]:
    with psycopg.connect(database["owner"], autocommit=True) as conn:
        yield conn


@pytest.fixture
def client(database: dict[str, str], keys: dict[str, Any]) -> Iterator[TestClient]:
    app = create_app(make_pool(database["ai"]), Verifier(keys["public_b64"]), CollectorRegistry())
    with TestClient(app) as c:
        yield c


def session_id(user_id: str) -> str:
    """The session tokens minted for user_id name (mint's default "sid")."""
    return str(uuid.uuid5(uuid.NAMESPACE_URL, "fincore-test-session:" + user_id))


def make_user(owner: psycopg.Connection[Any], role: str = "USER") -> str:
    """A user with one live session, as a sign-in leaves them."""
    row = owner.execute(
        "INSERT INTO users (name, email, role, api_token_hash) VALUES (%s, %s, %s, %s) RETURNING id",
        ("Test", f"{secrets.token_hex(6)}@example.com", role, secrets.token_bytes(32)),
    ).fetchone()
    assert row is not None
    user_id = str(row[0])
    owner.execute(
        "INSERT INTO refresh_tokens (user_id, family_id, token_hash, expires_at)"
        " VALUES (%s, %s, %s, now() + interval '1 day')",
        (user_id, session_id(user_id), secrets.token_bytes(32)),
    )
    return user_id


# Generated history, shared by the profile and anomaly tests: loaded
# with the real generator through the real CLI into a database of its own.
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


@pytest.fixture(scope="session")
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
