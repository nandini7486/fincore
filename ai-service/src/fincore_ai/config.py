"""Configuration from environment variables, validated at startup."""

import os
from dataclasses import dataclass


class ConfigError(ValueError):
    """A required setting is missing or invalid."""


@dataclass(frozen=True)
class Settings:
    database_url: str
    jwt_public_key: str  # base64, 32-byte Ed25519 public key (fincorectl jwt-key public)
    metrics_port: int = 9092
    max_window_days: int = 92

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
        return cls(database_url=db, jwt_public_key=key, metrics_port=int(port))
