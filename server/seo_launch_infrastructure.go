package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"slices"
	"time"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/wordpress"
	"github.com/Autumn-27/artex/internal/wordpress/themeartifact"
)

type seoTemplateLaunchFlags struct {
	active, publishes, classic bool
	themes, native             []string
}

func templateAutomationFlags(policy *db.SEOTemplateDiscoveryPolicy) (out seoTemplateLaunchFlags) {
	if policy == nil || !policy.Settings.Enabled {
		return out
	}
	if directory := policy.Settings.Directory; directory != nil && directory.AutoImplement {
		out.active, out.publishes = true, directory.AutoPublish
		out.themes = directory.Themes
		for _, adapter := range directory.Adapters {
			if adapter == "classic_theme" {
				out.classic = true
			} else {
				out.native = append(out.native, adapter)
			}
		}
		return out
	}
	if fixed := policy.Settings.Implementation; fixed != nil {
		out.active, out.publishes = true, fixed.AutoPublish
		out.themes = []string{fixed.Theme}
		switch {
		case fixed.BlockID != "":
			out.native = []string{wordpress.TemplateBlockAdapter}
		case fixed.ElementorID != 0:
			out.native = []string{wordpress.TemplateElementorAdapter}
		default:
			out.classic = true
		}
	}
	return out
}

func (s *Server) launchThemeChecks(ctx context.Context, site string, connection db.SEOBridgeConnection, identity wordpress.ReleaseIdentity, live bool,
	policy *db.SEOTemplateDiscoveryPolicy, owner bool, policyErr error) []seoLaunchCheck {
	check := func(key string, affected string) seoLaunchCheck {
		return launchCheck(key, seoLaunchDisabled, "capability_disabled", "", affected, "template_deployment")
	}
	template := check("template_authority", "template_discovery")
	runner := check("template_runner", "template_preview")
	worker := check("theme_worker", "theme_worker")
	mirror := check("theme_mirror", "theme_source")
	if policyErr != nil {
		template.Status, template.Reason, template.Remediation = seoLaunchBlocked, "policy_unavailable", "verify_template_policy"
		return []seoLaunchCheck{template, runner, worker, mirror}
	}
	if policy != nil && policy.Settings.Enabled {
		template.Status, template.Reason, template.Remediation = seoLaunchReady, "template_discovery_configured", ""
		switch {
		case !owner:
			template.Status, template.Reason, template.Remediation = seoLaunchBlocked, "policy_owner_changed", "rebind_policy_owner"
		case !live:
			template.Status, template.Reason, template.Remediation = seoLaunchBlocked, "template_bridge_unverified", "verify_bridge_connection"
		case identity.TemplateDiscovery == "":
			template.Status, template.Reason, template.Remediation = seoLaunchBlocked, "template_discovery_unsupported", "verify_bridge_scope"
		}
	}
	flags := templateAutomationFlags(policy)
	if !flags.active {
		return []seoLaunchCheck{template, runner, worker, mirror}
	}
	if template.Status == seoLaunchReady && flags.publishes {
		for _, adapter := range flags.native {
			if !slices.Contains(identity.TemplateAdapters, adapter) {
				template.Status, template.Reason, template.Remediation = seoLaunchBlocked, "template_adapter_unavailable", "verify_bridge_scope"
			}
		}
	}
	config := seoMountedThemes()[site]
	runner.Status, runner.Reason, runner.Remediation = seoLaunchBlocked, "template_runner_unavailable", "configure_template_runner"
	if info, err := os.Stat(config.Preview); err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0111 != 0 {
		runner.Status, runner.Reason, runner.Remediation = seoLaunchReady, "template_runner_executable_present", ""
	}
	if flags.classic {
		mirror.Status, mirror.Reason, mirror.Remediation = seoLaunchBlocked, "theme_mirror_unavailable", "restore_theme_mirror"
		worker, mirror = launchClassicInfrastructure(ctx, config, policy, flags, connection, worker, mirror)
	}
	return []seoLaunchCheck{template, runner, worker, mirror}
}

