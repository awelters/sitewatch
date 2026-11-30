package httpapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/awelters/sitewatch/services/api-go/internal/domain"
)

const (
	maxBodyBytes = 1 << 20
	// drainLimit is read and discarded after the cap so the client can finish sending and read the error.
	drainLimit = 16 << 20
)

var (
	uuidRE           = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	limitRE          = regexp.MustCompile(`^[0-9]{1,9}$`)
	idempotencyKeyRE = regexp.MustCompile(`^[A-Za-z0-9._~-]{8,128}$`)
	requestIDRE      = regexp.MustCompile(`^[A-Za-z0-9._-]{8,128}$`)
)

// readBody reads a request body of at most 1 MiB. An oversized body is drained (bounded) so the
// client can finish sending and read the 400.
func readBody(r *http.Request) ([]byte, *domain.Error) {
	tooLarge := domain.ValidationFailed("The request body is larger than 1 MiB.")
	if r.ContentLength > maxBodyBytes {
		drain(r.Body, 0)
		return nil, tooLarge
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes+1))
	if err != nil {
		return nil, domain.ValidationFailed("The request body could not be read.")
	}
	if len(data) > maxBodyBytes {
		drain(r.Body, int64(len(data)))
		return nil, tooLarge
	}
	return data, nil
}

func drain(body io.Reader, seen int64) {
	_, _ = io.Copy(io.Discard, io.LimitReader(body, drainLimit-seen))
}

func parseObject(raw []byte) (map[string]json.RawMessage, *domain.Error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, domain.ValidationFailed("The request body is empty.")
	}
	if !utf8.Valid(raw) || !json.Valid(raw) {
		return nil, domain.ValidationFailed("The request body is not valid JSON.")
	}
	if trimmed[0] != '{' {
		return nil, domain.ValidationFailed("The request body must be a JSON object.")
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, domain.ValidationFailed("The request body is not valid JSON.")
	}
	return obj, nil
}

type kind byte

const (
	kindNull kind = iota
	kindString
	kindNumber
	kindOther
)

func kindOf(raw json.RawMessage) kind {
	switch {
	case len(raw) == 0 || string(raw) == "null":
		return kindNull
	case raw[0] == '"':
		return kindString
	case raw[0] == '-' || (raw[0] >= '0' && raw[0] <= '9'):
		return kindNumber
	default:
		return kindOther
	}
}

// fields collects the issues of one request body.
type fields struct {
	obj    map[string]json.RawMessage
	issues []domain.FieldIssue
	// canonical holds timestamp properties rewritten to their canonical text.
	canonical map[string]json.RawMessage
}

func (f *fields) add(pointer, message string) {
	f.issues = append(f.issues, domain.FieldIssue{Pointer: pointer, Message: message})
}

func (f *fields) result() *domain.Error {
	if len(f.issues) == 0 {
		return nil
	}
	return domain.ValidationFailed("", f.issues...)
}

// noUnknown rejects every property that is not listed (additionalProperties: false).
func (f *fields) noUnknown(allowed ...string) {
	known := map[string]bool{}
	for _, a := range allowed {
		known[a] = true
	}
	var unknown []string
	for k := range f.obj {
		if !known[k] {
			unknown = append(unknown, k)
		}
	}
	sort.Strings(unknown)
	for _, k := range unknown {
		f.add("/"+domain.EscapePointerToken(k), "unknown property")
	}
}

// get returns the property; a missing required property is reported once here.
func (f *fields) get(name string, required bool) (json.RawMessage, bool) {
	raw, ok := f.obj[name]
	if !ok {
		if required {
			f.add("/"+name, name+" is required")
		}
		return nil, false
	}
	return raw, true
}

// str validates a string property. A nullable null is accepted and reported as absent (ok=false).
func (f *fields) str(name string, required, nullable bool, minLen, maxLen int) (string, bool) {
	raw, ok := f.get(name, required)
	if !ok {
		return "", false
	}
	pointer := "/" + name
	switch kindOf(raw) {
	case kindNull:
		if !nullable {
			f.add(pointer, "must not be null")
		}
		return "", false
	case kindString:
	default:
		f.add(pointer, "must be a string")
		return "", false
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		f.add(pointer, "must be a string")
		return "", false
	}
	switch {
	case strings.ContainsRune(s, 0):
		f.add(pointer, "text must not contain NUL characters")
	case hasLoneSurrogate(raw):
		f.add(pointer, "text must be valid Unicode")
	}
	if n := utf8.RuneCountInString(s); n < minLen {
		f.add(pointer, fmt.Sprintf("must be at least %d characters", minLen))
	} else if n > maxLen {
		f.add(pointer, fmt.Sprintf("must be at most %d characters", maxLen))
	}
	return s, true
}

