package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/awelters/sitewatch/services/api-go/internal/httpapi/apigen"
	"github.com/awelters/sitewatch/services/api-go/internal/service"
)

const (
	artifactCacheControl = "public, max-age=31536000, immutable"
	defaultListLimit     = 25
)

// Server implements the generated strict server interface by delegating to the service. Handlers
// parse, call and map; business rules live in the service. Errors are returned, not written: the
// strict handler's response-error hook turns them into problem+json.
type Server struct {
	svc *service.Service
}

var _ apigen.StrictServerInterface = (*Server)(nil)

// NewServer wraps a service.
func NewServer(svc *service.Service) *Server { return &Server{svc: svc} }

func limitOf(p *apigen.Limit) int {
	if p == nil {
		return defaultListLimit
	}
	return *p
}

// ListSites implements apigen.StrictServerInterface.
func (s *Server) ListSites(ctx context.Context, req apigen.ListSitesRequestObject) (apigen.ListSitesResponseObject, error) {
	out, err := s.svc.ListSites(ctx, limitOf(req.Params.Limit), req.Params.Cursor)
	if err != nil {
		return nil, err
	}
	return apigen.ListSites200JSONResponse(out), nil
}

// CreateSite implements apigen.StrictServerInterface.
func (s *Server) CreateSite(ctx context.Context, req apigen.CreateSiteRequestObject) (apigen.CreateSiteResponseObject, error) {
	geometry, err := json.Marshal(req.Body.Geometry)
	if err != nil {
		return nil, fmt.Errorf("encode geometry: %w", err)
	}
	site, err := s.svc.CreateSite(ctx, service.SiteInput{
		Name: req.Body.Name, Description: req.Body.Description, Geometry: geometry,
	})
	if err != nil {
		return nil, err
	}
	location := "/sites/" + site.Id.String()
	return apigen.CreateSite201JSONResponse{Body: site, Headers: apigen.CreateSite201ResponseHeaders{Location: &location}}, nil
}

// GetSite implements apigen.StrictServerInterface.
func (s *Server) GetSite(ctx context.Context, req apigen.GetSiteRequestObject) (apigen.GetSiteResponseObject, error) {
	out, err := s.svc.GetSite(ctx, req.SiteId)
	if err != nil {
		return nil, err
	}
	return apigen.GetSite200JSONResponse(out), nil
}

// SearchSiteScenes implements apigen.StrictServerInterface.
func (s *Server) SearchSiteScenes(ctx context.Context, req apigen.SearchSiteScenesRequestObject) (apigen.SearchSiteScenesResponseObject, error) {
	out, err := s.svc.SearchScenes(ctx, service.SearchInput{
		SiteID: req.SiteId, Start: req.Body.StartTime, End: req.Body.EndTime,
		MaxCloudCover: req.Body.MaxCloudCover, Limit: req.Body.Limit, Cursor: req.Body.Cursor,
	})
	if err != nil {
		return nil, err
	}
	return apigen.SearchSiteScenes200JSONResponse(out), nil
}

// CreateComparison implements apigen.StrictServerInterface.
func (s *Server) CreateComparison(ctx context.Context, req apigen.CreateComparisonRequestObject) (apigen.CreateComparisonResponseObject, error) {
	out, err := s.svc.CreateComparison(ctx, service.ComparisonInput{
		Key: req.Params.IdempotencyKey, SiteID: req.Body.SiteId, BeforeID: req.Body.BeforeSceneId, AfterID: req.Body.AfterSceneId,
	})
	if err != nil {
		return nil, err
	}
	return apigen.CreateComparison202JSONResponse{Body: out, Headers: apigen.CreateComparison202ResponseHeaders{Location: &out.JobUrl}}, nil
}

// GetJob implements apigen.StrictServerInterface.
func (s *Server) GetJob(ctx context.Context, req apigen.GetJobRequestObject) (apigen.GetJobResponseObject, error) {
	out, err := s.svc.GetJob(ctx, req.JobId)
	if err != nil {
		return nil, err
	}
	return apigen.GetJob200JSONResponse(out), nil
}

