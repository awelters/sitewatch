package domain

import (
	"encoding/base64"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTimeIDCursorRoundTrip(t *testing.T) {
	id := uuid.MustParse("0b6b6a8c-6a0c-4b9e-8a0f-5c3b6d5a1f01")
	when := time.Date(2026, 11, 25, 16, 10, 0, 123456000, time.FixedZone("x", 3600))
	token, err := EncodeTimeID("sites", "bind", when, id)
	require.NoError(t, err)
	assert.LessOrEqual(t, len(token), MaxCursorLength)

	gotTime, gotID, err := DecodeTimeID(token, "sites", "bind")
	require.NoError(t, err)
	assert.True(t, when.Equal(gotTime))
	assert.Equal(t, time.UTC, gotTime.Location())
	assert.Equal(t, id, gotID)
}

func TestCursorIsBoundToItsQuery(t *testing.T) {
	id := uuid.New()
	token, err := EncodeTimeID("scene-search", "site-a", time.Now(), id)
	require.NoError(t, err)

	_, _, err = DecodeTimeID(token, "scene-search", "site-b")
	require.ErrorIs(t, err, ErrInvalidCursor)
	_, _, err = DecodeTimeID(token, "sites", "site-a")
	require.ErrorIs(t, err, ErrInvalidCursor)
	_, err = DecodeSeq(token, "site-a")
	require.ErrorIs(t, err, ErrInvalidCursor)
}

func TestCursorRejectsGarbage(t *testing.T) {
	for _, token := range []string{
		"", "garbage", "not-a-real-cursor", "!!!!",
		base64.RawURLEncoding.EncodeToString([]byte("not json")),
		base64.RawURLEncoding.EncodeToString([]byte(`{"k":"sites"}`)),
		base64.RawURLEncoding.EncodeToString([]byte(`[]`)),
	} {
		_, _, err := DecodeTimeID(token, "sites", "")
		assert.ErrorIs(t, err, ErrInvalidCursor, token)
	}
}

func TestCursorRejectsMalformedPositions(t *testing.T) {
	forge := func(kind, binding, position string) string {
		raw := []byte(`{"k":"` + kind + `","b":"` + fingerprint(kind, binding) + `","p":` + position + `}`)
		return base64.RawURLEncoding.EncodeToString(raw)
	}
	for _, position := range []string{`[]`, `["x"]`, `[1,2]`, `["not-a-time","not-a-uuid"]`, `["2026-11-25T16:10:00","` + uuid.NewString() + `"]`} {
		_, _, err := DecodeTimeID(forge("sites", "", position), "sites", "")
		assert.ErrorIs(t, err, ErrInvalidCursor, position)
	}
	for _, position := range []string{`[]`, `[0]`, `[-3]`, `[1.5]`, `[1.0]`, `["1"]`, `[1,2]`} {
		_, err := DecodeSeq(forge("reviews", "c", position), "c")
		assert.ErrorIs(t, err, ErrInvalidCursor, position)
	}
}

func TestSeqCursorRoundTripAndPadding(t *testing.T) {
	token, err := EncodeSeq("c1", 42)
	require.NoError(t, err)
	seq, err := DecodeSeq(token, "c1")
	require.NoError(t, err)
	assert.EqualValues(t, 42, seq)

	// A client that re-pads the token (RFC 4648 with "=") is still understood.
	seq, err = DecodeSeq(token+"==", "c1")
	require.NoError(t, err)
	assert.EqualValues(t, 42, seq)

	_, err = DecodeSeq(token, "c2")
	require.ErrorIs(t, err, ErrInvalidCursor)
}

func TestRequestHashIsCanonicalAndStable(t *testing.T) {
	site := uuid.MustParse("7b1f0c52-3d1e-4a46-9f43-0a5f2b6c1e10")
	before := uuid.MustParse("0b6b6a8c-6a0c-4b9e-8a0f-5c3b6d5a1f01")
	after := uuid.MustParse("0b6b6a8c-6a0c-4b9e-8a0f-5c3b6d5a1f04")

	got := RequestHash(site, before, after)
	assert.Regexp(t, `^[0-9a-f]{64}$`, got)
	// SHA-256 of the compact canonical JSON in the documented key order.
	assert.Equal(t, "39d3c82cebd6011c35f7abf3d2601da529e9a248c10e6c45beb6e7416091dca6", got, "value produced by the Python backend, so both agree")
	assert.NotEqual(t, got, RequestHash(site, after, before))
}
