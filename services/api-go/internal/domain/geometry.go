package domain

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
)

// Geometry limits (contracts/README.md: "Single definition of each geometry rule").
const (
	MaxTotalPositions    = 5000
	MaxEdgeLongitudeSpan = 180.0

	maxPolygons         = 20
	maxRingsPerPolygon  = 20
	minRingPositions    = 4
	maxRingPositions    = 1000
	maxGeometryIssues   = 50
	geometryTypePolygon = "Polygon"
	geometryTypeMulti   = "MultiPolygon"
)

// Position is [longitude, latitude].
type Position [2]float64

type ring struct {
	pointer   string
	positions []Position
}

// Geometry is a structurally valid Polygon or MultiPolygon request geometry. Structure is the JSON
// Schema part of the contract; CheckRules adds the rules JSON Schema cannot express. Validity,
// range and area are NOT checked here: the database CHECKs own them.
type Geometry struct {
	Type  string
	rings []ring
}

// EscapePointerToken escapes one RFC 6901 reference token.
func EscapePointerToken(s string) string {
	return strings.NewReplacer("~", "~0", "/", "~1").Replace(s)
}

type issueList struct {
	items []FieldIssue
}

func (l *issueList) add(pointer, format string, args ...any) {
	if len(l.items) < maxGeometryIssues {
		l.items = append(l.items, FieldIssue{Pointer: pointer, Message: fmt.Sprintf(format, args...)})
	}
}

func (l *issueList) full() bool { return len(l.items) >= maxGeometryIssues }

// ParseGeometry checks the structure of a request geometry and reports issues with pointers under
// `pointer` (normally "/geometry"). A nil Geometry is returned when there are issues.
func ParseGeometry(raw json.RawMessage, pointer string) (*Geometry, []FieldIssue) {
	var doc any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&doc); err != nil {
		return nil, []FieldIssue{{Pointer: pointer, Message: "geometry must be a GeoJSON object"}}
	}
	obj, ok := doc.(map[string]any)
	if !ok {
		return nil, []FieldIssue{{Pointer: pointer, Message: "geometry must be a GeoJSON Polygon or MultiPolygon object"}}
	}
	var issues issueList
	keys := make([]string, 0, len(obj))
	for k := range obj {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if k != "type" && k != "coordinates" {
			issues.add(pointer+"/"+EscapePointerToken(k), "unknown property")
		}
	}
	kind, _ := obj["type"].(string)
	if kind != geometryTypePolygon && kind != geometryTypeMulti {
		issues.add(pointer+"/type", "type must be Polygon or MultiPolygon")
		return nil, issues.items
	}
	coords, present := obj["coordinates"]
	if !present {
		issues.add(pointer+"/coordinates", "coordinates is required")
		return nil, issues.items
	}
	g := &Geometry{Type: kind}
	base := pointer + "/coordinates"
	list, ok := coords.([]any)
	if !ok || len(list) < 1 || len(list) > maxPolygons {
		issues.add(base, "coordinates must be an array of 1 to 20 items")
		return nil, issues.items
	}
	if kind == geometryTypePolygon {
		g.parseRings(list, base, &issues)
	} else {
		for p, polygon := range list {
			if issues.full() {
				break
			}
			path := fmt.Sprintf("%s/%d", base, p)
			rings, ok := polygon.([]any)
			if !ok || len(rings) < 1 || len(rings) > maxRingsPerPolygon {
				issues.add(path, "a polygon must be an array of 1 to 20 rings")
				continue
			}
			g.parseRings(rings, path, &issues)
		}
	}
	if len(issues.items) > 0 {
		return nil, issues.items
	}
	return g, nil
}

func (g *Geometry) parseRings(rings []any, base string, issues *issueList) {
	if len(rings) > maxRingsPerPolygon {
		issues.add(base, "a polygon may have at most 20 rings")
		return
	}
	for r, item := range rings {
		if issues.full() {
			return
		}
		path := fmt.Sprintf("%s/%d", base, r)
		positions, ok := item.([]any)
		if !ok || len(positions) < minRingPositions || len(positions) > maxRingPositions {
			issues.add(path, "a ring must be an array of 4 to 1000 positions")
			continue
		}
		parsed := make([]Position, 0, len(positions))
		valid := true
		for i, pos := range positions {
			p, ok := parsePosition(pos, fmt.Sprintf("%s/%d", path, i), issues)
			if !ok {
				valid = false
				break
			}
			parsed = append(parsed, p)
		}
		if valid {
			g.rings = append(g.rings, ring{pointer: path, positions: parsed})
		}
	}
}

