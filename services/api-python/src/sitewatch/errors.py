"""Application errors and their `application/problem+json` representation."""

from dataclasses import dataclass

from sitewatch.generated.api_models import FieldError, Problem, ProblemCode

PROBLEM_MEDIA_TYPE = "application/problem+json"
MAX_FIELD_ERRORS = 50

_TITLES: dict[ProblemCode, str] = {
    ProblemCode.validation_failed: "Validation failed",
    ProblemCode.not_found: "Not found",
    ProblemCode.conflict: "Conflict",
    ProblemCode.idempotency_conflict: "Idempotency key reused with a different request",
    ProblemCode.upstream_denied: "Imagery provider denied access",
    ProblemCode.upstream_rate_limited: "Imagery provider rate limit reached",
    ProblemCode.upstream_timeout: "Imagery provider timed out",
    ProblemCode.upstream_unavailable: "Imagery provider unavailable",
    ProblemCode.unavailable: "Service temporarily unavailable",
    ProblemCode.internal_error: "Internal error",
}


@dataclass(frozen=True, slots=True)
class FieldIssue:
    pointer: str
    message: str


class ApiError(Exception):
    def __init__(
        self,
        status: int,
        code: ProblemCode,
        detail: str | None = None,
        *,
        errors: list[FieldIssue] | None = None,
        retry_after: int | None = None,
        headers: dict[str, str] | None = None,
    ) -> None:
        super().__init__(detail or code.value)
        self.status = status
        self.code = code
        self.detail = detail
        self.errors = errors or []
        self.retry_after = retry_after
        self.headers = headers or {}


def validation_failed(*issues: FieldIssue, detail: str | None = None) -> ApiError:
    return ApiError(
        400,
        ProblemCode.validation_failed,
        detail or "The request is invalid.",
        errors=list(issues),
    )


def field_error(pointer: str, message: str) -> ApiError:
    return validation_failed(FieldIssue(pointer, message))


def not_found(what: str) -> ApiError:
    return ApiError(404, ProblemCode.not_found, f"{what} was not found.")


def unavailable(detail: str = "A dependency is temporarily unavailable.") -> ApiError:
    return ApiError(503, ProblemCode.unavailable, detail, retry_after=5)


def internal_error() -> ApiError:
    return ApiError(500, ProblemCode.internal_error, "An unexpected error occurred.")


def build_problem(error: ApiError, request_id: str, instance: str | None) -> Problem:
    return Problem(
        type="about:blank",
        title=_TITLES[error.code],
        status=error.status,
        detail=error.detail[:1000] if error.detail else None,
        instance=instance[:500] if instance else None,
        code=error.code,
        requestId=request_id,
        errors=[
            FieldError(pointer=i.pointer[:256], message=i.message[:500])
            for i in error.errors[:MAX_FIELD_ERRORS]
        ]
        or None,
        retryAfterSeconds=error.retry_after,
    )
