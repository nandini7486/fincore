"""Verifies FinCore access tokens with the public key only (ADR 0007, 0011).

The AI service can check a token but can never mint one: it holds the
Ed25519 *public* key. The same rules as the Go API apply: algorithm pinned
to EdDSA, key id, issuer, audience, exp/nbf/iat with 30 s leeway, and the
token's "ver" must equal users.auth_version (logout-all and password changes
revoke immediately), and its session ("sid") must still be live (sign-out
ends it). API tokens (fct_...) are not accepted here.
"""

import base64
import binascii
import hashlib
import re
from dataclasses import dataclass
from typing import Any

import jwt
from cryptography.hazmat.primitives.asymmetric.ed25519 import Ed25519PublicKey

ISSUER = "fincore"
AUDIENCE = "fincore-api"
LEEWAY_SECONDS = 30
UUID = re.compile(
    r"[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}"
)  # user and session IDs, as the Go API issues them


class InvalidToken(Exception):
    """Any reason a token is not accepted (details are never shown to clients)."""


@dataclass(frozen=True)
class Claims:
    user_id: str
    version: int
    session_id: str


class Verifier:
    def __init__(self, public_key_b64: str) -> None:
        try:
            raw = base64.b64decode(public_key_b64, validate=True)
        except (binascii.Error, ValueError) as e:
            raise ValueError("JWT_PUBLIC_KEY is not valid base64") from e
        if len(raw) != 32:
            raise ValueError("JWT_PUBLIC_KEY must be a 32-byte Ed25519 public key")
        self._key = Ed25519PublicKey.from_public_bytes(raw)
        # Same key id as the Go signer: first 8 bytes of SHA-256(public key).
        self.key_id = hashlib.sha256(raw).digest()[:8].hex()

    def verify(self, token: str) -> Claims:
        if not token or len(token) > 4096:
            raise InvalidToken("missing or oversized token")
        try:
            header = jwt.get_unverified_header(token)
            if header.get("alg") != "EdDSA" or header.get("kid") != self.key_id:
                raise InvalidToken("unexpected algorithm or key id")
            claims: dict[str, Any] = jwt.decode(
                token,
                key=self._key,
                algorithms=["EdDSA"],
                audience=AUDIENCE,
                issuer=ISSUER,
                leeway=LEEWAY_SECONDS,
                options={"require": ["exp", "iat", "nbf", "sub", "iss", "aud"]},
            )
        except jwt.PyJWTError as e:
            raise InvalidToken(str(e)) from e
        sub, ver, sid = claims.get("sub"), claims.get("ver"), claims.get("sid")
        # bool is an int subclass in Python: reject true/false explicitly.
        if (
            not isinstance(sub, str)
            or not UUID.fullmatch(sub)
            or not isinstance(ver, int)
            or isinstance(ver, bool)
            or ver < 1
            or not isinstance(sid, str)
            or not UUID.fullmatch(sid)
        ):
            raise InvalidToken("invalid sub, ver or sid")
        return Claims(user_id=sub, version=ver, session_id=sid)
