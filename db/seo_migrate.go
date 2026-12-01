package db

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
)

// These are the published SEO migrations, including their original ledger
// identifiers and byte checksums. The SEO product and the shared task runtime use the same ledger.
//
//go:embed seo_migrations/*.sql
var embeddedSEOMigrations embed.FS

func (d *DB) MigrateSEOSharedTasks(ctx context.Context) error {
	files, err := fs.Sub(embeddedSEOMigrations, "seo_migrations")
	if err != nil {
		return err
	}
	migrations, err := loadMigrations(files)
	if err != nil {
		return err
	}
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Coordinate with the frozen SEO ledger's original migration lock.
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(721061527);
CREATE SCHEMA IF NOT EXISTS seo;
CREATE TABLE IF NOT EXISTS seo.schema_migrations (
    version TEXT PRIMARY KEY, checksum TEXT NOT NULL, applied_at TIMESTAMPTZ NOT NULL DEFAULT now()
);`); err != nil {
		return err
	}
	known := make(map[string]string, len(migrations))
	for _, migration := range migrations {
		known["migrations/"+migration.name] = migration.checksum
	}
	applied := map[string]bool{}
	latest := ""
	rows, err := tx.QueryContext(ctx, `SELECT version, checksum FROM seo.schema_migrations`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var name, checksum string
		if err := rows.Scan(&name, &checksum); err != nil {
			return err
		}
		if known[name] != checksum || checksum == "" {
			return fmt.Errorf("unknown or changed SEO migration %s", name)
		}
		applied[name] = true
		latest = max(latest, name)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, migration := range migrations {
		name := "migrations/" + migration.name
		if applied[name] {
			continue
		}
		if name < latest {
			return fmt.Errorf("SEO migration %s is out of order", name)
		}
		if _, err := tx.ExecContext(ctx, migration.sql); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO seo.schema_migrations(version, checksum) VALUES($1,$2)`, name, migration.checksum); err != nil {
			return err
		}
	}
	return tx.Commit()
}
