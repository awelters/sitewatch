"""Pure ASGI middleware: request id, access log, and the last-resort error boundary."""

import time
import uuid
from typing import Any

import asyncpg
import structlog
from starlette.datastructures import Headers, MutableHeaders
from starlette.types import ASGIApp, Message, Receive, Scope, Send

from sitewatch.api.responses import problem_response
from sitewatch.errors import ApiError, internal_error, unavailable
from sitewatch.logs import get_logger
from sitewatch.validation import request_id_from

_log = get_logger("sitewatch.http")

_UNAVAILABLE = (
    ConnectionError,
    TimeoutError,
    OSError,
    asyncpg.PostgresConnectionError,
    asyncpg.InterfaceError,
    asyncpg.QueryCanceledError,
    asyncpg.TooManyConnectionsError,
)


def classify_unexpected(exc: BaseException) -> ApiError:
    """A dependency outage is a retryable 503; anything else is a safe 500."""
    if isinstance(exc, _UNAVAILABLE):
        return unavailable()
    return internal_error()


class RequestContextMiddleware:
    def __init__(self, app: ASGIApp) -> None:
        self.app = app

    async def __call__(self, scope: Scope, receive: Receive, send: Send) -> None:
        if scope["type"] != "http":
            await self.app(scope, receive, send)
            return
        request_id = request_id_from(Headers(scope=scope)) or uuid.uuid4().hex
        scope.setdefault("state", {})["request_id"] = request_id
        structlog.contextvars.bind_contextvars(request_id=request_id)
        status = 500
        started = False

        async def send_with_request_id(message: Message) -> None:
            nonlocal status, started
            if message["type"] == "http.response.start":
                status, started = message["status"], True
                MutableHeaders(scope=message)["X-Request-Id"] = request_id
            await send(message)

        begun = time.perf_counter()
        try:
            await self.app(scope, receive, send_with_request_id)
        except Exception as exc:
            error = classify_unexpected(exc)
            _log.error("unhandled_error", error_type=type(exc).__name__, exc_info=exc)
            if started:
                raise
            response = problem_response(error, request_id, scope.get("path"))
            await response(scope, receive, send_with_request_id)
        finally:
            fields: dict[str, Any] = {
                "method": scope["method"],
                "path": scope["path"],
                "status": status,
                "duration_ms": round((time.perf_counter() - begun) * 1000, 1),
            }
            _log.info("request", **fields)
            structlog.contextvars.clear_contextvars()
