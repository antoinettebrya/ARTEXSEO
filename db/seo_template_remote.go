package db

import (
	"context"
	"database/sql"
	"errors"
)

func requireSEOTemplateWorkerScope(ctx context.Context, tx *sql.Tx, req SEOTemplateImplementationRequest) error {
	if len(req.Workers) == 0 {
		return nil
	}
	if len(req.Workers) > 8 || req.Block != nil || req.Elementor != nil {
		return ErrSEOReleaseAuthority
	}
	var installation string
	err := tx.QueryRowContext(ctx, `SELECT remote_identity FROM seo.cms_connections
WHERE (site_id,id,revision)=($1,$2,$3) AND is_current AND status='verified' AND bridge_v2`,
		req.Site, req.Connection, req.ConnectionRevision).Scan(&installation)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrSEOReleaseAuthority
	}
	if err != nil {
		return err
	}
	previous := ""
	for _, scope := range req.Workers {
		if !scope.Valid() || installation != scope.Installation || scope.Worker <= previous ||
			req.Impact != nil && req.Impact.Installation != scope.Installation {
			return ErrSEOReleaseAuthority
		}
		previous = scope.Worker
	}
	return nil
}
