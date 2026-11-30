"""Test fixtures: a fresh, fully migrated FinCore database per test session,
and a dedicated read-only login, exactly as in production (ADR 0011).

Database tests need FINCORE_TEST_DATABASE_URL (a server where the user may
CREATE DATABASE and CREATE ROLE), the same variable the Go tests use.
Migrations are applied by FinCore's own Go migrator, so the views tested
here are the real ones.
"""

import base64
import hashlib
import os
import pathlib
import secrets
import subprocess
import time
from collections.abc import Iterator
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


def make_user(owner: psycopg.Connection[Any], role: str = "USER") -> str:
    row = owner.execute(
        "INSERT INTO users (name, email, role, api_token_hash) VALUES (%s, %s, %s, %s) RETURNING id",
        ("Test", f"{secrets.token_hex(6)}@example.com", role, secrets.token_bytes(32)),
    ).fetchone()
    assert row is not None
    return str(row[0])
