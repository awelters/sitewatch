package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/awelters/sitewatch/services/api-go/internal/db/dbgen"
	"github.com/awelters/sitewatch/services/api-go/internal/domain"
	"github.com/awelters/sitewatch/services/api-go/internal/httpapi/apigen"
	"github.com/awelters/sitewatch/services/api-go/internal/planet"
	"github.com/awelters/sitewatch/services/api-go/internal/storage"
)

const reviewsOnComparison = 20

// errReplay is the sentinel that rolls back a comparison insert that wrote nothing.
var errReplay = errors.New("idempotency replay")

// ComparisonInput is a validated comparison request with its Idempotency-Key.
type ComparisonInput struct {
	Key      string
	SiteID   uuid.UUID
	BeforeID uuid.UUID
	AfterID  uuid.UUID
}

// InitialProvenance is the provenance stored when the comparison is requested; the worker fills in
// the sources actually used and the render time.
func InitialProvenance(d planet.Descriptor, beforeItem, afterItem string) apigen.Provenance {
	p := apigen.Provenance{
		DataMode:      apigen.DataMode(d.DataMode),
		Provider:      d.Name,
		Collection:    d.Collection,
		Attribution:   d.Attribution,
		License:       d.License,
		SourceItemIds: []string{beforeItem, afterItem},
	}
	if d.Mosaicking != "" {
		m := apigen.ProvenanceMosaicking(d.Mosaicking)
		p.Mosaicking = &m
	}
	return p
}

func accepted(jobID, comparisonID uuid.UUID, state string) apigen.JobAccepted {
	return apigen.JobAccepted{
		JobId:        jobID,
		ComparisonId: comparisonID,
		State:        apigen.JobState(state),
		JobUrl:       "/jobs/" + jobID.String(),
	}
}

