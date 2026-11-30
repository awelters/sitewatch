// Package planet holds the imagery-provider boundary used by the API (search) and the worker
// (render): a deterministic offline fake driven by fixtures/planet and the Planet Sandbox adapter
// over the Sentinel Hub Catalog and Processing APIs.
package planet

import (
	"context"
	"errors"
	"time"
)

// FailureCode is a safe job/provider failure category (the JobFailureCode enum of the contract).
type FailureCode string

// Failure codes.
const (
	CodeUpstreamDenied      FailureCode = "upstream_denied"
	CodeUpstreamRateLimited FailureCode = "upstream_rate_limited"
	CodeUpstreamTimeout     FailureCode = "upstream_timeout"
	CodeUpstreamUnavailable FailureCode = "upstream_unavailable"
	CodeNoImagery           FailureCode = "no_imagery"
	CodeProcessingFailed    FailureCode = "processing_failed"
	CodeArtifactFailed      FailureCode = "artifact_failed"
	CodeInternalError       FailureCode = "internal_error"
)

var safeMessages = map[FailureCode]string{
	CodeUpstreamDenied:      "The imagery provider denied access to this request.",
	CodeUpstreamRateLimited: "The imagery provider is rate limiting requests. Try again later.",
	CodeUpstreamTimeout:     "The imagery provider did not answer in time.",
	CodeUpstreamUnavailable: "The imagery provider is temporarily unavailable.",
	CodeNoImagery:           "The imagery provider has no imagery for this scene.",
	CodeProcessingFailed:    "The imagery could not be rendered.",
	CodeArtifactFailed:      "The rendered image could not be stored.",
	CodeInternalError:       "An internal error stopped this job.",
}

// SafeMessage is the fixed, displayable message for a failure code. Provider bodies never reach it.
func SafeMessage(code FailureCode) string { return safeMessages[code] }

// Error is a provider failure. Its text is fixed per code, never a provider response body.
type Error struct {
	Code FailureCode
	// RetryAfter is the provider's hint in seconds, when it gave one.
	RetryAfter *int
}

// NewError builds a provider error without a retry hint.
func NewError(code FailureCode) *Error { return &Error{Code: code} }

func (e *Error) Error() string { return string(e.Code) }

// Message is the safe message for this error's code.
func (e *Error) Message() string { return SafeMessage(e.Code) }

// Retryable reports whether a later attempt may succeed.
func (e *Error) Retryable() bool {
	switch e.Code {
	case CodeUpstreamTimeout, CodeUpstreamRateLimited, CodeUpstreamUnavailable:
		return true
	default:
		return false
	}
}

// ErrTooManyScenes means the interval holds more scenes than one search may collect.
var ErrTooManyScenes = errors.New("the interval contains too many scenes")

// Descriptor identifies a provider and carries the provenance text it contributes.
type Descriptor struct {
	Name         string
	Collection   string
	DataMode     string // synthetic_demo or planet_sandbox
	Attribution  string
	License      string
	Mosaicking   string // SIMPLE, TILE, ORBIT or empty when unknown
	RenderWidth  int
	RenderHeight int
}

// SearchQuery is a catalog search. Only the fake provider reads SiteName (its outcomes are triggered
// by it); the live adapter never sends user text to the vendor.
type SearchQuery struct {
	SiteName        string
	GeometryGeoJSON string
	Start           time.Time
	End             time.Time
}

// SceneCandidate is one scene found by a search.
type SceneCandidate struct {
	ItemID           string
	AcquiredAt       time.Time
	CloudCover       *float64 // nil when the provider gave none; never coerced to 0
	FootprintGeoJSON string   // MultiPolygon GeoJSON text
	Metadata         map[string]any
}

// RenderRequest asks for one true-color image of the site bounds at a scene's acquisition time.
type RenderRequest struct {
	SiteName   string
	ItemID     string
	AcquiredAt time.Time
	// Bounds is west, south, east, north of the site; the live adapter renders exactly this box.
	Bounds [4]float64
	Width  int
	Height int
}

// RenderedImage is a rendered PNG with the bounds it covers and the sources actually used.
type RenderedImage struct {
	PNG           []byte
	Width         int
	Height        int
	Bounds        [4]float64
	SourceItemIDs []string
}

// Provider is the imagery-provider boundary.
type Provider interface {
	Descriptor() Descriptor
	// Search returns scenes in the interval whose footprint intersects the geometry, in any order.
	Search(ctx context.Context, q SearchQuery) ([]SceneCandidate, error)
	Render(ctx context.Context, r RenderRequest) (RenderedImage, error)
}
