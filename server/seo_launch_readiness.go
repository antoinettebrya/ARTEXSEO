package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"runtime/debug"
	"slices"
	"strconv"
	"time"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/searchsync"
	"github.com/Autumn-27/artex/internal/wordpress"
	"github.com/Autumn-27/artex/llmpool"
)

type seoLaunchReadiness struct {
	Site      string           `json:"site_id"`
	CheckedAt time.Time        `json:"checked_at"`
	Checks    []seoLaunchCheck `json:"checks"`
}

type seoLaunchCheck struct {
	Key          string     `json:"key"`
	Status       string     `json:"status"`
	Reason       string     `json:"reason"`
	Affects      []string   `json:"affects"`
	Remediation  string     `json:"remediation,omitempty"`
	Version      string     `json:"version,omitempty"`
	Identity     string     `json:"identity,omitempty"`
	Capabilities []string   `json:"capabilities,omitempty"`
	ObservedAt   *time.Time `json:"observed_at,omitempty"`
	NextAt       *time.Time `json:"next_at,omitempty"`
	WindowStart  string     `json:"window_start,omitempty"`
	WindowEnd    string     `json:"window_end,omitempty"`
	WindowDays   int        `json:"window_days,omitempty"`
}

const (
	seoLaunchReady     = "ready"
	seoLaunchBlocked   = "blocked"
	seoLaunchAttention = "attention"
	seoLaunchDisabled  = "disabled"
)

func launchCheck(key, status, reason, remediation string, affects ...string) seoLaunchCheck {
	return seoLaunchCheck{Key: key, Status: status, Reason: reason, Remediation: remediation, Affects: affects}
}

func (s *Server) getSEOLaunchReadiness(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	r = r.WithContext(ctx)
	tx := s.wpTransaction(w, r)
	if tx == nil {
		return
	}
	defer tx.Close()
	if _, err := s.wpConfigurationOperator(r, tx); err != nil {
		wpError(w, err)
		return
	}
	out := seoLaunchReadiness{Site: tx.Site.ID, CheckedAt: time.Now().UTC()}
	active := tx.Site.Status == "active"
	content, contentErr := tx.AutonomousPolicy()
	release, releaseErr := tx.ReleasePolicy()
	releaseOwner, ownerErr := tx.SEOLaunchReleaseOwner(release)
	connection, connErr := tx.Connection("")
	var sources []db.SEOSearchSource
	var sourceErr error
	if connErr == nil || errors.Is(connErr, db.ErrSEOTaskNotFound) {
		sources, sourceErr = tx.SearchSources()
	} else {
		sourceErr = connErr
	}
	models, modelErr := tx.SEOLaunchModels(content, release)
	template, templateOwner, templateErr := tx.SEOLaunchTemplatePolicy()
	tx.Close() // Do not hold any site lock while making signed read-only probes.

	out.Checks = append(out.Checks, launchRuntimeCheck())
	out.Checks = append(out.Checks, launchDatabaseChecks(s.m.pg.SEOLaunchDatabaseStatus(ctx))...)
	out.Checks = append(out.Checks, launchPolicyChecks(active, content, release, releaseOwner, contentErr, releaseErr, ownerErr)...)
	out.Checks = append(out.Checks, s.launchModelChecks(models, modelErr, content, release, template)...)
	bridge, identity, bridgeOK := s.launchBridgeCheck(ctx, connection, connErr, release)
	out.Checks = append(out.Checks, bridge,
		launchPilotCheck(connection, identity, bridgeOK, out.CheckedAt),
		launchSEOAdapterCheck(release, identity, bridgeOK))
	out.Checks = append(out.Checks, launchSourceChecks(sources, sourceErr)...)
	out.Checks = append(out.Checks, s.launchThemeChecks(ctx, out.Site, connection, identity, bridgeOK, template, templateOwner, templateErr)...)
	out.Checks = append(out.Checks, launchStorageCheck(s.m.dir), launchBackupCheck(connection, out.CheckedAt))
	writeJSON(w, http.StatusOK, out)
}

func launchRuntimeCheck() seoLaunchCheck {
	check := launchCheck("runtime", seoLaunchReady, "process_serving", "", "shared_runtime")
	check.Version = BuildVersion
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, setting := range info.Settings {
			if setting.Key == "vcs.revision" && setting.Value != "" {
				check.Identity = setting.Value
			}
		}
	}
	return check
}

