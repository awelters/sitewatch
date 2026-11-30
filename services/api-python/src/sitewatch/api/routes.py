"""Thin HTTP routes: parse, call a service, serialize. No business rules live here."""

from fastapi import APIRouter
from starlette.requests import Request
from starlette.responses import Response

from sitewatch.api.responses import json_response
from sitewatch.generated import api_models as m
from sitewatch.runtime import Runtime
from sitewatch.service import comparisons, health, reviews, scenes, sites
from sitewatch.validation import (
    check_scene_search_document,
    parse_cursor_param,
    parse_idempotency_key,
    parse_limit,
    parse_uuid_param,
    read_body,
    validate_model,
)

router = APIRouter()
ARTIFACT_CACHE_CONTROL = "public, max-age=31536000, immutable"


def runtime_of(request: Request) -> Runtime:
    runtime: Runtime = request.app.state.runtime
    return runtime


@router.get("/health/live")
async def get_liveness() -> Response:
    return json_response(m.Liveness(status="ok"))


@router.get("/health/ready")
async def get_readiness(request: Request) -> Response:
    readiness = await health.check_readiness(runtime_of(request))
    return json_response(
        readiness,
        200 if readiness.status == m.Status.ready else 503,
        {"Cache-Control": "no-store"},
    )


@router.get("/sites")
async def list_sites(request: Request) -> Response:
    limit = parse_limit(request.query_params)
    cursor = parse_cursor_param(request.query_params)
    return json_response(await sites.list_sites(runtime_of(request), limit, cursor))


@router.post("/sites")
async def create_site(request: Request) -> Response:
    body, document = validate_model(await read_body(request), m.SiteCreate)
    site = await sites.create_site(runtime_of(request), body, document)
    return json_response(site, 201, {"Location": f"/sites/{site.id}"})


@router.get("/sites/{site_id}")
async def get_site(request: Request, site_id: str) -> Response:
    parsed = parse_uuid_param(site_id, "siteId")
    return json_response(await sites.get_site(runtime_of(request), parsed))


@router.post("/sites/{site_id}/scene-searches")
async def search_site_scenes(request: Request, site_id: str) -> Response:
    parsed = parse_uuid_param(site_id, "siteId")
    body, document = validate_model(await read_body(request), m.SceneSearchRequest)
    check_scene_search_document(document)
    return json_response(await scenes.search_scenes(runtime_of(request), parsed, body))


@router.post("/comparisons")
async def create_comparison(request: Request) -> Response:
    key = parse_idempotency_key(request.headers)
    body, _ = validate_model(await read_body(request), m.ComparisonCreate)
    accepted = await comparisons.create_comparison(runtime_of(request), key, body)
    return json_response(accepted, 202, {"Location": accepted.jobUrl})


@router.get("/jobs/{job_id}")
async def get_job(request: Request, job_id: str) -> Response:
    parsed = parse_uuid_param(job_id, "jobId")
    return json_response(await comparisons.get_job(runtime_of(request), parsed))


@router.get("/comparisons/{comparison_id}")
async def get_comparison(request: Request, comparison_id: str) -> Response:
    parsed = parse_uuid_param(comparison_id, "comparisonId")
    return json_response(await comparisons.get_comparison(runtime_of(request), parsed))


@router.get("/comparisons/{comparison_id}/reviews")
async def list_comparison_reviews(request: Request, comparison_id: str) -> Response:
    parsed = parse_uuid_param(comparison_id, "comparisonId")
    limit = parse_limit(request.query_params)
    cursor = parse_cursor_param(request.query_params)
    return json_response(await reviews.list_reviews(runtime_of(request), parsed, limit, cursor))


@router.post("/comparisons/{comparison_id}/reviews")
async def create_comparison_review(request: Request, comparison_id: str) -> Response:
    parsed = parse_uuid_param(comparison_id, "comparisonId")
    body, _ = validate_model(await read_body(request), m.ReviewCreate)
    return json_response(await reviews.create_review(runtime_of(request), parsed, body), 201)


@router.get("/artifacts/{artifact_id}")
async def get_artifact(request: Request, artifact_id: str) -> Response:
    parsed = parse_uuid_param(artifact_id, "artifactId")
    data, sha256 = await comparisons.read_artifact(runtime_of(request), parsed)
    return Response(
        content=data,
        media_type="image/png",
        headers={
            "Cache-Control": ARTIFACT_CACHE_CONTROL,
            "ETag": f'"{sha256}"',
            "X-Content-Type-Options": "nosniff",
        },
    )
