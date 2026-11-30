"""HTTP response helpers: JSON bodies and `application/problem+json` problems."""

import json
from typing import Any

from pydantic import BaseModel
from starlette.responses import Response

from sitewatch.errors import PROBLEM_MEDIA_TYPE, ApiError, build_problem


def json_response(
    payload: BaseModel, status: int = 200, headers: dict[str, str] | None = None
) -> Response:
    return Response(
        content=payload.model_dump_json(),
        status_code=status,
        media_type="application/json",
        headers=headers,
    )


def problem_response(error: ApiError, request_id: str, instance: str | None) -> Response:
    problem = build_problem(error, request_id, instance)
    body: dict[str, Any] = problem.model_dump(mode="json", exclude_none=True)
    headers = dict(error.headers)
    if error.retry_after is not None:
        headers["Retry-After"] = str(error.retry_after)
    return Response(
        content=json.dumps(body, ensure_ascii=False, separators=(",", ":")),
        status_code=error.status,
        media_type=PROBLEM_MEDIA_TYPE,
        headers=headers,
    )