func launchDatabaseChecks(status db.SEOLaunchDatabaseStatus) []seoLaunchCheck {
	pg := launchCheck("postgres", seoLaunchReady, "postgres_reachable", "", "shared_runtime", "history")
	pg.Version = status.Version
	if status.Version == "" {
		pg = launchCheck("postgres", seoLaunchBlocked, "postgres_unavailable", "verify_postgres_service", "shared_runtime", "history")
	}
	check := func(key string, ledger db.SEOLaunchMigrationCheck) seoLaunchCheck {
		item := launchCheck(key, seoLaunchReady, "migration_checksums_match", "", "shared_runtime", "history")
		item.Version = ledger.Latest
		item.Identity = strconv.Itoa(ledger.Applied) + "/" + strconv.Itoa(ledger.Expected)
		switch {
		case !ledger.Available:
			item.Status, item.Reason, item.Remediation = seoLaunchBlocked, "migration_ledger_unavailable", "verify_migration_ledger"
		case !ledger.Matches:
			item.Status, item.Reason, item.Remediation = seoLaunchBlocked, "migration_ledger_mismatch", "verify_migration_ledger"
		}
		return item
	}
	return []seoLaunchCheck{pg, check("main_migrations", status.Main), check("seo_migrations", status.SEO)}
}

func launchPolicyChecks(active bool, content *db.SEOAutonomousPolicy, release *db.SEOReleasePolicy,
	owner bool, contentErr, releaseErr, ownerErr error) []seoLaunchCheck {
	editorial := launchCheck("content_policy", seoLaunchReady, "content_policy_enabled", "", "content")
	switch {
	case contentErr != nil:
		editorial.Status, editorial.Reason, editorial.Remediation = seoLaunchBlocked, "policy_unavailable", "review_site_policy"
	case !active:
		editorial.Status, editorial.Reason, editorial.Remediation = seoLaunchBlocked, "site_inactive", "review_site_policy"
	case content == nil || !content.Enabled:
		editorial.Status, editorial.Reason, editorial.Remediation = seoLaunchBlocked, "content_policy_disabled", "review_site_policy"
	default:
		editorial.Version = strconv.Itoa(content.Revision)
	}
	publish := launchCheck("release_policy", seoLaunchReady, "release_policy_enabled", "", "post_release", "recovery")
	switch {
	case releaseErr != nil || ownerErr != nil:
		publish.Status, publish.Reason, publish.Remediation = seoLaunchBlocked, "policy_unavailable", "review_site_policy"
	case !active:
		publish.Status, publish.Reason, publish.Remediation = seoLaunchBlocked, "site_inactive", "review_site_policy"
	case release == nil || !release.Enabled:
		publish.Status, publish.Reason, publish.Remediation = seoLaunchBlocked, "release_policy_disabled", "review_site_policy"
	case !owner:
		publish.Status, publish.Reason, publish.Remediation = seoLaunchBlocked, "policy_owner_changed", "rebind_policy_owner"
	default:
		publish.Version = strconv.Itoa(release.Revision)
	}
	return []seoLaunchCheck{editorial, publish}
}

