"""Token verification with the public key only: the same hostile tokens the
Go API rejects (backend/internal/auth/jwt_test.go) are rejected here."""

import base64
import hashlib
import hmac
import json
import time
import uuid
from typing import Any

import jwt
import pytest
from cryptography.hazmat.primitives.asymmetric.ed25519 import Ed25519PrivateKey

from fincore_ai.auth import InvalidToken, Verifier


def seg(v: Any) -> str:
    return base64.urlsafe_b64encode(json.dumps(v).encode()).rstrip(b"=").decode()


UID = "11111111-2222-4333-8444-555555555555"


def good_claims(**over: Any) -> dict[str, Any]:
    now = int(time.time())
    c: dict[str, Any] = {
        "iss": "fincore",
        "aud": ["fincore-api"],
        "sub": "11111111-2222-4333-8444-555555555555",
        "ver": 1,
        "sid": "66666666-7777-4888-9999-000000000000",
        "iat": now,
        "nbf": now,
        "exp": now + 600,
        "jti": "x",
    }
    for k, v in over.items():
        if v is None:
            c.pop(k, None)
        else:
            c[k] = v
    return c


def test_valid_token(keys: dict[str, Any], mint: Any) -> None:
    sid = "66666666-7777-4888-9999-000000000000"
    claims = Verifier(keys["public_b64"]).verify(mint(UID, ver=3, sid=sid))
    assert (claims.user_id, claims.version, claims.session_id) == (UID, 3, sid)


def test_leeway(keys: dict[str, Any], mint: Any) -> None:
    v = Verifier(keys["public_b64"])
    now = int(time.time())
    v.verify(mint(UID, exp=now - 20, iat=now - 900, nbf=now - 900))  # 20 s past expiry: inside 30 s leeway
    with pytest.raises(InvalidToken):
        v.verify(mint(UID, exp=now - 40, iat=now - 900, nbf=now - 900))


def hostile(keys: dict[str, Any]) -> dict[str, str]:
    priv = keys["private"]
    kid = keys["kid"]
    raw_pub = base64.b64decode(keys["public_b64"])
    other = Ed25519PrivateKey.generate()
    enc = lambda claims, key=priv, headers=None: jwt.encode(  # noqa: E731
        claims, key, algorithm="EdDSA", headers=headers if headers is not None else {"kid": kid}
    )
    good = enc(good_claims())
    h, p, s = good.split(".")
    hs_in = seg({"alg": "HS256", "typ": "JWT", "kid": kid}) + "." + seg(good_claims())
    hs = (
        hs_in
        + "."
        + base64.urlsafe_b64encode(hmac.new(raw_pub, hs_in.encode(), hashlib.sha256).digest())
        .rstrip(b"=")
        .decode()
    )
    return {
        "alg none": seg({"alg": "none", "kid": kid}) + "." + seg(good_claims()) + ".",
        "HS256 signed with the public key": hs,
        "signed by another key": enc(good_claims(), key=other),
        "wrong kid": enc(good_claims(), headers={"kid": "deadbeefdeadbeef"}),
        "no kid": enc(good_claims(), headers={}),
        "payload swapped": h + "." + seg(good_claims(sub="admin")) + "." + s,
        "signature stripped": h + "." + p + ".",
        "wrong issuer": enc(good_claims(iss="evil")),
        "wrong audience": enc(good_claims(aud=["other-api"])),
        "no audience": enc(good_claims(aud=None)),
        "no expiry": enc(good_claims(exp=None)),
        "not yet valid": enc(good_claims(nbf=int(time.time()) + 3600)),
        "issued in the future": enc(good_claims(iat=int(time.time()) + 3600)),
        "no subject": enc(good_claims(sub=None)),
        "empty subject": enc(good_claims(sub="")),
        "subject not a user ID": enc(good_claims(sub="admin")),
        "subject in upper case": enc(good_claims(sub=str(uuid.uuid4()).upper())),
        "version zero": enc(good_claims(ver=0)),
        "version as string": enc(good_claims(ver="1")),
        "version as boolean": enc(good_claims(ver=True)),
        "no session": enc(good_claims(sid=None)),
        "session not a UUID": enc(good_claims(sid="not-a-session")),
        "session as number": enc(good_claims(sid=7)),
        "two segments": h + "." + p,
        "garbage": "not.a.jwt",
        "empty": "",
        "api token shape": "fct_" + "a" * 43,
        "oversized": "a" * 10_000,
    }


HOSTILE_NAMES = [
    "alg none",
    "HS256 signed with the public key",
    "signed by another key",
    "wrong kid",
    "no kid",
    "payload swapped",
    "signature stripped",
    "wrong issuer",
    "wrong audience",
    "no audience",
    "no expiry",
    "not yet valid",
    "issued in the future",
    "no subject",
    "empty subject",
    "subject not a user ID",
    "subject in upper case",
    "version zero",
    "version as string",
    "version as boolean",
    "no session",
    "session not a UUID",
    "session as number",
    "two segments",
    "garbage",
    "empty",
    "api token shape",
    "oversized",
]


def test_every_hostile_token_is_parametrized(keys: dict[str, Any]) -> None:
    assert sorted(hostile(keys)) == sorted(HOSTILE_NAMES)


@pytest.mark.parametrize("name", HOSTILE_NAMES)
def test_hostile_tokens_are_rejected(keys: dict[str, Any], name: str) -> None:
    token = hostile(keys)[name]
    with pytest.raises(InvalidToken):
        Verifier(keys["public_b64"]).verify(token)


@pytest.mark.parametrize(
    "bad",
    [
        "",
        "short",
        base64.b64encode(b"x" * 31).decode(),
        base64.b64encode(b"x" * 64).decode(),
        "!!!notbase64!!!",
    ],
)
def test_public_key_must_be_32_bytes_base64(bad: str) -> None:
    with pytest.raises(ValueError):
        Verifier(bad)