func launchClassicInfrastructure(ctx context.Context, config seoMountedTheme, policy *db.SEOTemplateDiscoveryPolicy,
	flags seoTemplateLaunchFlags, connection db.SEOBridgeConnection, worker, mirror seoLaunchCheck) (seoLaunchCheck, seoLaunchCheck) {
	var current string
	store := themeartifact.Store{Root: config.Root}
	checkMirror := func() {
		if generation, err := store.InspectPreviewSource(current); err == nil {
			mirror.Status, mirror.Reason, mirror.Remediation = seoLaunchReady, "theme_mirror_version_verified", ""
			mirror.Identity = generation
		}
	}
	if !flags.publishes && len(config.RemoteWorkers) == 0 {
		checkMirror()
		return worker, mirror
	}
	worker.Status, worker.Reason, worker.Remediation = seoLaunchBlocked, "theme_worker_unavailable", "verify_theme_worker"
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	if len(config.RemoteWorkers) == 0 {
		checkMirror()
		if _, err := seoThemeWorkerKey(config.KeyFile); err != nil {
			worker.Reason = "theme_worker_configuration_missing"
			return worker, mirror
		}
		var dial net.Dialer
		socket, err := dial.DialContext(ctx, "unix", config.Socket)
		if err != nil {
			worker.Reason = "theme_worker_socket_unavailable"
			return worker, mirror
		}
		_ = socket.Close()
		worker.Status, worker.Reason, worker.Remediation = seoLaunchReady, "theme_worker_socket_reachable", ""
		worker.Version = themeartifact.ControlContract
		return worker, mirror
	}
	if len(flags.themes) != 1 {
		worker.Reason = "theme_worker_theme_scope_ambiguous"
		return worker, mirror
	}
	mirror.Reason = "theme_worker_generation_unconfirmed"
	for _, scope := range config.remoteScopes() {
		if connection.Status != "verified" || connection.Remote != scope.Installation {
			worker.Reason = "theme_worker_installation_changed"
			return worker, mirror
		}
		client, _, err := newSEOThemeWorker(config, themeartifact.Policy{Site: policy.Site, Theme: flags.themes[0], Revision: policy.Revision}, scope)
		if err != nil {
			worker.Reason = "theme_worker_configuration_missing"
			return worker, mirror
		}
		info, err := client.Info(ctx)
		if err != nil {
			if errors.Is(err, themeartifact.ErrIdentity) {
				worker.Reason = "theme_worker_identity_changed"
			}
			return worker, mirror
		}
		if current != "" && info.CurrentVersion != current {
			worker.Reason = "theme_worker_generation_conflict"
			return worker, mirror
		}
		worker.Version = info.Contract
		worker.Capabilities = append(worker.Capabilities, scope.Worker)
		current = info.CurrentVersion
	}
	worker.Status, worker.Reason, worker.Remediation = seoLaunchReady, "theme_worker_identity_verified", ""
	worker.Identity = current
	mirror.Reason = "theme_mirror_version_missing"
	checkMirror()
	return worker, mirror
}

const seoBackupEvidenceLifetime = 7 * 24 * time.Hour

var seoBackupRecoveryChecks = []string{
	"postgres_migrations", "credential_decryption", "site_policy",
	"evidence_media", "theme_worker_state", "wordpress_reconciliation",
}

type seoBackupEvidence struct {
	Site       string    `json:"site_id"`
	Remote     string    `json:"remote_site_identity"`
	BackupAt   time.Time `json:"backup_at"`
	RestoredAt time.Time `json:"restored_at"`
	Evidence   string    `json:"evidence_sha256"`
	Checks     []string  `json:"checks"`
}

func launchBackupCheck(connection db.SEOBridgeConnection, now time.Time) seoLaunchCheck {
	check := launchCheck("backup", seoLaunchBlocked, "backup_evidence_missing", "rehearse_isolated_restore", "history", "recovery")
	path := os.Getenv("ARTEX_SEO_BACKUP_REHEARSAL_FILE")
	if path == "" {
		return check
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > 8192 {
		check.Reason = "backup_evidence_unreadable"
		return check
	}
	f, err := os.Open(path)
	if err != nil {
		check.Reason = "backup_evidence_unreadable"
		return check
	}
	defer f.Close()
	evidence, valid := decodeSEOBackupEvidence(f, now)
	switch {
	case !valid:
		check.Reason = "backup_evidence_invalid"
	case connection.Site == "" || connection.Status != "verified" || evidence.Site != connection.Site || evidence.Remote != connection.Remote:
		check.Reason = "backup_evidence_scope_changed"
	case now.Sub(evidence.BackupAt) > seoBackupEvidenceLifetime:
		check.Reason = "backup_evidence_expired"
	default:
		check.Status, check.Reason, check.Remediation = seoLaunchReady, "backup_rehearsal_recorded", ""
		check.ObservedAt = &evidence.RestoredAt
		next := evidence.BackupAt.Add(seoBackupEvidenceLifetime)
		check.NextAt = &next
	}
	return check
}

func decodeSEOBackupEvidence(reader io.Reader, now time.Time) (seoBackupEvidence, bool) {
	var out seoBackupEvidence
	decoder := json.NewDecoder(io.LimitReader(reader, 8193))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&out) != nil || decoder.Decode(new(json.RawMessage)) != io.EOF ||
		out.Site == "" || !wordpress.ValidID(out.Remote) || !wordpress.ValidHash(out.Evidence) ||
		out.BackupAt.IsZero() || out.RestoredAt.Before(out.BackupAt) || out.RestoredAt.After(now) ||
		len(out.Checks) != len(seoBackupRecoveryChecks) {
		return out, false
	}
	for _, check := range seoBackupRecoveryChecks {
		if !slices.Contains(out.Checks, check) {
			return out, false
		}
	}
	return out, true
}
