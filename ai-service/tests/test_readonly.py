"""The AI service's database access is read-only and minimal (ADR 0011).

Every check runs as the real login the service uses (a member of fincore_ai).
"""

from typing import Any

import psycopg
import pytest

# Every write the AI role might try, against the views and the tables
# behind them. Each must fail.
WRITES = [
    "INSERT INTO ai_payments (id) VALUES (gen_random_uuid())",
    "UPDATE ai_payments SET amount = 1",
    "DELETE FROM ai_payments",
    "UPDATE ai_users SET role = 'ADMIN'",
    "UPDATE ai_users SET auth_version = 1",
    "DELETE FROM ai_live_sessions",
    "UPDATE refresh_tokens SET revoked_at = NULL",
    "INSERT INTO payments (id) VALUES (gen_random_uuid())",
    "UPDATE accounts SET balance = balance + 100",
    "DELETE FROM ledger_entries",
    "INSERT INTO audit_log (action, outcome) VALUES ('x', 'SUCCESS')",
    "UPDATE users SET role = 'ADMIN'",
    "CREATE TABLE ai_scratch (id int)",
    "CREATE TEMP TABLE ai_scratch (id int)",
]


@pytest.mark.parametrize("sql", WRITES)
def test_every_write_is_refused(database: dict[str, str], sql: str) -> None:
    with psycopg.connect(database["ai"]) as conn, pytest.raises(psycopg.Error) as e:
        conn.execute(sql)
    # read-only transaction, or no privilege: either way nothing is written
    assert e.value.sqlstate in {"25006", "42501"}, (sql, e.value.sqlstate, str(e.value))


@pytest.mark.parametrize("sql", WRITES)
def test_privileges_alone_refuse_every_write(database: dict[str, str], sql: str) -> None:
    """With read-only transactions switched off, the role's privileges still
    refuse every write, temporary tables included."""
    with psycopg.connect(database["ai"]) as conn:
        conn.execute("SET default_transaction_read_only = off")
        conn.commit()
        conn.execute("BEGIN READ WRITE")
        with pytest.raises(psycopg.errors.InsufficientPrivilege):
            conn.execute(sql)


def test_writes_are_refused_even_with_read_only_switched_off(database: dict[str, str]) -> None:
    """Read-only transactions are only the first line; privileges are the second."""
    with psycopg.connect(database["ai"]) as conn:
        conn.execute("SET default_transaction_read_only = off")
        conn.commit()
        conn.execute("BEGIN READ WRITE")
        with pytest.raises(psycopg.errors.InsufficientPrivilege):
            conn.execute("UPDATE accounts SET balance = balance + 100")


@pytest.mark.parametrize(
    "table",
    [
        "users",
        "accounts",
        "payments",
        "ledger_entries",
        "audit_log",
        "idempotency_records",
        "refresh_tokens",
        "outbox_events",
        "notifications",
        "webhook_endpoints",
        "webhook_deliveries",
        "email_messages",
        "stream_messages",
    ],
)
def test_base_tables_are_not_readable(database: dict[str, str], table: str) -> None:
    with psycopg.connect(database["ai"]) as conn, pytest.raises(psycopg.errors.InsufficientPrivilege):
        conn.execute(f"SELECT 1 FROM {table} LIMIT 1")  # noqa: S608 (fixed list)


def test_views_expose_no_personal_or_secret_columns(database: dict[str, str]) -> None:
    with psycopg.connect(database["ai"]) as conn:
        cols: dict[str, set[str]] = {}
        for view, col in conn.execute(
            "SELECT table_name, column_name FROM information_schema.columns "
            "WHERE table_schema = 'public' ORDER BY 1, 2"
        ).fetchall():
            cols.setdefault(view, set()).add(col)
    # The AI login can see exactly three relations, with exactly these columns.
    assert cols == {
        "ai_payments": {
            "id",
            "type",
            "sender_account_id",
            "receiver_account_id",
            "amount",
            "currency",
            "status",
            "failure_reason",
            "created_at",
        },
        "ai_accounts": {"id", "type", "status", "currency", "created_at"},
        "ai_users": {"id", "role", "auth_version"},
        "ai_live_sessions": {"session_id", "user_id"},
    }


def test_views_can_be_read(database: dict[str, str], owner: psycopg.Connection[Any]) -> None:
    with psycopg.connect(database["ai"]) as conn:
        for view in ("ai_payments", "ai_accounts", "ai_users", "ai_live_sessions"):
            conn.execute(f"SELECT count(*) FROM {view}")  # noqa: S608 (fixed list)
        # sessions default to read-only
        row = conn.execute("SHOW transaction_read_only").fetchone()
        assert row is not None and row[0] == "on"


def test_pool_sessions_are_read_only_bounded_and_utc(
    database: dict[str, str], owner: psycopg.Connection[Any]
) -> None:
    """The service's own session settings, not the environment's: a login whose
    defaults are the opposite (read-write, Asia/Kolkata, no timeout) must still
    get read-only, UTC and a 5 s timeout from the pool. UTC matters for
    correctness too: date_trunc buckets follow the session TimeZone."""
    import secrets as _s

    from fincore_ai.db import make_pool

    login, password = "fincore_ai_rw_" + _s.token_hex(4), _s.token_urlsafe(16)
    owner.execute(f"CREATE ROLE \"{login}\" LOGIN PASSWORD '{password}'")
    owner.execute(f'GRANT fincore_ai TO "{login}"')
    owner.execute(f'ALTER ROLE "{login}" SET default_transaction_read_only = off')
    owner.execute(f"ALTER ROLE \"{login}\" SET TimeZone = 'Asia/Kolkata'")
    owner.execute(f'ALTER ROLE "{login}" SET statement_timeout = 0')
    url = database["ai"].replace(database["login"], login, 1).split("@", 1)[1]
    pool = make_pool(f"postgresql://{login}:{password}@{url}")
    pool.open(wait=True)
    try:
        with psycopg.connect(f"postgresql://{login}:{password}@{url}") as plain:
            # sanity: the login's own defaults really are the opposite
            assert plain.execute("SHOW TimeZone").fetchone()[0] == "Asia/Kolkata"  # type: ignore[index]
            assert plain.execute("SHOW transaction_read_only").fetchone()[0] == "off"  # type: ignore[index]
        with pool.connection() as conn:
            got = {
                k: conn.execute(f"SHOW {k}").fetchone()[0]  # type: ignore[index]
                for k in ("transaction_read_only", "statement_timeout", "TimeZone")
            }
    finally:
        pool.close()
        owner.execute(f'DROP ROLE IF EXISTS "{login}"')
    assert got == {"transaction_read_only": "on", "statement_timeout": "5s", "TimeZone": "UTC"}


def test_token_hashes_cannot_be_read(database: dict[str, str]) -> None:
    """The service learns which sessions are live, never a token hash."""
    with psycopg.connect(database["ai"]) as conn, pytest.raises(psycopg.Error) as e:
        conn.execute("SELECT token_hash FROM refresh_tokens")
    assert e.value.sqlstate == "42501"
