package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/awelters/sitewatch/services/api-go/internal/db"
	"github.com/awelters/sitewatch/services/api-go/internal/db/dbgen"
	"github.com/awelters/sitewatch/services/api-go/internal/domain"
	"github.com/awelters/sitewatch/services/api-go/internal/httpapi/apigen"
	"github.com/awelters/sitewatch/services/api-go/internal/planet"
)

const (
	searchCursorKind  = "scene-search"
	maxSearchWindow   = 366 * 24 * time.Hour
	defaultSceneLimit = 20
)

// SearchInput is a validated scene search request.
type SearchInput struct {
	SiteID        uuid.UUID
	Start         time.Time
	End           time.Time
	MaxCloudCover *float64
	Limit         *int
	Cursor        *string
}

// ProviderAPIError maps a provider failure to the HTTP error for a search.
func ProviderAPIError(err *planet.Error) *domain.Error {
	switch err.Code {
	case planet.CodeUpstreamDenied:
		return &domain.Error{Status: 502, Code: domain.CodeUpstreamDenied, Detail: err.Message()}
	case planet.CodeUpstreamRateLimited:
		return &domain.Error{Status: 429, Code: domain.CodeUpstreamRateLimited, Detail: err.Message(), RetryAfter: err.RetryAfter}
	case planet.CodeUpstreamTimeout:
		return &domain.Error{Status: 504, Code: domain.CodeUpstreamTimeout, Detail: err.Message()}
	default:
		retry := 5
		if err.RetryAfter != nil {
			retry = *err.RetryAfter
		}
		return &domain.Error{Status: 503, Code: domain.CodeUpstreamUnavailable, Detail: err.Message(), RetryAfter: &retry}
	}
}

func searchBinding(site uuid.UUID, start, end time.Time, maxCloud *float64) string {
	encoded, _ := json.Marshal([]any{
		site.String(), start.UTC().Format(time.RFC3339Nano), end.UTC().Format(time.RFC3339Nano), maxCloud,
	})
	return string(encoded)
}

func uuidAfter(a, b uuid.UUID) bool { return bytes.Compare(a[:], b[:]) > 0 }

type position struct {
	at time.Time
	id uuid.UUID
}

func (p position) isBefore(at time.Time, id uuid.UUID) bool {
	if !at.Equal(p.at) {
		return at.After(p.at)
	}
	return uuidAfter(id, p.id)
}

// SearchScenes asks the provider (no database connection is held meanwhile), remembers the scenes
// whose footprint intersects the site in ONE transaction, and pages them oldest first by
// (acquired_at, id).
func (s *Service) SearchScenes(ctx context.Context, in SearchInput) (apigen.SceneSearchResult, error) {
	start, end := in.Start.UTC(), in.End.UTC()
	if !end.After(start) {
		return apigen.SceneSearchResult{}, domain.FieldError("/endTime", "endTime must be after startTime")
	}
	if end.Sub(start) > maxSearchWindow {
		return apigen.SceneSearchResult{}, domain.FieldError("/endTime", "the search interval may span at most 366 days")
	}
	limit := defaultSceneLimit
	if in.Limit != nil {
		limit = *in.Limit
	}
	binding := searchBinding(in.SiteID, start, end, in.MaxCloudCover)
	var after *position
	if in.Cursor != nil {
		at, id, err := domain.DecodeTimeID(*in.Cursor, searchCursorKind, binding)
		if err != nil {
			return apigen.SceneSearchResult{}, domain.FieldError("/cursor", fmt.Sprintf("cursor is invalid: %v", err))
		}
		after = &position{at: at, id: id}
	}

	site, err := s.q.GetSite(ctx, in.SiteID)
	if err != nil {
		if isNoRows(err) {
			return apigen.SceneSearchResult{}, domain.NotFound("The site")
		}
		return apigen.SceneSearchResult{}, fmt.Errorf("get site: %w", err)
	}

	searchedAt := s.now()
	candidates, err := s.opts.Provider.Search(ctx, planet.SearchQuery{
		SiteName: site.Name, GeometryGeoJSON: site.GeometryGeojson, Start: start, End: end,
	})
	if err != nil {
		var perr *planet.Error
		switch {
		case errors.As(err, &perr):
			return apigen.SceneSearchResult{}, ProviderAPIError(perr)
		case errors.Is(err, planet.ErrTooManyScenes):
			return apigen.SceneSearchResult{}, domain.FieldError("/endTime", "the interval contains too many scenes; narrow the interval")
		default:
			return apigen.SceneSearchResult{}, fmt.Errorf("search provider: %w", err)
		}
	}

	wanted := make([]planet.SceneCandidate, 0, len(candidates))
	for _, c := range candidates {
		at := c.AcquiredAt
		if at.Before(start) || at.After(end) {
			continue
		}
		if in.MaxCloudCover != nil && c.CloudCover != nil && *c.CloudCover > *in.MaxCloudCover {
			continue
		}
		if after != nil && at.Before(after.at) {
			continue
		}
		wanted = append(wanted, c)
	}
	sort.SliceStable(wanted, func(i, j int) bool { return wanted[i].AcquiredAt.Before(wanted[j].AcquiredAt) })

	var kept []dbgen.UpsertSceneRefRow
	err = s.inTx(ctx, pgx.TxOptions{}, func(tx pgx.Tx, _ *dbgen.Queries) error {
		for index := 0; index < len(wanted) && len(kept) <= limit; {
			groupEnd := index
			for groupEnd < len(wanted) && wanted[groupEnd].AcquiredAt.Equal(wanted[index].AcquiredAt) {
				groupEnd++
			}
			var group []dbgen.UpsertSceneRefRow
			for _, c := range wanted[index:groupEnd] {
				row, ok, err := s.rememberOne(ctx, tx, in.SiteID, c)
				if err != nil {
					return err
				}
				if ok && (after == nil || after.isBefore(row.AcquiredAt, row.ID)) {
					group = append(group, row)
				}
			}
			sort.Slice(group, func(i, j int) bool {
				if !group[i].AcquiredAt.Equal(group[j].AcquiredAt) {
					return group[i].AcquiredAt.Before(group[j].AcquiredAt)
				}
				return uuidAfter(group[j].ID, group[i].ID)
			})
			kept = append(kept, group...)
			index = groupEnd
		}
		return nil
	})
	if err != nil {
		return apigen.SceneSearchResult{}, err
	}

	page := kept
	var next *string
	if len(kept) > limit {
		page = kept[:limit]
		last := page[len(page)-1]
		token, err := domain.EncodeTimeID(searchCursorKind, binding, last.AcquiredAt, last.ID)
		if err != nil {
			return apigen.SceneSearchResult{}, fmt.Errorf("encode cursor: %w", err)
		}
		next = &token
	}
	items := make([]apigen.Scene, 0, len(page))
	for _, r := range page {
		scene, err := sceneFields(r).scene()
		if err != nil {
			return apigen.SceneSearchResult{}, err
		}
		items = append(items, scene)
	}
	return apigen.SceneSearchResult{
		DataMode:   apigen.DataMode(s.opts.Provider.Descriptor().DataMode),
		SearchedAt: searchedAt,
		Items:      items,
		NextCursor: next,
	}, nil
}

