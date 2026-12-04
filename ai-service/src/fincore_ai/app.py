"""The FastAPI application (ADR 0011). Parameter parsing lives in params.py.

Routes:
  GET /healthz                  liveness (no database)
  GET /readyz                   database reachable
  GET /v1/analytics/failures    failed payments by reason and time (ADMIN)
  GET /v1/analytics/accounts/{account_id}
                                one account's history profile (ADMIN)
  GET /v1/analytics/anomalies   transfers ranked by anomaly score, with reasons (ADMIN, advisory)
  GET /v1/analytics/live        payments flagged as they happened, from NATS (ADMIN, advisory)

Every /v1 route needs a FinCore access token (from POST /api/v1/auth/login on
the Go API). Errors use the same envelope as the Go API:
{"error": {"code", "message", "request_id"}}.
"""

import asyncio
import contextlib
import logging
import re
import secrets
import threading
import time
from collections.abc import AsyncIterator, Awaitable, Callable
from contextlib import asynccontextmanager
from dataclasses import dataclass
from typing import Annotated, Any

import psycopg
from fastapi import Depends, FastAPI, Request
from fastapi.exceptions import RequestValidationError
from fastapi.responses import JSONResponse, Response
from prometheus_client import CollectorRegistry, Counter, Histogram
from psycopg_pool import ConnectionPool, PoolTimeout
from starlette.exceptions import HTTPException as StarletteHTTPException

from fincore_ai import __version__
from fincore_ai.analytics import failure_analysis
from fincore_ai.anomaly import WindowTooLarge, anomalies, load
from fincore_ai.auth import InvalidToken, Verifier
from fincore_ai.live import Live
from fincore_ai.params import (
    ANOMALY_PARAMS,
    PROFILE_PARAMS,
    InvalidParameter,
    check_account_id,
    parse_limit,
    parse_window,
)
from fincore_ai.profile import account_profile

log = logging.getLogger("fincore_ai")
REQUEST_ID = re.compile(r"^[A-Za-z0-9._-]{1,128}$")


class ApiError(Exception):
    def __init__(self, status: int, code: str, message: str, headers: dict[str, str] | None = None) -> None:
        super().__init__(message)
        self.status, self.code, self.message, self.headers = status, code, message, headers or {}


@dataclass(frozen=True)
class Identity:
    user_id: str
    role: str


def _error(
    request: Request, status: int, code: str, message: str, headers: dict[str, str] | None = None
) -> JSONResponse:
    rid = getattr(request.state, "request_id", "")
    return JSONResponse(
        {"error": {"code": code, "message": message, "request_id": rid}}, status_code=status, headers=headers
    )


