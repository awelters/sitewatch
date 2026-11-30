package service

import (
	"context"

	"github.com/awelters/sitewatch/services/api-go/internal/db"
	"github.com/awelters/sitewatch/services/api-go/internal/domain"
	"github.com/awelters/sitewatch/services/api-go/internal/httpapi/apigen"
)

// Readiness reports database reachability and migration level. It makes no provider call and is
// bounded by the readiness timeout.
func (s *Service) Readiness(ctx context.Context) apigen.Readiness {
	ctx, cancel := context.WithTimeout(ctx, s.opts.ReadinessTimeout)
	defer cancel()
	version, err := s.q.GetSchemaVersion(ctx)
	if err != nil {
		if !db.IsUndefinedTable(err) {
			return readiness(apigen.NotReady, apigen.ReadinessDatabaseUnavailable, nil)
		}
		version = 0 // reachable, but no migration has ever been applied
	}
	v := int(version)
	if v >= domain.RequiredSchemaVersion {
		return readiness(apigen.Ready, apigen.ReadinessDatabaseOk, &v)
	}
	return readiness(apigen.NotReady, apigen.ReadinessDatabaseOk, &v)
}

func readiness(status apigen.ReadinessStatus, database apigen.ReadinessDatabase, version *int) apigen.Readiness {
	return apigen.Readiness{
		Status: status, Database: database, SchemaVersion: version, RequiredSchemaVersion: domain.RequiredSchemaVersion,
	}
}