// rememberOne stores the scene inside a savepoint and keeps it only if its footprint intersects the
// site. Provider data the database rejects (an unparsable or invalid footprint) is skipped, not fatal.
func (s *Service) rememberOne(ctx context.Context, tx pgx.Tx, siteID uuid.UUID, c planet.SceneCandidate) (dbgen.UpsertSceneRefRow, bool, error) {
	cloud, err := numeric(c.CloudCover)
	if err != nil {
		return dbgen.UpsertSceneRefRow{}, false, err
	}
	metadata := []byte("{}")
	if len(c.Metadata) > 0 {
		if metadata, err = json.Marshal(c.Metadata); err != nil {
			return dbgen.UpsertSceneRefRow{}, false, fmt.Errorf("encode scene metadata: %w", err)
		}
	}
	descriptor := s.opts.Provider.Descriptor()
	sp, err := tx.Begin(ctx)
	if err != nil {
		return dbgen.UpsertSceneRefRow{}, false, fmt.Errorf("begin savepoint: %w", err)
	}
	rollback := func() {
		if err := sp.Rollback(context.WithoutCancel(ctx)); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
			s.log(ctx).Warn("savepoint_rollback_failed", "error", err)
		}
	}
	spq := dbgen.New(sp)
	row, err := spq.UpsertSceneRef(ctx, dbgen.UpsertSceneRefParams{
		Provider: descriptor.Name, Collection: descriptor.Collection, ItemID: c.ItemID,
		AcquiredAt: c.AcquiredAt, CloudCoverPercent: cloud, Geojson: c.FootprintGeoJSON, Metadata: metadata,
	})
	if err != nil {
		rollback()
		if _, check := db.CheckViolation(err); check || db.IsDataError(err) {
			s.log(ctx).Warn("scene_footprint_rejected", "item_id", c.ItemID)
			return dbgen.UpsertSceneRefRow{}, false, nil
		}
		return dbgen.UpsertSceneRefRow{}, false, fmt.Errorf("upsert scene: %w", err)
	}
	intersects, err := spq.SceneRefIntersectsSite(ctx, dbgen.SceneRefIntersectsSiteParams{SceneID: row.ID, SiteID: siteID})
	if err != nil {
		rollback()
		return dbgen.UpsertSceneRefRow{}, false, fmt.Errorf("check scene intersection: %w", err)
	}
	if !intersects {
		rollback()
		return dbgen.UpsertSceneRefRow{}, false, nil
	}
	if err := sp.Commit(ctx); err != nil {
		return dbgen.UpsertSceneRefRow{}, false, fmt.Errorf("release savepoint: %w", err)
	}
	return row, true, nil
}