func (f *fields) integer(name string, minValue, maxValue int64) (int64, bool) {
	raw, ok := f.get(name, false)
	if !ok {
		return 0, false
	}
	pointer := "/" + name
	if kindOf(raw) != kindNumber || bytes.ContainsAny(raw, ".eE") {
		f.add(pointer, "must be an integer")
		return 0, false
	}
	n, err := strconv.ParseInt(string(raw), 10, 64)
	if err != nil || n < minValue || n > maxValue {
		f.add(pointer, fmt.Sprintf("must be an integer from %d to %d", minValue, maxValue))
		return 0, false
	}
	return n, true
}

func (f *fields) number(name string, minValue, maxValue float64) (float64, bool) {
	raw, ok := f.get(name, false)
	if !ok {
		return 0, false
	}
	pointer := "/" + name
	if kindOf(raw) != kindNumber {
		f.add(pointer, "must be a number")
		return 0, false
	}
	n, err := strconv.ParseFloat(string(raw), 64)
	if err != nil || math.IsInf(n, 0) || math.IsNaN(n) || n < minValue || n > maxValue {
		f.add(pointer, fmt.Sprintf("must be a number from %g to %g", minValue, maxValue))
		return 0, false
	}
	return n, true
}

// timestamp checks an RFC 3339 date-time with a zone. The grammar is case-insensitive, so a lowercase
// `t` or `z` is accepted; the canonical upper-case text is remembered for the typed decode.
func (f *fields) timestamp(name string) {
	raw, ok := f.get(name, true)
	if !ok {
		return
	}
	pointer := "/" + name
	var text string
	if kindOf(raw) != kindString || json.Unmarshal(raw, &text) != nil {
		f.add(pointer, "must be an RFC 3339 date-time string")
		return
	}
	canonical, _ := json.Marshal(strings.ToUpper(text))
	var t time.Time
	if err := json.Unmarshal(canonical, &t); err != nil {
		f.add(pointer, "must be an RFC 3339 date-time with a time zone")
		return
	}
	if f.canonical == nil {
		f.canonical = map[string]json.RawMessage{}
	}
	f.canonical[name] = canonical
}

func (f *fields) uuid(name string) {
	raw, ok := f.get(name, true)
	if !ok {
		return
	}
	pointer := "/" + name
	var s string
	if kindOf(raw) != kindString || json.Unmarshal(raw, &s) != nil || !uuidRE.MatchString(s) {
		f.add(pointer, "must be a UUID")
	}
}

func (f *fields) enum(name string, values ...string) {
	raw, ok := f.get(name, true)
	if !ok {
		return
	}
	pointer := "/" + name
	var s string
	if kindOf(raw) == kindString && json.Unmarshal(raw, &s) == nil {
		for _, v := range values {
			if s == v {
				return
			}
		}
	}
	f.add(pointer, "must be one of: "+strings.Join(values, ", "))
}

// hasLoneSurrogate reports an unpaired UTF-16 surrogate escape in a raw JSON string token; Go's
// decoder would silently replace it, and PostgreSQL text cannot hold it.
func hasLoneSurrogate(raw []byte) bool {
	hex4 := func(i int) (int, bool) {
		if i+4 > len(raw) {
			return 0, false
		}
		v, err := strconv.ParseUint(string(raw[i:i+4]), 16, 16)
		return int(v), err == nil
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] != '\\' || i+1 >= len(raw) {
			continue
		}
		if raw[i+1] != 'u' {
			i++ // skip the escaped character, so `\\u` is not read as an escape
			continue
		}
		code, ok := hex4(i + 2)
		if !ok {
			continue
		}
		i += 5
		switch {
		case code >= 0xD800 && code <= 0xDBFF:
			if i+2 < len(raw) && raw[i+1] == '\\' && raw[i+2] == 'u' {
				if low, ok := hex4(i + 3); ok && low >= 0xDC00 && low <= 0xDFFF {
					i += 6
					continue
				}
			}
			return true
		case code >= 0xDC00 && code <= 0xDFFF:
			return true
		}
	}
	return false
}

// A validator checks one request body and returns the body the typed decode should read (the
// input, unless a value was canonicalized) or the problem to answer with.
type validator func(raw []byte) ([]byte, *domain.Error)

// ValidateSiteCreate checks the structure of a SiteCreate body (the JSON Schema part). Geometry
// rules that need more than structure are applied by the service.
func ValidateSiteCreate(raw []byte) ([]byte, *domain.Error) {
	obj, err := parseObject(raw)
	if err != nil {
		return nil, err
	}
	f := &fields{obj: obj}
	f.str("name", true, false, 1, 120)
	f.str("description", false, true, 0, 1000)
	if g, ok := f.get("geometry", true); ok {
		if _, issues := domain.ParseGeometry(g, "/geometry"); len(issues) > 0 {
			f.issues = append(f.issues, issues...)
		}
	}
	f.noUnknown("name", "description", "geometry")
	return raw, f.result()
}

