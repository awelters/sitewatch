package service

import (
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/awelters/sitewatch/services/api-go/internal/db/dbgen"
	"github.com/awelters/sitewatch/services/api-go/internal/httpapi/apigen"
)

func utc(t time.Time) time.Time { return t.UTC() }

func utcPtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	v := t.UTC()
	return &v
}

// siteFields is the shared shape of every site row the generated queries return.
type siteFields struct {
	ID               uuid.UUID
	Name             string
	Description      *string
	GeometryGeojson  string
	AreaSquareMeters float64
	CreatedAt        time.Time
}

func multiPolygon(text string) (apigen.MultiPolygon, error) {
	var mp apigen.MultiPolygon
	if err := json.Unmarshal([]byte(text), &mp); err != nil {
		return apigen.MultiPolygon{}, fmt.Errorf("decode geometry: %w", err)
	}
	if mp.Coordinates == nil {
		mp.Coordinates = [][][][]float64{}
	}
	return mp, nil
}

func geometry(text string) (apigen.Geometry, error) {
	mp, err := multiPolygon(text)
	if err != nil {
		return apigen.Geometry{}, err
	}
	var g apigen.Geometry
	if err := g.FromMultiPolygon(mp); err != nil {
		return apigen.Geometry{}, fmt.Errorf("encode geometry: %w", err)
	}
	return g, nil
}

func (f siteFields) site() (apigen.Site, error) {
	g, err := geometry(f.GeometryGeojson)
	if err != nil {
		return apigen.Site{}, err
	}
	return apigen.Site{
		Id:               f.ID,
		Name:             f.Name,
		Description:      f.Description,
		Geometry:         g,
		AreaSquareMeters: f.AreaSquareMeters,
		CreatedAt:        utc(f.CreatedAt),
	}, nil
}

// sceneFields is the shared shape of every scene row the generated queries return.
type sceneFields struct {
	ID                uuid.UUID
	Provider          string
	Collection        string
	ItemID            string
	AcquiredAt        time.Time
	CloudCoverPercent pgtype.Numeric
	FootprintGeojson  string
	Metadata          []byte
	FirstSeenAt       time.Time
	LastSeenAt        time.Time
}

func (f sceneFields) scene() (apigen.Scene, error) {
	fp, err := multiPolygon(f.FootprintGeojson)
	if err != nil {
		return apigen.Scene{}, err
	}
	var cloud *float64
	if f.CloudCoverPercent.Valid {
		v, err := f.CloudCoverPercent.Float64Value()
		if err != nil {
			return apigen.Scene{}, fmt.Errorf("decode cloud cover: %w", err)
		}
		cloud = &v.Float64
	}
	return apigen.Scene{
		Id:                f.ID,
		Provider:          f.Provider,
		Collection:        f.Collection,
		ItemId:            f.ItemID,
		AcquiredAt:        utc(f.AcquiredAt),
		CloudCoverPercent: cloud,
		Footprint:         fp,
	}, nil
}

// numeric converts a provider cloud-cover percentage to the numeric(5,2) column value; nil is NULL.
func numeric(v *float64) (pgtype.Numeric, error) {
	if v == nil {
		return pgtype.Numeric{}, nil
	}
	var n pgtype.Numeric
	if err := n.Scan(strconv.FormatFloat(*v, 'f', -1, 64)); err != nil {
		return pgtype.Numeric{}, fmt.Errorf("encode cloud cover: %w", err)
	}
	return n, nil
}

func reviewModel(r dbgen.Review) apigen.Review {
	return apigen.Review{
		Id:           r.ID,
		ComparisonId: r.ComparisonID,
		Decision:     apigen.ReviewDecision(r.Decision),
		Note:         r.Note,
		ActorLabel:   r.ActorLabel,
		CreatedAt:    utc(r.CreatedAt),
	}
}

func reviewModels(rows []dbgen.Review) []apigen.Review {
	out := make([]apigen.Review, 0, len(rows))
	for _, r := range rows {
		out = append(out, reviewModel(r))
	}
	return out
}

func artifactModel(a dbgen.Artifact) apigen.Artifact {
	return apigen.Artifact{
		Id:        a.ID,
		Role:      apigen.ArtifactRole(a.Role),
		Url:       "/artifacts/" + a.ID.String(),
		MediaType: apigen.ArtifactMediaType(a.MediaType),
		Width:     int(a.Width),
		Height:    int(a.Height),
		Crs:       apigen.ArtifactCrs(a.Crs),
		Bounds: apigen.Bounds{
			West: a.BoundWest, South: a.BoundSouth, East: a.BoundEast, North: a.BoundNorth,
		},
		Sha256:     a.Sha256,
		AcquiredAt: utc(a.AcquiredAt),
	}
}

func jobModel(r dbgen.GetJobRow) apigen.Job {
	job := apigen.Job{
		Id:           r.ID,
		ComparisonId: r.ComparisonID,
		State:        apigen.JobState(r.State),
		Attempts:     int(r.Attempts),
		MaxAttempts:  int(r.MaxAttempts),
		CreatedAt:    utc(r.CreatedAt),
		UpdatedAt:    utc(r.UpdatedAt),
		StartedAt:    utcPtr(r.StartedAt),
		FinishedAt:   utcPtr(r.FinishedAt),
	}
	if r.State == string(apigen.Queued) {
		next := utc(r.RunAfter)
		job.NextAttemptAt = &next
	}
	if r.State == string(apigen.Failed) && r.FailureCode != nil && r.FailureMessage != nil && r.FailureRetryable != nil {
		job.Failure = &apigen.JobFailure{
			Code:      apigen.JobFailureCode(*r.FailureCode),
			Message:   *r.FailureMessage,
			Retryable: *r.FailureRetryable,
		}
	}
	if r.State == string(apigen.Succeeded) {
		url := "/comparisons/" + r.ComparisonID.String()
		job.ComparisonUrl = &url
	}
	return job
}