func (s *Server) launchModelChecks(models db.SEOLaunchModelStatus, modelErr error, content *db.SEOAutonomousPolicy,
	release *db.SEOReleasePolicy, template *db.SEOTemplateDiscoveryPolicy) []seoLaunchCheck {
	imageEnabled := release != nil && release.Enabled && release.Images != nil && release.Images.MaxAssets > 0
	visualNeeded := imageEnabled || template != nil && template.Settings.Enabled && templateAutomationFlags(template).active
	var health map[int64]llmpool.State
	if s.llmHealth != nil {
		health = s.llmHealth.Snapshot()
	}
	var checks []seoLaunchCheck
	for _, role := range []string{db.SEOContentRole, db.SEOReviewerRole, db.SEORepairerRole, db.SEOFinalQARole, db.SEOImageGenRole, db.SEOVisualQARole} {
		index := slices.IndexFunc(models.Roles, func(binding db.SEOLaunchModelBinding) bool { return binding.Role == role })
		affects := "content"
		needed := true
		if role == db.SEOImageGenRole {
			affects, needed = "image_assets", imageEnabled
		} else if role == db.SEOVisualQARole {
			affects, needed = "visual_review", visualNeeded
		}
		check := launchCheck(role, seoLaunchReady, "model_candidates_configured", "", affects)
		switch {
		case !needed:
			check.Status, check.Reason = seoLaunchDisabled, "capability_disabled"
		case modelErr != nil || index < 0:
			check.Status, check.Reason, check.Remediation = seoLaunchBlocked, "model_status_unavailable", "verify_model_binding"
		case !models.Roles[index].Bound:
			check.Status, check.Reason, check.Remediation = seoLaunchBlocked, "model_binding_missing", "verify_model_binding"
		case len(models.Roles[index].Candidates) == 0:
			check.Status, check.Reason, check.Remediation = seoLaunchBlocked, "model_no_eligible_profile", "verify_model_binding"
		default:
			candidates := models.Roles[index].Candidates
			check.Identity = strconv.Itoa(len(candidates))
			if slices.IndexFunc(candidates, func(candidate db.SEOModelCandidate) bool { return !health[candidate.ProfileID].Open() }) == -1 {
				check.Status, check.Reason, check.Remediation = seoLaunchBlocked, "models_cooling_down", "verify_model_health"
			}
		}
		checks = append(checks, check)
	}
	independent := launchCheck("independent_models", seoLaunchReady, "models_independent", "", "content", "independent_qa")
	switch {
	case content == nil || !content.Enabled:
		independent.Status, independent.Reason = seoLaunchDisabled, "capability_disabled"
	case modelErr != nil:
		independent.Status, independent.Reason, independent.Remediation = seoLaunchBlocked, "model_status_unavailable", "verify_model_binding"
	case !models.TextIndependent:
		independent.Status, independent.Reason, independent.Remediation = seoLaunchBlocked, "models_not_independent", "bind_independent_models"
	}
	return append(checks, independent)
}

func (s *Server) launchBridgeCheck(ctx context.Context, connection db.SEOBridgeConnection, lookupErr error,
	policy *db.SEOReleasePolicy) (seoLaunchCheck, wordpress.ReleaseIdentity, bool) {
	check := launchCheck("bridge", seoLaunchBlocked, "bridge_connection_missing", "verify_bridge_connection", "post_release", "media_import", "template_deployment", "recovery")
	var release wordpress.ReleaseIdentity
	check.Identity = connection.Remote
	check.Version = connection.Profile.Identity.BridgeVersion
	if version := connection.Profile.Identity.WPVersion; version != "" {
		check.Capabilities = []string{"WordPress " + version}
	}
	switch {
	case lookupErr != nil && !errors.Is(lookupErr, db.ErrSEOTaskNotFound):
		check.Reason = "bridge_ledger_unavailable"
	case connection.ID == "":
	case connection.Status != "verified" || !connection.Version2:
		check.Reason = "bridge_connection_unverified"
	default:
		probe, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		_, id, err := s.releaseClient(probe, connection)
		switch {
		case errors.Is(err, wordpress.ErrIdentity):
			check.Reason = "bridge_identity_changed"
		case errors.Is(err, wordpress.ErrAuth), errors.Is(err, db.ErrSEOBridgeState):
			check.Reason = "bridge_credentials_unavailable"
		case err != nil:
			check.Reason = "bridge_probe_unavailable"
		default:
			release = id
			check.Capabilities = append(check.Capabilities, wordpress.PublishContract)
			for _, capability := range []string{id.Body, id.Media, id.Inventory, id.ManagedUpdate, id.TemplateDiscovery, id.TemplateBatchEvidence} {
				if capability != "" {
					check.Capabilities = append(check.Capabilities, capability)
				}
			}
			check.Status, check.Reason, check.Remediation = seoLaunchReady, "bridge_identity_verified", ""
			if policy != nil && policy.Enabled {
				for _, action := range policy.Actions {
					if !slices.Contains(id.Actions, action) {
						check.Status, check.Reason, check.Remediation = seoLaunchBlocked, "bridge_release_scope_missing", "verify_bridge_scope"
					}
				}
				if policy.Images != nil && policy.Images.MaxAssets > 0 && id.Media == "" {
					check.Status, check.Reason, check.Remediation = seoLaunchBlocked, "bridge_media_scope_missing", "verify_bridge_scope"
				}
			}
			return check, release, true
		}
	}
	return check, release, false
}

