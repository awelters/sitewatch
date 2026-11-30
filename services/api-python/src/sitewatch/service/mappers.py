"""Generated database rows -> generated API transport models. Rows never leave the service layer."""

import json
from typing import Any, Protocol
from uuid import UUID

from sitewatch.generated import api_models as m
from sitewatch.generated.db import models as db_models
from sitewatch.generated.db.jobs import GetJobRow


class SiteRow(Protocol):
    id_: UUID
    name: str
    description: str | None
    geometry_geojson: str
    area_square_meters: float
    created_at: Any


class SceneRow(Protocol):
    id_: UUID
    provider: str
    collection: str
    item_id: str
    acquired_at: Any
    cloud_cover_percent: Any
    footprint_geojson: str


def site_fields(row: SiteRow) -> dict[str, Any]:
    return {
        "id": row.id_,
        "name": row.name,
        "description": row.description,
        "geometry": json.loads(row.geometry_geojson),
        "areaSquareMeters": row.area_square_meters,
        "createdAt": row.created_at,
    }


def site_model(row: SiteRow) -> m.Site:
    return m.Site.model_validate(site_fields(row))


def scene_model(row: SceneRow) -> m.Scene:
    return m.Scene.model_validate(
        {
            "id": row.id_,
            "provider": row.provider,
            "collection": row.collection,
            "itemId": row.item_id,
            "acquiredAt": row.acquired_at,
            "cloudCoverPercent": (
                None if row.cloud_cover_percent is None else float(row.cloud_cover_percent)
            ),
            "footprint": json.loads(row.footprint_geojson),
        }
    )


def review_model(row: db_models.Review) -> m.Review:
    return m.Review.model_validate(
        {
            "id": row.id_,
            "comparisonId": row.comparison_id,
            "decision": row.decision,
            "note": row.note,
            "actorLabel": row.actor_label,
            "createdAt": row.created_at,
        }
    )


def artifact_model(row: db_models.Artifact) -> m.Artifact:
    return m.Artifact.model_validate(
        {
            "id": row.id_,
            "role": row.role,
            "url": f"/artifacts/{row.id_}",
            "mediaType": row.media_type,
            "width": row.width,
            "height": row.height,
            "crs": row.crs,
            "bounds": {
                "west": row.bound_west,
                "south": row.bound_south,
                "east": row.bound_east,
                "north": row.bound_north,
            },
            "sha256": row.sha256,
            "acquiredAt": row.acquired_at,
        }
    )


def job_model(row: GetJobRow) -> m.Job:
    failure = None
    if row.state == "failed":
        failure = {
            "code": row.failure_code,
            "message": row.failure_message,
            "retryable": row.failure_retryable,
        }
    return m.Job.model_validate(
        {
            "id": row.id_,
            "comparisonId": row.comparison_id,
            "state": row.state,
            "attempts": row.attempts,
            "maxAttempts": row.max_attempts,
            "createdAt": row.created_at,
            "updatedAt": row.updated_at,
            "startedAt": row.started_at,
            "finishedAt": row.finished_at,
            "nextAttemptAt": row.run_after if row.state == "queued" else None,
            "failure": failure,
            "comparisonUrl": (
                f"/comparisons/{row.comparison_id}" if row.state == "succeeded" else None
            ),
        }
    )
