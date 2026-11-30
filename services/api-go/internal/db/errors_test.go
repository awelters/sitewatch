package db

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
)

func pgErr(code, constraint string) error {
	return fmt.Errorf("query: %w", &pgconn.PgError{Code: code, ConstraintName: constraint, Message: "message"})
}

func TestIsTransient(t *testing.T) {
	transient := []error{
		context.DeadlineExceeded, io.EOF, io.ErrUnexpectedEOF,
		&net.OpError{Op: "read", Err: errors.New("connection reset by peer")},
		fmt.Errorf("wrapped: %w", &net.DNSError{IsTimeout: true}),
		pgErr("08006", ""), pgErr("53300", ""), pgErr("57P01", ""), pgErr("57014", ""), pgErr("40001", ""), pgErr("40P01", ""),
		&pgconn.ConnectError{},
		errors.New("closed pool"),
		errors.New("conn closed"),
		errors.New("failed to connect to `host=127.0.0.1`"),
	}
	for _, err := range transient {
		assert.True(t, IsTransient(err), "%v", err)
	}
	for _, err := range []error{nil, errors.New("boom"), context.Canceled, pgErr("23505", "x"), pgErr("23514", "sites_geom_valid"), pgErr("22023", "")} {
		assert.False(t, IsTransient(err), "%v", err)
	}
}

func TestCheckViolation(t *testing.T) {
	name, ok := CheckViolation(pgErr("23514", "sites_geom_valid"))
	assert.True(t, ok)
	assert.Equal(t, "sites_geom_valid", name)
	_, ok = CheckViolation(pgErr("23505", "x"))
	assert.False(t, ok)
	_, ok = CheckViolation(errors.New("plain"))
	assert.False(t, ok)
}

func TestIsDataErrorAndUndefinedTable(t *testing.T) {
	assert.True(t, IsDataError(pgErr("22P02", "")))
	assert.True(t, IsDataError(pgErr("XX000", "")))
	assert.False(t, IsDataError(pgErr("23514", "")))
	assert.False(t, IsDataError(errors.New("plain")))

	assert.True(t, IsUndefinedTable(pgErr("42P01", "")))
	assert.False(t, IsUndefinedTable(pgErr("42703", "")))
	assert.False(t, IsUndefinedTable(errors.New("plain")))
}

func TestMessageMentionsGeometry(t *testing.T) {
	for _, text := range []string{"invalid GeoJSON representation", "Geometry has too few points", "bad polygon", "ring not closed", "bad coordinate"} {
		assert.True(t, MessageMentionsGeometry(errors.New(text)), text)
	}
	assert.False(t, MessageMentionsGeometry(errors.New("deadlock detected")))
}
