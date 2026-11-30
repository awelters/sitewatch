package httpapi

import (
	"io"
	"net/http"
	"time"

	"github.com/awelters/sitewatch/services/api-go/internal/logging"
)

// RecoverForTest wraps a handler in the request-context middleware (request id, deadline, access
// log, panic recovery) so the panic path can be exercised without a service.
func RecoverForTest(h http.HandlerFunc) http.Handler {
	return requestContext(logging.New(io.Discard, "error"), time.Second)(h)
}
