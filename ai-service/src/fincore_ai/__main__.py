"""Entry point: python -m fincore_ai

Serves the API on :8000 and Prometheus metrics on METRICS_PORT (9092),
a separate internal listener like the Go services.
"""

import json
import logging
import sys

import uvicorn
from prometheus_client import CollectorRegistry, start_http_server

from fincore_ai import __version__
from fincore_ai.app import create_app
from fincore_ai.auth import Verifier
from fincore_ai.config import ConfigError, Settings
from fincore_ai.db import make_pool
from fincore_ai.live import Live


class JSONFormatter(logging.Formatter):
    """One JSON object per line, like the Go services (log/slog)."""

    def format(self, record: logging.LogRecord) -> str:
        out = {"time": self.formatTime(record), "level": record.levelname, "msg": record.getMessage()}
        for key in ("request_id", "method", "route", "status", "payment_id", "reasons"):
            if hasattr(record, key):
                out[key] = getattr(record, key)
        if record.exc_info:
            out["error"] = self.formatException(record.exc_info)
        return json.dumps(out)


def main() -> None:
    handler = logging.StreamHandler(sys.stdout)
    handler.setFormatter(JSONFormatter())
    logging.basicConfig(level=logging.INFO, handlers=[handler])
    log = logging.getLogger("fincore_ai")
    try:
        settings = Settings.from_env()
        verifier = Verifier(settings.jwt_public_key)
    except (ConfigError, ValueError) as e:
        log.error("invalid configuration: %s", e)
        sys.exit(2)

    registry = CollectorRegistry()
    start_http_server(settings.metrics_port, registry=registry)
    pool = make_pool(settings.database_url)
    live = None
    if settings.nats_url:
        live = Live(pool, registry, settings.nats_url, settings.nats_user, settings.nats_password)
    else:
        log.info("live scoring is off (NATS_URL is not set)")
    app = create_app(pool, verifier, registry, settings.max_window_days, live=live)
    log.info("ai service starting", extra={"status": __version__})
    uvicorn.run(  # no "server: uvicorn" banner
        app,
        host="0.0.0.0",  # noqa: S104 (container)
        port=8000,
        log_config=None,
        access_log=False,
        server_header=False,
    )


if __name__ == "__main__":
    main()