// GetComparison implements apigen.StrictServerInterface.
func (s *Server) GetComparison(ctx context.Context, req apigen.GetComparisonRequestObject) (apigen.GetComparisonResponseObject, error) {
	out, err := s.svc.GetComparison(ctx, req.ComparisonId)
	if err != nil {
		return nil, err
	}
	return apigen.GetComparison200JSONResponse(out), nil
}

// ListComparisonReviews implements apigen.StrictServerInterface.
func (s *Server) ListComparisonReviews(ctx context.Context, req apigen.ListComparisonReviewsRequestObject) (apigen.ListComparisonReviewsResponseObject, error) {
	out, err := s.svc.ListReviews(ctx, req.ComparisonId, limitOf(req.Params.Limit), req.Params.Cursor)
	if err != nil {
		return nil, err
	}
	return apigen.ListComparisonReviews200JSONResponse(out), nil
}

// CreateComparisonReview implements apigen.StrictServerInterface.
func (s *Server) CreateComparisonReview(ctx context.Context, req apigen.CreateComparisonReviewRequestObject) (apigen.CreateComparisonReviewResponseObject, error) {
	out, err := s.svc.CreateReview(ctx, service.ReviewInput{
		ComparisonID: req.ComparisonId, Decision: req.Body.Decision, Note: req.Body.Note,
	})
	if err != nil {
		return nil, err
	}
	return apigen.CreateComparisonReview201JSONResponse(out), nil
}

// artifactResponse adds the validators the contract does not list (ETag, nosniff) to the generated
// response, which sets Content-Type, Content-Length and Cache-Control.
type artifactResponse struct {
	apigen.GetArtifact200ImagepngResponse
	sha256 string
}

func (a artifactResponse) VisitGetArtifactResponse(w http.ResponseWriter) error {
	w.Header().Set("ETag", `"`+a.sha256+`"`)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	return a.GetArtifact200ImagepngResponse.VisitGetArtifactResponse(w)
}

// GetArtifact implements apigen.StrictServerInterface.
func (s *Server) GetArtifact(ctx context.Context, req apigen.GetArtifactRequestObject) (apigen.GetArtifactResponseObject, error) {
	data, sum, err := s.svc.ReadArtifact(ctx, req.ArtifactId)
	if err != nil {
		return nil, err
	}
	cacheControl := artifactCacheControl
	return artifactResponse{
		GetArtifact200ImagepngResponse: apigen.GetArtifact200ImagepngResponse{
			Body:          bytes.NewReader(data),
			ContentLength: int64(len(data)),
			Headers:       apigen.GetArtifact200ResponseHeaders{CacheControl: &cacheControl},
		},
		sha256: sum,
	}, nil
}

// GetLiveness implements apigen.StrictServerInterface; it never touches the database.
func (s *Server) GetLiveness(context.Context, apigen.GetLivenessRequestObject) (apigen.GetLivenessResponseObject, error) {
	return apigen.GetLiveness200JSONResponse{Status: apigen.LivenessStatusOk}, nil
}

// readinessResponse marks probe answers as uncacheable.
type readinessResponse struct {
	inner interface {
		VisitGetReadinessResponse(http.ResponseWriter) error
	}
}

func (r readinessResponse) VisitGetReadinessResponse(w http.ResponseWriter) error {
	w.Header().Set("Cache-Control", "no-store")
	return r.inner.VisitGetReadinessResponse(w)
}

// GetReadiness implements apigen.StrictServerInterface.
func (s *Server) GetReadiness(ctx context.Context, _ apigen.GetReadinessRequestObject) (apigen.GetReadinessResponseObject, error) {
	out := s.svc.Readiness(ctx)
	if out.Status == apigen.Ready {
		return readinessResponse{inner: apigen.GetReadiness200JSONResponse(out)}, nil
	}
	return readinessResponse{inner: apigen.GetReadiness503JSONResponse(out)}, nil
}
