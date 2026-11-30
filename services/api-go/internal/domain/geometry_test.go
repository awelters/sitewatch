package domain

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const squareRing = `[[0,0],[1,0],[1,1],[0,1],[0,0]]`

func polygon(rings ...string) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"type":"Polygon","coordinates":[%s]}`, strings.Join(rings, ",")))
}

// zigzag builds a closed ring of exactly n positions (the last repeats the first).
func zigzag(n int, startLon float64) string {
	positions := make([]string, 0, n)
	for i := 0; i < n-1; i++ {
		positions = append(positions, fmt.Sprintf("[%g,%g]", startLon+float64(i)*1e-4, float64(i%2)*1e-4))
	}
	positions = append(positions, fmt.Sprintf("[%g,0]", startLon))
	return "[" + strings.Join(positions, ",") + "]"
}

func TestParseGeometryStructure(t *testing.T) {
	long := make([]string, 0, 1001)
	for i := 0; i < 1001; i++ {
		long = append(long, "[0,0]")
	}
	manyRings := make([]string, 21)
	for i := range manyRings {
		manyRings[i] = squareRing
	}
	cases := []struct {
		name    string
		raw     string
		pointer string // expected pointer of the first issue; empty means valid
	}{
		{"polygon", string(polygon(squareRing)), ""},
		{"multipolygon", `{"type":"MultiPolygon","coordinates":[[` + squareRing + `]]}`, ""},
		{"hole", string(polygon(squareRing, `[[0.2,0.2],[0.4,0.2],[0.4,0.4],[0.2,0.4],[0.2,0.2]]`)), ""},
		{"not an object", `[]`, "/geometry"},
		{"null", `null`, "/geometry"},
		{"point", `{"type":"Point","coordinates":[0,0]}`, "/geometry/type"},
		{"missing type", `{"coordinates":[]}`, "/geometry/type"},
		{"missing coordinates", `{"type":"Polygon"}`, "/geometry/coordinates"},
		{"unknown property", `{"type":"Polygon","coordinates":[` + squareRing + `],"crs":1}`, "/geometry/crs"},
		{"empty multipolygon", `{"type":"MultiPolygon","coordinates":[]}`, "/geometry/coordinates"},
		{"coordinates not an array", `{"type":"Polygon","coordinates":5}`, "/geometry/coordinates"},
		{"ring of three positions", string(polygon(`[[0,0],[1,0],[0,0]]`)), "/geometry/coordinates/0"},
		{"ring of 1001 positions", string(polygon("[" + strings.Join(long, ",") + "]")), "/geometry/coordinates/0"},
		{"21 rings", `{"type":"Polygon","coordinates":[` + strings.Join(manyRings, ",") + `]}`, "/geometry/coordinates"},
		{"3D position", string(polygon(`[[0,0,5],[1,0,5],[1,1,5],[0,0,5]]`)), "/geometry/coordinates/0/0"},
		{"one-number position", string(polygon(`[[0],[1,0],[1,1],[0,0]]`)), "/geometry/coordinates/0/0"},
		{"string coordinate", string(polygon(`[["0",0],[1,0],[1,1],[0,0]]`)), "/geometry/coordinates/0/0/0"},
		{"null coordinate", string(polygon(`[[0,null],[1,0],[1,1],[0,0]]`)), "/geometry/coordinates/0/0/1"},
		{"non-finite coordinate", string(polygon(`[[1e999,0],[1,0],[1,1],[0,0]]`)), "/geometry/coordinates/0/0/0"},
		{"multipolygon ring too short", `{"type":"MultiPolygon","coordinates":[[[[0,0],[1,0],[0,0]]]]}`, "/geometry/coordinates/0/0"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g, issues := ParseGeometry(json.RawMessage(tc.raw), "/geometry")
			if tc.pointer == "" {
				require.Empty(t, issues)
				require.NotNil(t, g)
				return
			}
			require.NotEmpty(t, issues)
			assert.Nil(t, g)
			assert.Equal(t, tc.pointer, issues[0].Pointer)
		})
	}
}

func TestCheckRules(t *testing.T) {
	cases := []struct {
		name    string
		raw     json.RawMessage
		pointer string
	}{
		{"closed ring", polygon(squareRing), ""},
		{"unclosed ring", polygon(`[[0,0],[1,0],[1,1],[0,1],[0.5,0.5]]`), "/geometry/coordinates/0"},
		{"longitude 180 and -180 are valid", polygon(`[[179,0],[180,0],[180,1],[179,1],[179,0]]`), ""},
		{"longitude 190", polygon(`[[190,0],[191,0],[191,1],[190,1],[190,0]]`), "/geometry/coordinates/0/0"},
		{"longitude -181", polygon(`[[0,0],[-181,0],[1,1],[0,0]]`), "/geometry/coordinates/0/1"},
		{"pole is valid", polygon(`[[0,89],[1,89],[1,90],[0,90],[0,89]]`), ""},
		{"latitude 91", polygon(`[[0,90],[1,90],[1,91],[0,91],[0,90]]`), "/geometry/coordinates/0/2"},
		{"antimeridian edge", polygon(`[[179.95,10],[-179.95,10],[-179.95,10.05],[179.95,10.05],[179.95,10]]`), "/geometry/coordinates/0"},
		{"edge of exactly 180 degrees is allowed", polygon(`[[-90,0],[90,0],[90,1],[-90,1],[-90,0]]`), ""},
		{"edge of 180.0001 degrees is not", polygon(`[[-90,0],[90.0001,0],[90.0001,1],[-90,1],[-90,0]]`), "/geometry/coordinates/0"},
		{"hole is checked too", polygon(squareRing, `[[0.2,0.2],[0.4,0.2],[0.4,0.4],[0.2,0.2],[0.3,0.3]]`), "/geometry/coordinates/1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g, issues := ParseGeometry(tc.raw, "/geometry")
			require.Empty(t, issues)
			got := g.CheckRules()
			if tc.pointer == "" {
				require.Empty(t, got)
				return
			}
			require.NotEmpty(t, got)
			assert.Equal(t, tc.pointer, got[0].Pointer)
		})
	}
}

func TestPositionCapIsOnTheTotal(t *testing.T) {
	ring := zigzag(1000, 10)
	// Four rings of 1000 positions are 4000 in total: allowed. Six are 6000: over the 5000 cap.
	fourPolygons := `{"type":"MultiPolygon","coordinates":[[` + ring + `],[` + ring + `],[` + ring + `],[` + ring + `]]}`
	g, issues := ParseGeometry(json.RawMessage(fourPolygons), "/geometry")
	require.Empty(t, issues)
	require.Equal(t, 4000, g.PositionCount())
	require.Empty(t, g.CheckRules())

	six := `{"type":"MultiPolygon","coordinates":[[` + strings.Join([]string{ring, ring, ring, ring, ring, ring}, `],[`) + `]]}`
	g, issues = ParseGeometry(json.RawMessage(six), "/geometry")
	require.Empty(t, issues)
	rules := g.CheckRules()
	require.NotEmpty(t, rules)
	assert.Equal(t, "/geometry", rules[0].Pointer)
	assert.Contains(t, rules[0].Message, "5000")
}

func TestIssuesAreCapped(t *testing.T) {
	rings := make([]string, 20)
	for i := range rings {
		rings[i] = `[[0,0],[1,0],[0,0]]`
	}
	polygonOfBadRings := "[" + strings.Join(rings, ",") + "]"
	polygons := make([]string, 20)
	for i := range polygons {
		polygons[i] = polygonOfBadRings
	}
	raw := `{"type":"MultiPolygon","coordinates":[` + strings.Join(polygons, ",") + `]}`
	_, issues := ParseGeometry(json.RawMessage(raw), "/geometry")
	require.NotEmpty(t, issues)
	assert.LessOrEqual(t, len(issues), maxGeometryIssues)
}

func TestBoundingBox(t *testing.T) {
	west, south, east, north, err := BoundingBox(`{"type":"MultiPolygon","coordinates":[[[[-93.305,44.947],[-93.295,44.947],[-93.295,44.953],[-93.305,44.953],[-93.305,44.947]]]]}`)
	require.NoError(t, err)
	assert.Equal(t, []float64{-93.305, 44.947, -93.295, 44.953}, []float64{west, south, east, north})

	_, _, _, _, err = BoundingBox(`{"type":"MultiPolygon","coordinates":[]}`)
	require.Error(t, err)
	_, _, _, _, err = BoundingBox(`nope`)
	require.Error(t, err)
}

func TestCompactGeoJSONKeepsDigits(t *testing.T) {
	text, err := CompactGeoJSON(json.RawMessage("{ \"type\" : \"Polygon\",\n \"coordinates\": [[[-93.305123456789, 44.947]]] }"))
	require.NoError(t, err)
	assert.Equal(t, `{"type":"Polygon","coordinates":[[[-93.305123456789,44.947]]]}`, text)
}

func TestEscapePointerToken(t *testing.T) {
	assert.Equal(t, "a~1b~0c", EscapePointerToken("a/b~c"))
}
