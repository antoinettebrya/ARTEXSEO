package server

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/wordpress"
	"github.com/google/uuid"
)

func TestSEOLaunchReadinessUsesSiteOwnerAndDoesNotCreateWork(t *testing.T) {
	t.Setenv("ARTEX_SEO_BACKUP_REHEARSAL_FILE", "")
	f := newSEOImageWorkflowTest(t, seoImageWorkflowCase{count: 1})
	ledger := func() [3]int {
		t.Helper()
		var counts [3]int
		err := f.pg.QueryRowContext(t.Context(), `SELECT
(SELECT count(*) FROM seo.tasks), (SELECT count(*) FROM public.llm_profile_versions),
(SELECT count(*) FROM seo.release_operations)`).Scan(&counts[0], &counts[1], &counts[2])
		if err != nil {
			t.Fatal(err)
		}
		return counts
	}
	before := ledger()
	path := f.autonomous() + "/releases?launch_readiness=1"
	raw := f.call(http.MethodGet, path, nil, "", http.StatusOK)
	var view seoLaunchReadiness
	if err := json.Unmarshal(raw, &view); err != nil || view.Site != f.site.ID || view.CheckedAt.IsZero() {
		t.Fatalf("invalid readiness view: %s %v", raw, err)
	}
	for _, secret := range []string{"local-fixture", f.token, f.s.m.dir, "other-image-site", "sealed_profile"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("response exposed private configuration or another site")
		}
	}
	checks := map[string]seoLaunchCheck{}
	for _, item := range view.Checks {
		if item.Reason == "" || len(item.Affects) == 0 || item.Status == seoLaunchBlocked && item.Remediation == "" {
			t.Fatalf("readiness item has no actionable status: %+v", item)
		}
		checks[item.Key] = item
	}
	for _, key := range []string{"runtime", "postgres", "main_migrations", "seo_migrations",
		"content_policy", "release_policy", "independent_models", db.SEOContentRole, db.SEOReviewerRole,
		db.SEORepairerRole, db.SEOFinalQARole, db.SEOImageGenRole, db.SEOVisualQARole, "storage"} {
		if checks[key].Status != seoLaunchReady {
			t.Errorf("%s should be ready: %+v", key, checks[key])
		}
	}
	for _, key := range []string{"seo_adapter", "source_gsc", "source_market", "source_pages", "theme_worker"} {
		if checks[key].Status != seoLaunchDisabled {
			t.Errorf("%s should be shown as disabled: %+v", key, checks[key])
		}
	}
	for _, key := range []string{"bridge", "pilot", "backup"} {
		if checks[key].Status != seoLaunchBlocked {
			t.Errorf("%s should have actionable missing readiness: %+v", key, checks[key])
		}
	}
	if after := ledger(); after != before {
		t.Fatalf("a readiness read created work or froze model versions: before=%v after=%v", before, after)
	}
	other := strings.Replace(path, "/"+f.site.ID+"/", "/other-image-site/", 1)
	f.call(http.MethodGet, other, nil, "", http.StatusNotFound)
	f.exec(`UPDATE seo.site_memberships SET role='seo_approver' WHERE (site_id,account_id)=($1,$2)`, f.site.ID, f.owner)
	f.call(http.MethodGet, path, nil, "", http.StatusForbidden)
}

func TestSEOLaunchBackupEvidenceRequiresMatchingFreshRestore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "backup-evidence.json")
	t.Setenv("ARTEX_SEO_BACKUP_REHEARSAL_FILE", path)
	now := time.Now().UTC()
	connection := db.SEOBridgeConnection{Site: "backup-fixture", Remote: uuid.NewString(), Status: "verified"}
	valid := seoBackupEvidence{Site: connection.Site, Remote: connection.Remote, BackupAt: now.Add(-2 * time.Hour),
		RestoredAt: now.Add(-time.Hour), Evidence: wordpress.Hash([]byte("isolated restore report")), Checks: seoBackupRecoveryChecks}
	for _, test := range []struct {
		name  string
		check string
		edit  func(*seoBackupEvidence)
	}{
		{"valid", "backup_rehearsal_recorded", nil},
		{"wrong installation", "backup_evidence_scope_changed", func(e *seoBackupEvidence) { e.Remote = uuid.NewString() }},
		{"missing checks", "backup_evidence_invalid", func(e *seoBackupEvidence) { e.Checks = e.Checks[1:] }},
		{"duplicate checks", "backup_evidence_invalid", func(e *seoBackupEvidence) {
			e.Checks = slices.Clone(e.Checks)
			e.Checks[0] = e.Checks[1]
		}},
		{"expired", "backup_evidence_expired", func(e *seoBackupEvidence) { e.BackupAt = now.Add(-8 * 24 * time.Hour) }},
		{"future", "backup_evidence_invalid", func(e *seoBackupEvidence) { e.RestoredAt = now.Add(time.Hour) }},
	} {
		t.Run(test.name, func(t *testing.T) {
			evidence := valid
			if test.edit != nil {
				test.edit(&evidence)
			}
			body, err := json.Marshal(evidence)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, body, 0600); err != nil {
				t.Fatal(err)
			}
			check := launchBackupCheck(connection, now)
			if check.Reason != test.check || (check.Status == seoLaunchReady) != (test.edit == nil) {
				t.Fatalf("unexpected backup status: %+v", check)
			}
			if check.Status == seoLaunchReady && (check.ObservedAt == nil || !check.ObservedAt.Equal(evidence.RestoredAt)) {
				t.Fatal("restore date missing")
			}
		})
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if check := launchBackupCheck(connection, now); check.Reason != "backup_evidence_unreadable" {
		t.Fatalf("world-readable evidence unexpectedly trusted: %+v", check)
	}
}

func TestSEOLaunchReadinessReportsCheckedGSCDates(t *testing.T) {
	items := launchSourceChecks([]db.SEOSearchSource{{Source: "gsc", Status: "ready", Coverage: json.RawMessage(`[
  {"day":"2026-11-28","state":"empty"},
  {"day":"2026-11-29","state":"missing"},
  {"day":"2026-11-30","state":"final"},
  {"day":"2026-11-30","state":"final"},
  {"day":"2026-12-01","state":"incomplete"},
  {"day":"invalid","state":"final"}
]`)}}, nil)
	item := items[0]
	if item.Key != "source_gsc" || item.WindowStart != "2026-11-28" ||
		item.WindowEnd != "2026-11-30" || item.WindowDays != 2 {
		t.Fatalf("unexpected checked GSC dates: %+v", item)
	}
}
