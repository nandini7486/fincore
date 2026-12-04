"""Configuration from environment variables, validated at startup."""

import os
from dataclasses import dataclass
from urllib.parse import urlsplit


class ConfigError(ValueError):
    """A required setting is missing or invalid."""


@dataclass(frozen=True)
class Settings:
    database_url: str
    jwt_public_key: str  # base64, 32-byte Ed25519 public key (fincorectl jwt-key public)
    metrics_port: int = 9092
    max_window_days: int = 92
    # Live scoring from NATS (ADR 0018); off when nats_url is empty.
    nats_url: str = ""
    nats_user: str = ""
    nats_password: str = ""

    @classmethod
    def from_env(cls) -> "Settings":
        db = os.environ.get("DATABASE_URL", "")
        key = os.environ.get("JWT_PUBLIC_KEY", "")
        if not db:
            raise ConfigError("DATABASE_URL is required")
        if not key:
            raise ConfigError("JWT_PUBLIC_KEY is required (fincorectl jwt-key public)")
        port = os.environ.get("METRICS_PORT", "9092")
        if not port.isdigit() or not 0 < int(port) < 65536:
            raise ConfigError(f"METRICS_PORT must be a port number, got {port!r}")
        nats_url = os.environ.get("NATS_URL", "").strip()
        nats_user, nats_password = os.environ.get("NATS_USER", ""), os.environ.get("NATS_PASSWORD", "")
        if nats_url:
            try:
                u = urlsplit(nats_url)
                ok = (
                    u.scheme in ("nats", "tls")
                    and bool(u.hostname)
                    and u.port is not None
                    and not (u.username or u.password)
                    and u.path in ("", "/")
                    and not u.query
                    and not u.fragment
                    and "," not in nats_url
                )
            except ValueError:
                ok = False
            if not ok:
                raise ConfigError("NATS_URL must be nats://host:port or tls://host:port without credentials")
            if bool(nats_user) != bool(nats_password):
                raise ConfigError("NATS_USER and NATS_PASSWORD must be set together")
        return cls(
            database_url=db,
            jwt_public_key=key,
            metrics_port=int(port),
            nats_url=nats_url,
            nats_user=nats_user,
            nats_password=nats_password,
        )
