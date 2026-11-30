package db

import (
	"context"
	"errors"
	"io"
	"net"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
)

// PostgreSQL error codes the application maps.
const (
	codeCheckViolation = "23514"
	codeUndefinedTable = "42P01"
	codeInternalError  = "XX000"
)

// IsTransient reports whether an error is infrastructure trouble (connection loss, timeout, server
// shutdown, resource exhaustion, serialization failure) that a later attempt may not see.
func IsTransient(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return true
	}
	var connectErr *pgconn.ConnectError
	if errors.As(err, &connectErr) {
		return true
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch {
		case strings.HasPrefix(pgErr.Code, "08"), strings.HasPrefix(pgErr.Code, "53"),
			strings.HasPrefix(pgErr.Code, "57"), strings.HasPrefix(pgErr.Code, "40"):
			return true
		}
		return false
	}
	// pgx and puddle report a closed pool or a dead connection with plain error texts.
	msg := err.Error()
	return strings.Contains(msg, "closed pool") || strings.Contains(msg, "conn closed") ||
		strings.Contains(msg, "failed to connect")
}

// CheckViolation returns the violated constraint name when err is a CHECK violation.
func CheckViolation(err error) (constraint string, ok bool) {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == codeCheckViolation {
		return pgErr.ConstraintName, true
	}
	return "", false
}

// IsDataError reports a rejected value: a data exception (class 22) or PostGIS's internal error
// (XX000) about unparsable GeoJSON.
func IsDataError(err error) bool {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return false
	}
	return strings.HasPrefix(pgErr.Code, "22") || pgErr.Code == codeInternalError
}

// IsUndefinedTable reports a missing relation (the schema has never been migrated).
func IsUndefinedTable(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == codeUndefinedTable
}

// MessageMentionsGeometry reports whether a database error text is about a geometry/GeoJSON value.
func MessageMentionsGeometry(err error) bool {
	text := strings.ToLower(err.Error())
	for _, word := range []string{"geojson", "geometry", "polygon", "ring", "coordinate"} {
		if strings.Contains(text, word) {
			return true
		}
	}
	return false
}
