// Package httpapi is the HTTP layer: Chi routing, the generated strict server, handwritten request
// validation and the application/problem+json error model.
package httpapi

import (
	"log/slog"
	"net/http"
	"sort"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/awelters/sitewatch/services/api-go/internal/domain"
	"github.com/awelters/sitewatch/services/api-go/internal/httpapi/apigen"
	"github.com/awelters/sitewatch/services/api-go/internal/service"
)

// Options configures the HTTP handler.
type Options struct {
	Logger         *slog.Logger
	RequestTimeout time.Duration
}

var methods = []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete}

// NewHandler builds the router: the 12 contract operations at the unprefixed contract paths, with
// problem+json answers for unknown paths (404) and unsupported methods (405 with Allow) too.
func NewHandler(svc *service.Service, opts Options) http.Handler {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.RequestTimeout <= 0 {
		opts.RequestTimeout = 20 * time.Second
	}
	mux := chi.NewRouter()
	mux.Use(requestContext(opts.Logger, opts.RequestTimeout))
	mux.NotFound(func(w http.ResponseWriter, r *http.Request) {
		writeProblem(w, r, &domain.Error{Status: 404, Code: domain.CodeNotFound, Detail: "No such resource."})
	})
	mux.MethodNotAllowed(func(w http.ResponseWriter, r *http.Request) {
		var allow []string
		for _, m := range methods {
			if mux.Match(chi.NewRouteContext(), m, r.URL.Path) {
				allow = append(allow, m)
			}
		}
		sort.Strings(allow)
		writeProblem(w, r, &domain.Error{
			Status: 405, Code: domain.CodeValidationFailed,
			Detail: "The method is not allowed for this resource.", Allow: allow,
		})
	})
	strict := apigen.NewStrictHandlerWithOptions(NewServer(svc), nil, apigen.StrictHTTPServerOptions{
		RequestErrorHandlerFunc:  requestError,
		ResponseErrorHandlerFunc: responseError,
	})
	apigen.HandlerWithOptions(strict, apigen.ChiServerOptions{
		BaseRouter:       mux,
		Middlewares:      []apigen.MiddlewareFunc{guard},
		ErrorHandlerFunc: paramError,
	})
	return mux
}