func launchPilotCheck(connection db.SEOBridgeConnection, id wordpress.ReleaseIdentity, live bool, now time.Time) seoLaunchCheck {
	check := launchCheck("pilot", seoLaunchBlocked, "pilot_missing_or_expired", "complete_wrt30_pilot", "post_release", "template_deployment", "recovery")
	if p := currentWPReleasePilot(); p.Site != "" {
		switch {
		case !p.matches(connection) || !now.Before(p.Expires):
			check.Reason = "pilot_scope_changed"
		case !live:
			check.Reason = "pilot_bridge_not_verified"
		case p.Capability != id.Revision:
			check.Reason = "pilot_capability_changed"
		default:
			check.Status, check.Reason, check.Remediation = seoLaunchReady, "pilot_verified", ""
			check.NextAt = &p.Expires
		}
	}
	return check
}

func launchSEOAdapterCheck(policy *db.SEOReleasePolicy, bridge wordpress.ReleaseIdentity, live bool) seoLaunchCheck {
	check := launchCheck("seo_adapter", seoLaunchDisabled, "capability_disabled", "", "seo_fields")
	if policy == nil || !policy.Enabled || policy.SEOAdapter == "" {
		return check
	}
	check.Status, check.Reason, check.Remediation = seoLaunchBlocked, "seo_adapter_unavailable", "verify_seo_adapter"
	if !live {
		return check
	}
	check.Version = bridge.SEOContract
	check.Capabilities = bridge.SEOFields
	check.Identity = bridge.SEOOutputOwner
	if !bridge.SupportsSEO(policy.SEOAdapter, policy.SEOAdapterVersion) {
		check.Reason = "seo_adapter_capability_changed"
		switch bridge.SEOReason {
		case "seo_plugin_conflict", "title_renderer_unsupported", "disabled_by_config", "metadata_configuration_unsupported":
			check.Reason = bridge.SEOReason
		}
		return check
	}
	check.Status, check.Reason, check.Remediation = seoLaunchReady, "seo_adapter_verified", ""
	return check
}

func launchSourceChecks(sources []db.SEOSearchSource, sourceErr error) []seoLaunchCheck {
	var out []seoLaunchCheck
	for _, name := range []string{"gsc", "market", "pages"} {
		item := launchCheck("source_"+name, seoLaunchAttention, "source_status_unavailable", "review_search_sync", "search_evidence")
		at := slices.IndexFunc(sources, func(source db.SEOSearchSource) bool { return source.Source == name })
		if sourceErr == nil && at >= 0 {
			source := sources[at]
			item.ObservedAt, item.NextAt = source.LastSuccess, source.NextAt
			if name == "gsc" {
				var coverage []searchsync.GSCDay
				if json.Unmarshal(source.Coverage, &coverage) == nil {
					dates := map[string]bool{}
					for _, day := range coverage {
						if _, err := time.Parse(time.DateOnly, day.Day); err == nil && (day.State == "final" || day.State == "empty") {
							dates[day.Day] = true
							if item.WindowStart == "" || day.Day < item.WindowStart {
								item.WindowStart = day.Day
							}
							if day.Day > item.WindowEnd {
								item.WindowEnd = day.Day
							}
						}
					}
					item.WindowDays = len(dates)
				}
			}
			switch source.Status {
			case "unconfigured", "disabled":
				item.Status, item.Reason = seoLaunchDisabled, "source_"+source.Status
			case "ready", "empty":
				item.Status, item.Reason, item.Remediation = seoLaunchReady, "source_"+source.Status, ""
			default:
				item.Reason = "source_" + source.Status
			}
			for _, part := range source.Items {
				if part.Status != "ready" && part.Status != "empty" {
					item.Status, item.Reason, item.Remediation = seoLaunchAttention, "source_partial", "review_search_sync"
				}
				item.Capabilities = append(item.Capabilities, part.Kind+":"+part.Status)
			}
		}
		out = append(out, item)
	}
	return out
}

func launchStorageCheck(path string) seoLaunchCheck {
	check := launchCheck("storage", seoLaunchBlocked, "storage_unavailable", "verify_storage_mounts", "evidence", "image_assets", "recovery")
	if path == "" {
		return check
	}
	dir, err := os.Open(path)
	if err != nil {
		return check
	}
	defer dir.Close()
	if info, err := dir.Stat(); err == nil && info.IsDir() {
		check.Status, check.Reason, check.Remediation = seoLaunchReady, "storage_readable", ""
	}
	return check
}