// ValidateSceneSearch checks a SceneSearchRequest body.
func ValidateSceneSearch(raw []byte) ([]byte, *domain.Error) {
	obj, err := parseObject(raw)
	if err != nil {
		return nil, err
	}
	f := &fields{obj: obj}
	f.timestamp("startTime")
	f.timestamp("endTime")
	f.number("maxCloudCover", 0, 100)
	f.integer("limit", 1, 50)
	f.str("cursor", false, false, 1, 512)
	f.noUnknown("startTime", "endTime", "maxCloudCover", "limit", "cursor")
	if problem := f.result(); problem != nil {
		return nil, problem
	}
	if len(f.canonical) == 0 {
		return raw, nil
	}
	for name, text := range f.canonical {
		obj[name] = text
	}
	rewritten, marshalErr := json.Marshal(obj)
	if marshalErr != nil {
		return nil, domain.ValidationFailed("The request body is invalid.")
	}
	return rewritten, nil
}

// ValidateComparisonCreate checks a ComparisonCreate body.
func ValidateComparisonCreate(raw []byte) ([]byte, *domain.Error) {
	obj, err := parseObject(raw)
	if err != nil {
		return nil, err
	}
	f := &fields{obj: obj}
	f.uuid("siteId")
	f.uuid("beforeSceneId")
	f.uuid("afterSceneId")
	f.noUnknown("siteId", "beforeSceneId", "afterSceneId")
	return raw, f.result()
}

// ValidateReviewCreate checks a ReviewCreate body.
func ValidateReviewCreate(raw []byte) ([]byte, *domain.Error) {
	obj, err := parseObject(raw)
	if err != nil {
		return nil, err
	}
	f := &fields{obj: obj}
	f.enum("decision", "change_observed", "no_change", "uncertain")
	f.str("note", false, true, 0, 2000)
	f.noUnknown("decision", "note")
	return raw, f.result()
}

// parseQueryLenient reads a raw query string the way Python's does: a pair with broken
// percent-encoding is kept as literal text (and then fails validation) instead of being dropped
// silently, as url.Values from net/http would.
func parseQueryLenient(raw string) url.Values {
	values := url.Values{}
	for _, pair := range strings.Split(raw, "&") {
		if pair == "" {
			continue
		}
		key, value, _ := strings.Cut(pair, "=")
		if decoded, err := url.QueryUnescape(key); err == nil {
			key = decoded
		}
		if decoded, err := url.QueryUnescape(value); err == nil {
			value = decoded
		}
		values[key] = append(values[key], value)
	}
	return values
}

// ValidatePaging checks the limit and cursor query parameters of a list operation.
func ValidatePaging(q url.Values) *domain.Error {
	var issues []domain.FieldIssue
	if values, present := q["limit"]; present {
		if len(values) != 1 || !limitRE.MatchString(values[0]) {
			issues = append(issues, domain.FieldIssue{Pointer: "limit", Message: "limit must be an integer from 1 to 100"})
		} else if n, _ := strconv.Atoi(values[0]); n < 1 || n > 100 {
			issues = append(issues, domain.FieldIssue{Pointer: "limit", Message: "limit must be an integer from 1 to 100"})
		}
	}
	if values, present := q["cursor"]; present {
		if n := utf8.RuneCountInString(values[0]); len(values) != 1 || n < 1 || n > 512 {
			issues = append(issues, domain.FieldIssue{Pointer: "cursor", Message: "cursor must be 1 to 512 characters"})
		}
	}
	if len(issues) == 0 {
		return nil
	}
	return domain.ValidationFailed("", issues...)
}

// ValidateIdempotencyKey checks the single Idempotency-Key header of POST /comparisons.
func ValidateIdempotencyKey(header http.Header) (string, *domain.Error) {
	values := header.Values("Idempotency-Key")
	if len(values) != 1 {
		message := "Idempotency-Key is required"
		if len(values) > 1 {
			message = "Idempotency-Key must be sent once"
		}
		return "", domain.FieldError("Idempotency-Key", message)
	}
	if !idempotencyKeyRE.MatchString(values[0]) {
		return "", domain.FieldError("Idempotency-Key", "Idempotency-Key must be 8-128 characters of A-Z a-z 0-9 . _ ~ -")
	}
	return values[0], nil
}

// ValidRequestID reports whether an X-Request-Id value may be echoed.
func ValidRequestID(v string) bool { return requestIDRE.MatchString(v) }
