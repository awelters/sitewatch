package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"

	"github.com/google/uuid"

	"github.com/awelters/sitewatch/services/api-go/internal/db/dbgen"
	"github.com/awelters/sitewatch/services/api-go/internal/domain"
	"github.com/awelters/sitewatch/services/api-go/internal/httpapi/apigen"
)

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// ReviewInput is a validated review request.
type ReviewInput struct {
	ComparisonID uuid.UUID
	Decision     apigen.ReviewDecision
	Note         *string
}

// CreateReview appends an analyst review; reviews are never edited or deleted.
func (s *Service) CreateReview(ctx context.Context, in ReviewInput) (apigen.Review, error) {
	if _, err := s.q.GetComparison(ctx, in.ComparisonID); err != nil {
		if isNoRows(err) {
			return apigen.Review{}, domain.NotFound("The comparison")
		}
		return apigen.Review{}, fmt.Errorf("get comparison: %w", err)
	}
	row, err := s.q.CreateReview(ctx, dbgen.CreateReviewParams{
		ComparisonID: in.ComparisonID, Decision: string(in.Decision), Note: in.Note, ActorLabel: domain.ActorLabel,
	})
	if err != nil {
		return apigen.Review{}, fmt.Errorf("create review: %w", err)
	}
	return reviewModel(row), nil
}

// ListReviews pages a comparison's reviews newest first by their append sequence.
func (s *Service) ListReviews(ctx context.Context, comparisonID uuid.UUID, limit int, cursor *string) (apigen.ReviewList, error) {
	binding := comparisonID.String()
	var before int64
	if cursor != nil {
		seq, err := domain.DecodeSeq(*cursor, binding)
		if err != nil {
			return apigen.ReviewList{}, domain.FieldError("cursor", fmt.Sprintf("cursor is invalid: %v", err))
		}
		before = seq
	}
	if _, err := s.q.GetComparison(ctx, comparisonID); err != nil {
		if isNoRows(err) {
			return apigen.ReviewList{}, domain.NotFound("The comparison")
		}
		return apigen.ReviewList{}, fmt.Errorf("get comparison: %w", err)
	}
	var rows []dbgen.Review
	var err error
	fetch := int32(limit + 1) //nolint:gosec // limit is validated to 1..100
	if cursor == nil {
		rows, err = s.q.ListReviewsForComparison(ctx, dbgen.ListReviewsForComparisonParams{ComparisonID: comparisonID, Limit: fetch})
	} else {
		rows, err = s.q.ListReviewsForComparisonBefore(ctx, dbgen.ListReviewsForComparisonBeforeParams{ComparisonID: comparisonID, Seq: before, Limit: fetch})
	}
	if err != nil {
		return apigen.ReviewList{}, fmt.Errorf("list reviews: %w", err)
	}
	page := rows
	var next *string
	if len(rows) > limit {
		page = rows[:limit]
		token, err := domain.EncodeSeq(binding, page[len(page)-1].Seq)
		if err != nil {
			return apigen.ReviewList{}, fmt.Errorf("encode cursor: %w", err)
		}
		next = &token
	}
	return apigen.ReviewList{Items: reviewModels(page), NextCursor: next}, nil
}