def create_app(
    pool: ConnectionPool,
    verifier: Verifier,
    registry: CollectorRegistry,
    max_window_days: int = 92,
    anomaly_row_cap: int = 100_000,
    live: Live | None = None,
) -> FastAPI:
    scoring = threading.Lock()

    @asynccontextmanager
    async def lifespan(_: FastAPI) -> AsyncIterator[None]:
        pool.open(wait=False)  # start even if the database is down; /readyz says so
        stop = asyncio.Event()
        task = asyncio.create_task(live.run(stop)) if live else None
        yield
        stop.set()
        if task:
            try:
                await asyncio.wait_for(task, timeout=10)
            except TimeoutError:
                task.cancel()
                with contextlib.suppress(asyncio.CancelledError):
                    await task
        pool.close()

    app = FastAPI(
        title="FinCore AI",
        version=__version__,
        lifespan=lifespan,
        docs_url=None,
        redoc_url=None,
        openapi_url=None,
    )  # no public schema endpoints

    requests_total = Counter(
        "fincore_ai_http_requests_total",
        "HTTP requests by method, route template, status.",
        ["method", "route", "status"],
        registry=registry,
    )
    duration = Histogram(
        "fincore_ai_http_request_duration_seconds",
        "HTTP latency by method and route template.",
        ["method", "route"],
        registry=registry,
        buckets=(0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5),
    )

    @app.middleware("http")
    async def request_id_and_metrics(
        request: Request, call_next: Callable[[Request], Awaitable[Response]]
    ) -> Response:
        rid = request.headers.get("x-request-id", "")
        request.state.request_id = rid if REQUEST_ID.fullmatch(rid) else "req_" + secrets.token_hex(12)
        start = time.perf_counter()
        response = await call_next(request)
        route = request.scope.get("route")
        label = getattr(route, "path", None) or "unmatched"  # template, never the raw path
        method = (
            request.method
            if request.method in {"GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS"}
            else "OTHER"
        )
        requests_total.labels(method, label, str(response.status_code)).inc()
        duration.labels(method, label).observe(time.perf_counter() - start)
        response.headers["X-Request-ID"] = request.state.request_id
        # Answers carry payment data: never cached, sniffed or framed (as the Go API).
        response.headers["Cache-Control"] = "no-store"
        response.headers["X-Content-Type-Options"] = "nosniff"
        response.headers["Content-Security-Policy"] = "default-src 'none'; frame-ancestors 'none'"
        log.info(
            "http request",
            extra={
                "request_id": request.state.request_id,
                "method": method,
                "route": label,
                "status": response.status_code,
            },
        )
        return response

    @app.exception_handler(ApiError)
    async def api_error(request: Request, e: ApiError) -> JSONResponse:
        return _error(request, e.status, e.code, e.message, e.headers)

    @app.exception_handler(InvalidParameter)
    async def invalid_parameter(request: Request, e: InvalidParameter) -> JSONResponse:
        return _error(request, 400, "INVALID_PARAMETER", str(e))

    @app.exception_handler(StarletteHTTPException)
    async def http_error(request: Request, e: StarletteHTTPException) -> JSONResponse:
        if e.status_code == 404:
            return _error(request, 404, "NOT_FOUND", "Resource not found.")
        if e.status_code == 405:
            return _error(request, 405, "METHOD_NOT_ALLOWED", "Method not allowed.")
        return _error(request, e.status_code, "HTTP_ERROR", "Request failed.")

    @app.exception_handler(RequestValidationError)
    async def validation_error(request: Request, _: RequestValidationError) -> JSONResponse:
        return _error(request, 400, "INVALID_REQUEST", "The request is not valid for this endpoint.")

    @app.exception_handler(PoolTimeout)
    @app.exception_handler(psycopg.OperationalError)
    async def db_unavailable(request: Request, e: Exception) -> JSONResponse:
        log.error("database unavailable: %s", e)
        return _error(
            request,
            503,
            "DATABASE_UNAVAILABLE",
            "The service is temporarily unavailable. Please retry.",
            {"Retry-After": "2"},
        )

    @app.exception_handler(Exception)
    async def unexpected(request: Request, e: Exception) -> JSONResponse:
        log.exception("internal error")
        return _error(request, 500, "INTERNAL", "An unexpected error occurred.")

    def current_user(request: Request) -> Identity:
        scheme, _, token = request.headers.get("authorization", "").partition(" ")
        if scheme.lower() != "bearer" or not token.strip():
            raise ApiError(
                401,
                "UNAUTHENTICATED",
                "Missing or invalid bearer token.",
                {"WWW-Authenticate": 'Bearer realm="fincore-ai"'},
            )
        try:
            claims = verifier.verify(token.strip())
        except InvalidToken:
            raise ApiError(
                401,
                "UNAUTHENTICATED",
                "Missing or invalid bearer token.",
                {"WWW-Authenticate": 'Bearer realm="fincore-ai"'},
            ) from None
        with pool.connection() as conn:
            row = conn.execute(
                """SELECT u.role, u.auth_version,
                          EXISTS (SELECT 1 FROM ai_live_sessions s
                                  WHERE s.session_id = %s AND s.user_id = u.id)
                   FROM ai_users u WHERE u.id = %s""",
                (claims.session_id, claims.user_id),
            ).fetchone()
        # Unknown user, a revoked token version or an ended session: same
        # answer as a bad token.
        if row is None or row[1] != claims.version or not row[2]:
            raise ApiError(
                401,
                "UNAUTHENTICATED",
                "Missing or invalid bearer token.",
                {"WWW-Authenticate": 'Bearer realm="fincore-ai"'},
            )
        return Identity(user_id=claims.user_id, role=row[0])

    def admin(user: Annotated[Identity, Depends(current_user)]) -> Identity:
        if user.role != "ADMIN":
            raise ApiError(403, "FORBIDDEN", "You do not have permission to perform this action.")
        return user

    @app.get("/healthz")
    def healthz() -> dict[str, str]:
        return {"status": "ok"}

    @app.get("/readyz")
    def readyz(request: Request) -> Any:
        try:
            with pool.connection(timeout=2) as conn:
                conn.execute("SELECT 1")
        except (PoolTimeout, psycopg.OperationalError):
            return _error(request, 503, "NOT_READY", "Database is not reachable.")
        return {"status": "ready"}

    @app.get("/v1/analytics/failures")
    def failures(request: Request, _: Annotated[Identity, Depends(admin)]) -> dict[str, Any]:
        window = parse_window(request.query_params, max_window_days)
        with pool.connection() as conn:
            return failure_analysis(conn, window)

    @app.get("/v1/analytics/accounts/{account_id}")
    def account(request: Request, account_id: str, _: Annotated[Identity, Depends(admin)]) -> dict[str, Any]:
        check_account_id(account_id)
        window = parse_window(request.query_params, max_window_days, allowed=PROFILE_PARAMS, default_days=30)
        with pool.connection() as conn:
            profile = account_profile(conn, account_id, window.start, window.end)
        if profile is None:
            raise ApiError(404, "NOT_FOUND", "Account not found.")
        return profile

    @app.get("/v1/analytics/anomalies")
    def anomaly_ranking(request: Request, _: Annotated[Identity, Depends(admin)]) -> dict[str, Any]:
        window = parse_window(request.query_params, max_window_days, allowed=ANOMALY_PARAMS, default_days=7)
        limit = parse_limit(request.query_params)
        # Scoring is CPU and memory heavy: one at a time, and the database
        # connection is returned before it starts, so other endpoints keep theirs.
        if not scoring.acquire(blocking=False):
            raise ApiError(503, "BUSY", "Another anomaly ranking is running; retry shortly.")
        try:
            with pool.connection() as conn:
                payments = load(conn, window.start, window.end, anomaly_row_cap)
            return anomalies(payments, window.start, window.end, limit)
        except WindowTooLarge:
            raise ApiError(
                400, "INVALID_PARAMETER", "Too many payments in this window to score; use a shorter window."
            ) from None
        finally:
            scoring.release()

    @app.get("/v1/analytics/live")
    def live_flags(_: Annotated[Identity, Depends(admin)]) -> dict[str, Any]:
        if live is None:
            raise ApiError(503, "LIVE_SCORING_OFF", "Live scoring is not configured (NATS_URL).")
        return live.recent()

    return app
