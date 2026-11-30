package domain

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/google/uuid"
)

// MaxCursorLength is the contract's maximum cursor length.
const MaxCursorLength = 512

// ErrInvalidCursor reports a cursor that does not decode or belongs to another query.
var ErrInvalidCursor = errors.New("invalid cursor")

type cursorEnvelope struct {
	Kind     string            `json:"k"`
	Binding  string            `json:"b"`
	Position []json.RawMessage `json:"p"`
}

func fingerprint(kind, binding string) string {
	sum := sha256.Sum256([]byte(kind + "\x00" + binding))
	return hex.EncodeToString(sum[:])[:16]
}

func encodeCursor(kind, binding string, position []any) (string, error) {
	payload, err := json.Marshal(map[string]any{"k": kind, "b": fingerprint(kind, binding), "p": position})
	if err != nil {
		return "", fmt.Errorf("encode cursor: %w", err)
	}
	token := base64.RawURLEncoding.EncodeToString(payload)
	if len(token) > MaxCursorLength {
		return "", errors.New("cursor too long")
	}
	return token, nil
}

// decodeCursor returns the position for a cursor issued for the same kind and binding.
func decodeCursor(token, kind, binding string) ([]json.RawMessage, error) {
	data, err := base64.RawURLEncoding.DecodeString(trimPadding(token))
	if err != nil {
		return nil, fmt.Errorf("%w: not a cursor issued by this API", ErrInvalidCursor)
	}
	var env cursorEnvelope
	if err := json.Unmarshal(data, &env); err != nil || env.Position == nil {
		return nil, fmt.Errorf("%w: not a cursor issued by this API", ErrInvalidCursor)
	}
	if env.Kind != kind || env.Binding != fingerprint(kind, binding) {
		return nil, fmt.Errorf("%w: cursor does not belong to this request", ErrInvalidCursor)
	}
	return env.Position, nil
}

func trimPadding(s string) string {
	for len(s) > 0 && s[len(s)-1] == '=' {
		s = s[:len(s)-1]
	}
	return s
}

// EncodeTimeID is a (timestamp, id) keyset cursor bound to the query that produced it.
func EncodeTimeID(kind, binding string, when time.Time, id uuid.UUID) (string, error) {
	return encodeCursor(kind, binding, []any{when.UTC().Format(time.RFC3339Nano), id.String()})
}

// DecodeTimeID decodes a cursor made by EncodeTimeID.
func DecodeTimeID(token, kind, binding string) (time.Time, uuid.UUID, error) {
	position, err := decodeCursor(token, kind, binding)
	if err != nil {
		return time.Time{}, uuid.Nil, err
	}
	malformed := fmt.Errorf("%w: malformed cursor position", ErrInvalidCursor)
	if len(position) != 2 {
		return time.Time{}, uuid.Nil, malformed
	}
	var when, id string
	if json.Unmarshal(position[0], &when) != nil || json.Unmarshal(position[1], &id) != nil {
		return time.Time{}, uuid.Nil, malformed
	}
	parsed, err := time.Parse(time.RFC3339Nano, when)
	if err != nil {
		return time.Time{}, uuid.Nil, malformed
	}
	parsedID, err := uuid.Parse(id)
	if err != nil {
		return time.Time{}, uuid.Nil, malformed
	}
	return parsed.UTC(), parsedID, nil
}

// EncodeSeq is a review-sequence cursor bound to a comparison.
func EncodeSeq(binding string, seq int64) (string, error) {
	return encodeCursor("reviews", binding, []any{seq})
}

// DecodeSeq decodes a cursor made by EncodeSeq.
func DecodeSeq(token, binding string) (int64, error) {
	position, err := decodeCursor(token, "reviews", binding)
	if err != nil {
		return 0, err
	}
	if len(position) != 1 {
		return 0, fmt.Errorf("%w: malformed cursor position", ErrInvalidCursor)
	}
	seq, err := strconv.ParseInt(string(position[0]), 10, 64)
	if err != nil || seq < 1 {
		return 0, fmt.Errorf("%w: malformed cursor position", ErrInvalidCursor)
	}
	return seq, nil
}

// RequestHash is the lowercase-hex SHA-256 of the canonical comparison request: compact JSON with
// the keys siteId, beforeSceneId, afterSceneId in that order and lowercase hyphenated UUIDs.
func RequestHash(siteID, beforeID, afterID uuid.UUID) string {
	canonical := fmt.Sprintf(`{"siteId":%q,"beforeSceneId":%q,"afterSceneId":%q}`,
		siteID.String(), beforeID.String(), afterID.String())
	sum := sha256.Sum256([]byte(canonical))
	return hex.EncodeToString(sum[:])
}
