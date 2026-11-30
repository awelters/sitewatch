-- Append-only reviews (the table rejects UPDATE and DELETE).
--
-- `seq` is allocated from one sequence, so it is the history order and the pagination cursor.
-- Allocation order is not strictly commit order: a reader paging newest-first may briefly miss a
-- review that is still being committed, and sees it on the next read. This is accepted for a
-- single-analyst demo and is the documented ordering of the API.

-- name: CreateReview :one
INSERT INTO reviews (comparison_id, decision, note, actor_label)
VALUES ($1, $2, $3, $4)
RETURNING id, comparison_id, decision, note, actor_label, created_at, seq;

-- Newest first (first page).
-- name: ListReviewsForComparison :many
SELECT id, comparison_id, decision, note, actor_label, created_at, seq
FROM reviews
WHERE comparison_id = $1
ORDER BY seq DESC
LIMIT $2;

-- Older reviews: continue after the last `seq` of the previous page.
-- name: ListReviewsForComparisonBefore :many
SELECT id, comparison_id, decision, note, actor_label, created_at, seq
FROM reviews
WHERE comparison_id = $1 AND seq < $2
ORDER BY seq DESC
LIMIT $3;

-- name: CountReviewsForComparison :one
SELECT count(*) AS review_count
FROM reviews
WHERE comparison_id = $1;
