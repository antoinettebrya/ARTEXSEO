package db

import (
	"io/fs"
	"slices"
	"testing"
	"testing/fstest"
)

func TestRebuildMigrationLineagesPreserveExistingReceipts(t *testing.T) {
	for _, lineage := range []string{"r1", "r2", "main", "mixed", "tampered"} {
		t.Run(lineage, func(t *testing.T) {
			dsn := scratchDSN(t, "lineage_"+lineage)
			old := fstest.MapFS{}
			entries, err := fs.ReadDir(migrationsFS(), ".")
			if err != nil {
				t.Fatal(err)
			}
			for _, entry := range entries {
				name := entry.Name()
				version := name[:4]
				historicalName := name
				switch {
				case version <= "0015":
				case version == "0025" && lineage != "main":
					historicalName = "0016_seo_llm_profiles.sql"
				case version == "0026" && lineage == "r2":
					historicalName = "0017_seo_task_domain.sql"
				default:
					continue
				}
				data, err := fs.ReadFile(migrationsFS(), name)
				if err != nil {
					t.Fatal(err)
				}
				old[historicalName] = &fstest.MapFile{Data: data}
			}
			before, err := openWithMigrations(dsn, old)
			if err != nil {
				t.Fatal(err)
			}
			register := func(version int, r migrationIdentity) {
				t.Helper()
				if _, err := before.Exec(`INSERT INTO schema_migrations(version,name,checksum) VALUES($1,$2,$3)`, version, r.name, r.checksum); err != nil {
					t.Fatal(err)
				}
			}
			switch lineage {
			case "main":
				for i, r := range priorMainMigrations {
					register(16+i, r)
				}
			case "mixed":
				register(17, priorMainMigrations[1])
			case "tampered":
				if _, err := before.Exec(`UPDATE schema_migrations SET checksum='mismatch' WHERE version=16`); err != nil {
					t.Fatal(err)
				}
			}
			history := readApplied(t, before)
			before.Close()
			upgraded, err := Open(dsn)
			if lineage == "mixed" || lineage == "tampered" {
				if err == nil {
					upgraded.Close()
					t.Fatal("invalid migration lineage was accepted")
				}
				reopened, err := openWithMigrations(dsn, old)
				if err == nil {
					reopened.Close()
					t.Fatal("original invalid receipt disappeared")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer upgraded.Close()
			var domain, appendOnly bool
			if err := upgraded.QueryRow(`SELECT
    EXISTS(SELECT 1 FROM information_schema.columns WHERE table_schema='public' AND table_name='tasks' AND column_name='task_domain'),
    EXISTS(SELECT 1 FROM pg_trigger WHERE tgname='llm_profile_versions_append_only' AND tgenabled='A')`).
				Scan(&domain, &appendOnly); err != nil || !domain || !appendOnly {
				t.Fatalf("shared schema incomplete for %s: %v, %v, %v", lineage, domain, appendOnly, err)
			}
			got := readApplied(t, upgraded)
			var expected []int
			switch lineage {
			case "r1":
				expected = []int{26, 27, 28, 29}
			case "r2":
				expected = []int{27, 28, 29}
			case "main":
				expected = []int{25, 26, 27, 28, 29}
			}
			if len(got) != len(history)+len(expected) {
				t.Fatalf("migration receipts changed unexpectedly on %s: %d vs %d+%d", lineage, len(got), len(history), len(expected))
			}
			for i, receipt := range history {
				if actual := got[i]; actual.version != receipt.version || actual.name != receipt.name ||
					actual.checksum != receipt.checksum || !actual.appliedAt.Equal(receipt.appliedAt) {
					t.Fatalf("historical receipt was rewritten on %s: %d", lineage, receipt.version)
				}
			}
			added := make([]int, 0, len(expected))
			for _, receipt := range got[len(history):] {
				added = append(added, receipt.version)
			}
			if !slices.Equal(added, expected) {
				t.Fatalf("added migration versions %v, want %v", added, expected)
			}
			again, err := Open(dsn)
			if err != nil {
				t.Fatal(err)
			}
			again.Close()
		})
	}
}
