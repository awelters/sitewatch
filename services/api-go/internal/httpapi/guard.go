package httpapi

import (
	"bytes"
	"io"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/awelters/sitewatch/services/api-go/internal/domain"
)

// bodyValidators select the handwritten body validation by route. The generated types carry types,
// not constraints, so ranges, lengths, enums, required and unknown properties are checked here,
// before the generated strict handler decodes the (now known-valid) body.
var bodyValidators = map[string]validator{
	"POST /sites":                              ValidateSiteCreate,
	"POST /sites/{siteId}/scene-searches":      ValidateSceneSearch,
	"POST /comparisons":                        ValidateComparisonCreate,
	"POST /comparisons/{comparisonId}/reviews": ValidateReviewCreate,
}

var pagedRoutes = map[string]bool{
	"GET /sites": true,
	"GET /comparisons/{comparisonId}/reviews": true,
}

// guard runs after routing and generated parameter binding and before the strict handler: path ids
// must be hyphenated UUIDs, list queries are range-checked, Idempotency-Key is checked before the
// body, and the body is read (1 MiB cap), validated, and handed on unchanged.
func guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rctx := chi.RouteContext(r.Context())
		route := r.Method + " " + rctx.RoutePattern()

		for i, key := range rctx.URLParams.Keys {
			if !uuidRE.MatchString(rctx.URLParams.Values[i]) {
				writeProblem(w, r, domain.FieldError(key, key+" must be a UUID"))
				return
			}
		}
		if pagedRoutes[route] {
			if err := ValidatePaging(parseQueryLenient(r.URL.RawQuery)); err != nil {
				writeProblem(w, r, err)
				return
			}
		}
		if route == "POST /comparisons" {
			if _, err := ValidateIdempotencyKey(r.Header); err != nil {
				writeProblem(w, r, err)
				return
			}
		}
		if validate, ok := bodyValidators[route]; ok {
			raw, err := readBody(r)
			if err == nil {
				raw, err = validate(raw)
			}
			if err != nil {
				writeProblem(w, r, err)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(raw))
		}
		next.ServeHTTP(w, r)
	})
}
