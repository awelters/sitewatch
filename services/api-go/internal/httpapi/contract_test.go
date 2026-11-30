package httpapi_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/awelters/sitewatch/services/api-go/internal/httpapi/apigen"
)

// Schema conformance for the GENERATED oapi-codegen types, using tests/contract/schema-cases.json
// (shared with the Python and TypeScript tests). Go structs carry types, not constraints: valid
// payloads must round-trip exactly (explicit nulls stay null, omitted optionals stay omitted);
// invalid payloads are rejected only when the violation is a type-level one (UUID, timestamp).
// Range, enum, required and length rules are enforced by handwritten validation, which
// the "accepts" cases below pin down so nobody assumes the generated types do it.

type conformanceCase struct {
	ID      string            `json:"id"`
	Targets map[string]string `json:"targets"`
	Valid   bool              `json:"valid"`
	Go      string            `json:"go"`
	Payload json.RawMessage   `json:"payload"`
}

var goTypes = map[string]func() any{
	"Site":               func() any { return &apigen.Site{} },
	"SiteCreate":         func() any { return &apigen.SiteCreate{} },
	"SiteList":           func() any { return &apigen.SiteList{} },
	"Scene":              func() any { return &apigen.Scene{} },
	"SceneSearchRequest": func() any { return &apigen.SceneSearchRequest{} },
	"SceneSearchResult":  func() any { return &apigen.SceneSearchResult{} },
	"ComparisonCreate":   func() any { return &apigen.ComparisonCreate{} },
	"JobAccepted":        func() any { return &apigen.JobAccepted{} },
	"Job":                func() any { return &apigen.Job{} },
	"ReviewCreate":       func() any { return &apigen.ReviewCreate{} },
	"Review":             func() any { return &apigen.Review{} },
	"ReviewList":         func() any { return &apigen.ReviewList{} },
	"Problem":            func() any { return &apigen.Problem{} },
	"Readiness":          func() any { return &apigen.Readiness{} },
}

// nullMeansOmitted lists the REQUEST types whose optional properties are also nullable: for them
// the contract defines an explicit null as identical to omitting the property (a Go pointer cannot
// tell them apart, and does not need to). The round-trip comparison ignores top-level nulls there.
var nullMeansOmitted = map[string]bool{"SiteCreate": true, "ReviewCreate": true}

func dropNullProperties(t *testing.T, doc string) string {
	t.Helper()
	var m map[string]any
	require.NoError(t, json.Unmarshal([]byte(doc), &m))
	for k, v := range m {
		if v == nil {
			delete(m, k)
		}
	}
	out, err := json.Marshal(m)
	require.NoError(t, err)
	return string(out)
}

func loadCases(t *testing.T) []conformanceCase {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "tests", "contract", "schema-cases.json"))
	require.NoError(t, err)
	var doc struct {
		Cases []conformanceCase `json:"cases"`
	}
	require.NoError(t, json.Unmarshal(raw, &doc))
	for i := range doc.Cases {
		var payload any
		require.NoError(t, json.Unmarshal(doc.Cases[i].Payload, &payload))
		expanded, err := json.Marshal(expandRepeat(payload))
		require.NoError(t, err)
		doc.Cases[i].Payload = expanded
	}
	return doc.Cases
}

// expandRepeat turns {"$repeat": ["x", N]} into a string of N copies of x (boundary-length strings).
func expandRepeat(v any) any {
	switch x := v.(type) {
	case map[string]any:
		if rep, ok := x["$repeat"].([]any); ok && len(x) == 1 && len(rep) == 2 {
			return strings.Repeat(rep[0].(string), int(rep[1].(float64)))
		}
		for k, item := range x {
			x[k] = expandRepeat(item)
		}
	case []any:
		for i, item := range x {
			x[i] = expandRepeat(item)
		}
	}
	return v
}

func TestGeneratedTypesConformToSharedCases(t *testing.T) {
	ran := 0
	for _, c := range loadCases(t) {
		typeName, ok := c.Targets["go"]
		if !ok {
			continue
		}
		newValue, known := goTypes[typeName]
		require.True(t, known, "no Go type registered for %s (case %s)", typeName, c.ID)
		ran++

		t.Run(c.ID, func(t *testing.T) {
			v := newValue()
			err := json.Unmarshal(c.Payload, v)
			switch {
			case c.Valid:
				require.NoError(t, err)
				out, err := json.Marshal(v)
				require.NoError(t, err)
				want, got := string(c.Payload), string(out)
				if nullMeansOmitted[typeName] {
					want, got = dropNullProperties(t, want), dropNullProperties(t, got)
				}
				require.JSONEq(t, want, got, "decode then encode must reproduce the payload")
			case c.Go == "rejects":
				require.Error(t, err, "a type-level violation is caught by the generated type")
			case c.Go == "accepts":
				require.NoError(t, err, "constraint violations are NOT caught by generated Go types; handwritten validation is required")
			default:
				t.Fatalf("invalid case %s must declare go: rejects|accepts", c.ID)
			}
		})
	}
	require.Greater(t, ran, 15, "the shared cases were not loaded")
}

func TestGeometryUnionDiscriminatesPolygonAndMultiPolygon(t *testing.T) {
	var poly apigen.SiteCreate
	require.NoError(t, json.Unmarshal([]byte(`{"name":"p","geometry":{"type":"Polygon","coordinates":[[[0,0],[1,0],[1,1],[0,0]]]}}`), &poly))
	kind, err := poly.Geometry.Discriminator()
	require.NoError(t, err)
	require.Equal(t, "Polygon", kind)
	p, err := poly.Geometry.AsPolygon()
	require.NoError(t, err)
	require.Equal(t, [][]float64{{0, 0}, {1, 0}, {1, 1}, {0, 0}}, p.Coordinates[0])

	var multi apigen.SiteCreate
	require.NoError(t, json.Unmarshal([]byte(`{"name":"m","geometry":{"type":"MultiPolygon","coordinates":[[[[0,0],[1,0],[1,1],[0,0]]]]}}`), &multi))
	kind, err = multi.Geometry.Discriminator()
	require.NoError(t, err)
	require.Equal(t, "MultiPolygon", kind)
}

func TestFloat64CoordinatesKeepFullPrecision(t *testing.T) {
	var s apigen.Site
	payload := `{"id":"7b1f0c52-3d1e-4a46-9f43-0a5f2b6c1e10","name":"S","description":null,"geometry":{"type":"MultiPolygon","coordinates":[[[[-93.30512345678,44.94712345678],[-93.29,44.947],[-93.29,44.95],[-93.30512345678,44.94712345678]]]]},"areaSquareMeters":573400.123456,"createdAt":"2026-11-25T16:00:00Z"}`
	require.NoError(t, json.Unmarshal([]byte(payload), &s))
	require.InDelta(t, 573400.123456, s.AreaSquareMeters, 0)
	out, err := json.Marshal(s)
	require.NoError(t, err)
	require.JSONEq(t, payload, string(out), "float32 would have lost these digits")
}