// CreateComparison persists the comparison and its job in one transaction (no provider call), or
// replays the existing work for the same Idempotency-Key and request.
func (s *Service) CreateComparison(ctx context.Context, in ComparisonInput) (apigen.JobAccepted, error) {
	descriptor := s.opts.Provider.Descriptor()
	if _, err := s.q.GetSite(ctx, in.SiteID); err != nil {
		if isNoRows(err) {
			return apigen.JobAccepted{}, domain.NotFound("The site")
		}
		return apigen.JobAccepted{}, fmt.Errorf("get site: %w", err)
	}
	before, err := s.q.GetSceneRef(ctx, in.BeforeID)
	if err != nil {
		if isNoRows(err) {
			return apigen.JobAccepted{}, domain.NotFound("beforeSceneId")
		}
		return apigen.JobAccepted{}, fmt.Errorf("get before scene: %w", err)
	}
	after, err := s.q.GetSceneRef(ctx, in.AfterID)
	if err != nil {
		if isNoRows(err) {
			return apigen.JobAccepted{}, domain.NotFound("afterSceneId")
		}
		return apigen.JobAccepted{}, fmt.Errorf("get after scene: %w", err)
	}

	var issues []domain.FieldIssue
	switch {
	case in.BeforeID == in.AfterID:
		issues = append(issues, domain.FieldIssue{Pointer: "/afterSceneId", Message: "the two scenes must be different"})
	case !before.AcquiredAt.Before(after.AcquiredAt):
		issues = append(issues, domain.FieldIssue{Pointer: "/beforeSceneId", Message: "beforeSceneId must be acquired strictly earlier than afterSceneId"})
	}
	for _, check := range []struct {
		pointer string
		row     dbgen.GetSceneRefRow
	}{{"/beforeSceneId", before}, {"/afterSceneId", after}} {
		if check.row.Provider != descriptor.Name || check.row.Collection != descriptor.Collection {
			issues = append(issues, domain.FieldIssue{Pointer: check.pointer, Message: "the scene belongs to a different data source than this server"})
			continue
		}
		intersects, err := s.q.SceneRefIntersectsSite(ctx, dbgen.SceneRefIntersectsSiteParams{SceneID: check.row.ID, SiteID: in.SiteID})
		if err != nil {
			return apigen.JobAccepted{}, fmt.Errorf("check scene intersection: %w", err)
		}
		if !intersects {
			issues = append(issues, domain.FieldIssue{Pointer: check.pointer, Message: "the scene footprint does not intersect the site"})
		}
	}
	if len(issues) > 0 {
		return apigen.JobAccepted{}, domain.ValidationFailed("", issues...)
	}

	digest := domain.RequestHash(in.SiteID, in.BeforeID, in.AfterID)
	renderParams, err := json.Marshal(apigen.RenderParameters{
		Width: descriptor.RenderWidth, Height: descriptor.RenderHeight, BandCombination: apigen.TrueColor,
	})
	if err != nil {
		return apigen.JobAccepted{}, fmt.Errorf("encode render parameters: %w", err)
	}
	provenance, err := json.Marshal(InitialProvenance(descriptor, before.ItemID, after.ItemID))
	if err != nil {
		return apigen.JobAccepted{}, fmt.Errorf("encode provenance: %w", err)
	}

	var result apigen.JobAccepted
	err = s.inTx(ctx, pgx.TxOptions{}, func(_ pgx.Tx, q *dbgen.Queries) error {
		created, err := q.CreateComparison(ctx, dbgen.CreateComparisonParams{
			SiteID: in.SiteID, BeforeSceneID: in.BeforeID, AfterSceneID: in.AfterID,
			IdempotencyKey: in.Key, RequestHash: digest, DataMode: descriptor.DataMode,
			RenderParameters: renderParams, Provenance: provenance,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return errReplay // nothing was written; roll back and read the existing work
		}
		if err != nil {
			return fmt.Errorf("create comparison: %w", err)
		}
		job, err := q.CreateJob(ctx, dbgen.CreateJobParams{
			ComparisonID: created.ID, MaxAttempts: s.opts.JobMaxAttempts, RunAfter: s.now(),
		})
		if err != nil {
			return fmt.Errorf("create job: %w", err)
		}
		result = accepted(job.ID, created.ID, job.State)
		return nil
	})
	switch {
	case err == nil:
		return result, nil
	case !errors.Is(err, errReplay):
		return apigen.JobAccepted{}, err
	}

	existing, err := s.q.GetComparisonByIdempotencyKey(ctx, in.Key)
	if err != nil {
		return apigen.JobAccepted{}, fmt.Errorf("read idempotent comparison: %w", err)
	}
	if existing.RequestHash != digest {
		return apigen.JobAccepted{}, domain.IdempotencyConflict()
	}
	return accepted(existing.JobID, existing.ComparisonID, existing.State), nil
}

// GetJob returns a job's state, timestamps and result link or safe failure.
func (s *Service) GetJob(ctx context.Context, id uuid.UUID) (apigen.Job, error) {
	row, err := s.q.GetJob(ctx, id)
	if err != nil {
		if isNoRows(err) {
			return apigen.Job{}, domain.NotFound("The job")
		}
		return apigen.Job{}, fmt.Errorf("get job: %w", err)
	}
	return jobModel(row), nil
}

// GetComparison reads provenance, artifacts and the first review page from one snapshot, so they
// cannot straddle a job's publication.
func (s *Service) GetComparison(ctx context.Context, id uuid.UUID) (apigen.Comparison, error) {
	var out apigen.Comparison
	err := s.inTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(_ pgx.Tx, q *dbgen.Queries) error {
		row, err := q.GetComparison(ctx, id)
		if err != nil {
			if isNoRows(err) {
				return domain.NotFound("The comparison")
			}
			return fmt.Errorf("get comparison: %w", err)
		}
		beforeRow, err := q.GetSceneRef(ctx, row.BeforeSceneID)
		if err != nil {
			return fmt.Errorf("get before scene: %w", err)
		}
		afterRow, err := q.GetSceneRef(ctx, row.AfterSceneID)
		if err != nil {
			return fmt.Errorf("get after scene: %w", err)
		}
		artifacts, err := q.ListArtifactsForComparison(ctx, id)
		if err != nil {
			return fmt.Errorf("list artifacts: %w", err)
		}
		reviews, err := q.ListReviewsForComparison(ctx, dbgen.ListReviewsForComparisonParams{ComparisonID: id, Limit: reviewsOnComparison})
		if err != nil {
			return fmt.Errorf("list reviews: %w", err)
		}
		count, err := q.CountReviewsForComparison(ctx, id)
		if err != nil {
			return fmt.Errorf("count reviews: %w", err)
		}
		before, err := sceneFields(beforeRow).scene()
		if err != nil {
			return err
		}
		after, err := sceneFields(afterRow).scene()
		if err != nil {
			return err
		}
		var render apigen.RenderParameters
		if err := json.Unmarshal(row.RenderParameters, &render); err != nil {
			return fmt.Errorf("decode render parameters: %w", err)
		}
		var provenance apigen.Provenance
		if err := json.Unmarshal(row.Provenance, &provenance); err != nil {
			return fmt.Errorf("decode provenance: %w", err)
		}
		if provenance.SourceItemIds == nil {
			provenance.SourceItemIds = []string{}
		}
		models := make([]apigen.Artifact, 0, len(artifacts))
		for _, a := range artifacts {
			models = append(models, artifactModel(a))
		}
		out = apigen.Comparison{
			Id: row.ID, SiteId: row.SiteID, JobId: row.JobID, DataMode: apigen.DataMode(row.DataMode),
			BeforeScene: before, AfterScene: after, RenderParameters: render, Provenance: provenance,
			Artifacts: models, Reviews: reviewModels(reviews), ReviewCount: int(count), CreatedAt: utc(row.CreatedAt),
		}
		return nil
	})
	if err != nil {
		return apigen.Comparison{}, err
	}
	return out, nil
}

// ReadArtifact returns the image bytes and SHA-256 for an artifact of a succeeded job.
func (s *Service) ReadArtifact(ctx context.Context, id uuid.UUID) ([]byte, string, error) {
	row, err := s.q.GetArtifact(ctx, id)
	if err != nil {
		if isNoRows(err) {
			return nil, "", domain.NotFound("The artifact")
		}
		return nil, "", fmt.Errorf("get artifact: %w", err)
	}
	data, err := s.opts.Store.Read(row.StorageKey)
	if err != nil {
		if errors.Is(err, storage.ErrMissing) || errors.Is(err, storage.ErrInvalidKey) || errors.Is(err, storage.ErrTooLarge) {
			return nil, "", domain.NotFound("The artifact content")
		}
		return nil, "", fmt.Errorf("read artifact: %w", err)
	}
	if sum := sha256Hex(data); sum != row.Sha256 {
		s.log(ctx).Error("artifact_digest_mismatch", "artifact_id", id.String())
		return nil, "", domain.Internal()
	}
	return data, row.Sha256, nil
}