func parsePosition(v any, path string, issues *issueList) (Position, bool) {
	arr, ok := v.([]any)
	if !ok {
		issues.add(path, "a position must be an array of [longitude, latitude]")
		return Position{}, false
	}
	if len(arr) != 2 {
		issues.add(path, "a position must have exactly 2 numbers (longitude, latitude); altitude is not supported")
		return Position{}, false
	}
	var out Position
	for i, item := range arr {
		number, ok := item.(json.Number)
		if !ok {
			issues.add(fmt.Sprintf("%s/%d", path, i), "coordinate must be a number")
			return Position{}, false
		}
		f, err := strconv.ParseFloat(number.String(), 64)
		if err != nil || math.IsInf(f, 0) || math.IsNaN(f) {
			issues.add(fmt.Sprintf("%s/%d", path, i), "coordinates must be finite numbers")
			return Position{}, false
		}
		out[i] = f
	}
	return out, true
}

// PositionCount is the number of positions across all rings.
func (g *Geometry) PositionCount() int {
	total := 0
	for _, r := range g.rings {
		total += len(r.positions)
	}
	return total
}

// CheckRules applies the API-layer rules: total position cap, ring closure, coordinate range and
// the antimeridian edge rule (an edge whose longitudes differ by MORE than 180 degrees).
func (g *Geometry) CheckRules() []FieldIssue {
	var issues issueList
	if total := g.PositionCount(); total > MaxTotalPositions {
		issues.add("/geometry", "%d positions exceed the limit of %d", total, MaxTotalPositions)
	}
	for _, r := range g.rings {
		if r.positions[0] != r.positions[len(r.positions)-1] {
			issues.add(r.pointer, "ring is not closed")
		}
		outOfRange := false
		for i, p := range r.positions {
			if p[0] < -180 || p[0] > 180 || p[1] < -90 || p[1] > 90 {
				issues.add(fmt.Sprintf("%s/%d", r.pointer, i), "longitude must be -180..180 and latitude -90..90")
				outOfRange = true
				break
			}
		}
		if outOfRange {
			continue
		}
		for i := 1; i < len(r.positions); i++ {
			if math.Abs(r.positions[i][0]-r.positions[i-1][0]) > MaxEdgeLongitudeSpan {
				issues.add(r.pointer, "a ring edge spans more than 180 degrees of longitude (antimeridian-crossing shapes are not supported)")
				break
			}
		}
	}
	return issues.items
}

// CompactGeoJSON returns the submitted geometry as compact JSON text for the database. Coordinates
// keep their submitted digits, winding and vertex order.
func CompactGeoJSON(raw json.RawMessage) (string, error) {
	var buf bytes.Buffer
	if err := json.Compact(&buf, raw); err != nil {
		return "", fmt.Errorf("compact geometry: %w", err)
	}
	return buf.String(), nil
}

// BoundingBox returns west, south, east, north of a GeoJSON Polygon/MultiPolygon text as returned by
// the database.
func BoundingBox(geojson string) (west, south, east, north float64, err error) {
	var doc struct {
		Coordinates json.RawMessage `json:"coordinates"`
	}
	if err = json.Unmarshal([]byte(geojson), &doc); err != nil {
		return 0, 0, 0, 0, fmt.Errorf("parse geometry: %w", err)
	}
	west, south = math.Inf(1), math.Inf(1)
	east, north = math.Inf(-1), math.Inf(-1)
	var visit func(v any)
	visit = func(v any) {
		items, ok := v.([]any)
		if !ok {
			return
		}
		if len(items) >= 2 {
			lon, ok1 := items[0].(float64)
			lat, ok2 := items[1].(float64)
			if ok1 && ok2 {
				west, east = math.Min(west, lon), math.Max(east, lon)
				south, north = math.Min(south, lat), math.Max(north, lat)
				return
			}
		}
		for _, child := range items {
			visit(child)
		}
	}
	var coords any
	if err = json.Unmarshal(doc.Coordinates, &coords); err != nil {
		return 0, 0, 0, 0, fmt.Errorf("parse coordinates: %w", err)
	}
	visit(coords)
	if math.IsInf(west, 0) {
		return 0, 0, 0, 0, fmt.Errorf("geometry has no coordinates")
	}
	return west, south, east, north, nil
}
