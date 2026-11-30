package planet

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
)

// ErrCredentials reports missing or unreadable credentials. Its text never contains file content.
var ErrCredentials = errors.New(`the credentials file must be readable JSON with "client_id" and "client_secret"`)

// Credentials are the OAuth client credentials for the Sentinel Hub token endpoint. They hide
// themselves from logs and formatted output.
type Credentials struct {
	clientID     string
	clientSecret string
}

// NewCredentials builds credentials from values already in memory (tests, secret stores).
func NewCredentials(clientID, clientSecret string) Credentials {
	return Credentials{clientID: clientID, clientSecret: clientSecret}
}

// String hides the values from formatted output.
func (Credentials) String() string { return "[redacted credentials]" }

// GoString hides the values from %#v.
func (Credentials) GoString() string { return "planet.Credentials{[redacted]}" }

// LogValue hides the values from structured logs.
func (Credentials) LogValue() slog.Value { return slog.StringValue("[redacted]") }

// LoadCredentials reads {"client_id","client_secret"} from a file outside the repository.
func LoadCredentials(path string) (Credentials, error) {
	raw, err := os.ReadFile(path) //nolint:gosec // the credentials path comes from operator configuration
	if err != nil {
		return Credentials{}, ErrCredentials
	}
	var doc struct {
		ClientID     string `json:"client_id"`
		ClientSecret string `json:"client_secret"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil || doc.ClientID == "" || doc.ClientSecret == "" {
		return Credentials{}, fmt.Errorf("%w", ErrCredentials)
	}
	return Credentials{clientID: doc.ClientID, clientSecret: doc.ClientSecret}, nil
}
