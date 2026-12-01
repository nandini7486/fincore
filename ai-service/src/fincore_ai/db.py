"""PostgreSQL access: a small pool whose every session is read-only.

Read-only is enforced three times: the fincore_ai role has SELECT on views
only (migration 12), the login role defaults to read-only transactions, and
every session here sets default_transaction_read_only=on (ADR 0011).
"""

from psycopg_pool import ConnectionPool

SESSION_OPTIONS = "-c default_transaction_read_only=on -c statement_timeout=5000 -c TimeZone=UTC"


def make_pool(dsn: str) -> ConnectionPool:
    return ConnectionPool(
        dsn,
        min_size=1,
        max_size=5,
        open=False,  # opened by the app lifespan; the app starts even if the DB is down
        timeout=2.0,  # waiting for a connection longer than this is a 503
        kwargs={"options": SESSION_OPTIONS},
    )
