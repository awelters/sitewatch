"""Append-only analyst reviews."""

from uuid import UUID

from sitewatch.cursors import InvalidCursor, decode_seq, encode_seq
from sitewatch.errors import field_error, not_found
from sitewatch.generated import api_models as m
from sitewatch.generated.db import comparisons as comparison_queries
from sitewatch.generated.db import reviews as review_queries
from sitewatch.runtime import Runtime
from sitewatch.service.mappers import review_model
from sitewatch.validation import clean_text

ACTOR_LABEL = "local-demo-user"


async def create_review(rt: Runtime, comparison_id: UUID, request: m.ReviewCreate) -> m.Review:
    note = clean_text(request.note, "/note")
    async with rt.connection() as conn:
        if await comparison_queries.get_comparison(conn, id_=comparison_id) is None:
            raise not_found("The comparison")
        row = await review_queries.create_review(
            conn,
            comparison_id=comparison_id,
            decision=request.decision.value,
            note=note,
            actor_label=ACTOR_LABEL,
        )
    if row is None:
        raise RuntimeError("CreateReview returned no row")
    return review_model(row)


async def list_reviews(
    rt: Runtime, comparison_id: UUID, limit: int, cursor: str | None
) -> m.ReviewList:
    before = None
    if cursor is not None:
        try:
            before = decode_seq(cursor, str(comparison_id))
        except InvalidCursor as err:
            raise field_error("cursor", f"cursor is invalid: {err}") from None
    async with rt.connection() as conn:
        if await comparison_queries.get_comparison(conn, id_=comparison_id) is None:
            raise not_found("The comparison")
        if before is None:
            rows = await review_queries.list_reviews_for_comparison(
                conn, comparison_id=comparison_id, limit=limit + 1
            )
        else:
            rows = await review_queries.list_reviews_for_comparison_before(
                conn, comparison_id=comparison_id, seq=before, limit=limit + 1
            )
    page = list(rows[:limit])
    return m.ReviewList.model_validate(
        {
            "items": [review_model(r) for r in page],
            "nextCursor": encode_seq(str(comparison_id), page[-1].seq)
            if len(rows) > limit
            else None,
        }
    )
