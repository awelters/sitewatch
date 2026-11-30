"""FastAPI application factory. The OpenAPI document under contracts/ is the contract, so the
framework's own schema, docs and 422 handling are switched off."""

from collections.abc import AsyncIterator
from contextlib import asynccontextmanager
from typing import cast

from fastapi import FastAPI
from starlette.exceptions import HTTPException as StarletteHTTPException
from starlette.requests import Request
from starlette.responses import Response

from sitewatch.api.middleware import RequestContextMiddleware
from sitewatch.api.responses import problem_response
from sitewatch.api.routes import router
from sitewatch.config import Settings
from sitewatch.errors import ApiError
from sitewatch.generated.api_models import ProblemCode
from sitewatch.providers.base import ImageryProvider
from sitewatch.runtime import Runtime, create_runtime


async def _api_error(request: Request, exc: Exception) -> Response:
    error = cast(ApiError, exc)
    return problem_response(error, request.state.request_id, request.url.path)


def _allowed_methods(request: Request) -> str:
    """Every method any route accepts on this path (Starlette reports only the first route's)."""
    methods: set[str] = set()
    for route in router.routes:
        regex = getattr(route, "path_regex", None)
        if regex is not None and regex.match(request.url.path):
            methods |= set(getattr(route, "methods", None) or ())
    if "GET" in methods:
        methods.discard("HEAD")
    return ", ".join(sorted(methods))


async def _http_error(request: Request, exc: Exception) -> Response:
    http_error = cast(StarletteHTTPException, exc)
    status = http_error.status_code
    if status == 404:
        error = ApiError(404, ProblemCode.not_found, "No such resource.")
    elif status == 405:
        error = ApiError(
            405,
            ProblemCode.validation_failed,
            "The method is not allowed for this resource.",
            headers={"Allow": _allowed_methods(request)},
        )
    else:
        error = ApiError(status, ProblemCode.internal_error, "The request failed.")
    return problem_response(error, request.state.request_id, request.url.path)


def create_app(
    settings: Settings | None = None,
    *,
    runtime: Runtime | None = None,
    provider: ImageryProvider | None = None,
) -> FastAPI:
    """`runtime` lets tests inject a pool; otherwise the lifespan builds and closes one."""
    config = settings or Settings()

    @asynccontextmanager
    async def lifespan(app: FastAPI) -> AsyncIterator[None]:
        active = runtime or await create_runtime(
            config, application_name="sitewatch-api", provider=provider
        )
        app.state.runtime = active
        try:
            yield
        finally:
            if runtime is None:
                await active.aclose()

    app = FastAPI(
        title="SiteWatch API",
        docs_url=None,
        redoc_url=None,
        openapi_url=None,
        redirect_slashes=False,
        lifespan=lifespan,
    )
    app.add_exception_handler(ApiError, _api_error)
    app.add_exception_handler(StarletteHTTPException, _http_error)
    app.include_router(router)
    app.add_middleware(RequestContextMiddleware)
    return app
