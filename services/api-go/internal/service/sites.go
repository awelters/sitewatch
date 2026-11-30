package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/awelters/sitewatch/services/api-go/internal/db"
	"github.com/awelters/sitewatch/services/api-go/internal/db/dbgen"
	"github.com/awelters/sitewatch/services/api-go/internal/domain"
	"github.com/awelters/sitewatch/services/api-go/internal/httpapi/apigen"
)

const (
	sitesCursorKind   = "sites"
	recentComparisons = 10
)

// geometryConstraints are the database CHECKs that mean "this geometry is not acceptable".
var geometryConstraints = map[string]string{
	"sites_geom_valid": "geometry is not valid (self-intersection or a hole outside its exterior)",
	"sites_geom_range": "coordinates are outside longitude -180..180 / latitude -90..90",
	"sites_area_range": "area must be between 1 square meter and 10,000 square kilometers",
}

// mapGeometryError turns a database rejection of the geometry into a 400, or nil for other errors.
func mapGeometryError(err error) *domain.Error {
	if name, ok := db.CheckViolation(err); ok {
		if message, known := geometryConstraints[name]; known {
			return domain.FieldError("/geometry", message)
		}
		return nil
	}
	if db.IsDataError(err) && db.MessageMentionsGeometry(err) {
		return domain.FieldError("/geometry", "geometry could not be parsed")
	}
	return nil
}

// SiteInput is a validated request to create a site; Geometry is the submitted GeoJSON.
type SiteInput struct {
	Name        string
	Description *string
	Geometry    json.RawMessage
}

// CreateSite applies the API-layer geometry rules, then stores the site. Validity, range and area are
// the database's CHECKs; a violation is a 400 with pointer /geometry.
func (s *Service) CreateSite(ctx context.Context, in SiteInput) (apigen.Site, error) {
	geom, issues := domain.ParseGeometry(in.Geometry, "/geometry")
	if len(issues) == 0 {
		issues = geom.CheckRules()
	}
	if len(issues) > 0 {
		return apigen.Site{}, domain.ValidationFailed("", issues...)
	}
	text, err := domain.CompactGeoJSON(in.Geometry)
	if err != nil {
		return apigen.Site{}, err
	}
	row, err := s.q.CreateSite(ctx, dbgen.CreateSiteParams{Name: in.Name, Description: in.Description, Geojson: text})
	if err != nil {
		if mapped := mapGeometryError(err); mapped != nil {
			return apigen.Site{}, mapped
		}
		return apigen.Site{}, fmt.Errorf("create site: %w", err)
	}
	return siteFields(row).site()
}

// GetSite returns a site with up to 10 recent comparison summaries.
func (s *Service) GetSite(ctx context.Context, id uuid.UUID) (apigen.SiteDetail, error) {
	row, err := s.q.GetSite(ctx, id)
	if err != nil {
		if isNoRows(err) {
			return apigen.SiteDetail{}, domain.NotFound("The site")
		}
		return apigen.SiteDetail{}, fmt.Errorf("get site: %w", err)
	}
	recent, err := s.q.ListRecentComparisonsForSite(ctx, dbgen.ListRecentComparisonsForSiteParams{SiteID: id, Limit: recentComparisons})
	if err != nil {
		return apigen.SiteDetail{}, fmt.Errorf("list recent comparisons: %w", err)
	}
	site, err := siteFields(row).site()
	if err != nil {
		return apigen.SiteDetail{}, err
	}
	summaries := make([]apigen.ComparisonSummary, 0, len(recent))
	for _, c := range recent {
		summaries = append(summaries, apigen.ComparisonSummary{
			Id:               c.ID,
			SiteId:           c.SiteID,
			JobId:            c.JobID,
			DataMode:         apigen.DataMode(c.DataMode),
			BeforeAcquiredAt: utc(c.BeforeAcquiredAt),
			AfterAcquiredAt:  utc(c.AfterAcquiredAt),
			CreatedAt:        utc(c.CreatedAt),
		})
	}
	return apigen.SiteDetail{
		Id:                site.Id,
		Name:              site.Name,
		Description:       site.Description,
		Geometry:          site.Geometry,
		AreaSquareMeters:  site.AreaSquareMeters,
		CreatedAt:         site.CreatedAt,
		RecentComparisons: summaries,
	}, nil
}

// ListSites pages sites newest first. The cursor is bound to nothing but its kind.
func (s *Service) ListSites(ctx context.Context, limit int, cursor *string) (apigen.SiteList, error) {
	var rows []siteFields
	if cursor == nil {
		found, err := s.q.ListSites(ctx, int32(limit+1)) //nolint:gosec // limit is validated to 1..100
		if err != nil {
			return apigen.SiteList{}, fmt.Errorf("list sites: %w", err)
		}
		for _, r := range found {
			rows = append(rows, siteFields(r))
		}
	} else {
		createdAt, id, err := domain.DecodeTimeID(*cursor, sitesCursorKind, "")
		if err != nil {
			return apigen.SiteList{}, domain.FieldError("cursor", fmt.Sprintf("cursor is invalid: %v", err))
		}
		found, err := s.q.ListSitesAfter(ctx, dbgen.ListSitesAfterParams{CreatedAt: createdAt, ID: id, Limit: int32(limit + 1)}) //nolint:gosec // validated
		if err != nil {
			return apigen.SiteList{}, fmt.Errorf("list sites after: %w", err)
		}
		for _, r := range found {
			rows = append(rows, siteFields(r))
		}
	}
	page := rows
	var next *string
	if len(rows) > limit {
		page = rows[:limit]
		last := page[len(page)-1]
		token, err := domain.EncodeTimeID(sitesCursorKind, "", last.CreatedAt, last.ID)
		if err != nil {
			return apigen.SiteList{}, fmt.Errorf("encode cursor: %w", err)
		}
		next = &token
	}
	items := make([]apigen.Site, 0, len(page))
	for _, r := range page {
		site, err := r.site()
		if err != nil {
			return apigen.SiteList{}, err
		}
		items = append(items, site)
	}
	return apigen.SiteList{Items: items, NextCursor: next}, nil
}

func isNoRows(err error) bool { return errors.Is(err, pgx.ErrNoRows) }
