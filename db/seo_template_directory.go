package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Autumn-27/artex/internal/wordpress"
	"github.com/Autumn-27/artex/internal/wordpress/templateproof"
	"github.com/Autumn-27/artex/internal/wordpress/themeartifact"
)

const seoTemplateClassicAdapter = "classic_theme"

type SEOTemplateDirectorySettings struct {
	Adapters              []string `json:"adapters"`
	ObjectTypes           []string `json:"object_types"`
	Themes                []string `json:"themes"`
	Capabilities          []string `json:"capabilities"`
	AutoImplement         bool     `json:"auto_implement"`
	AutoPublish           bool     `json:"auto_publish"`
	ReviewHours           int      `json:"review_hours"`
	MaxPerHour            int      `json:"max_per_hour"`
	FailureBackoffMinutes int      `json:"failure_backoff_minutes"`
	MaxRepairs            int      `json:"max_repairs"`
	MaxImpactRoutes       int      `json:"max_impact_routes,omitempty"`
	BatchWindowMinutes    int      `json:"batch_window_minutes,omitempty"`
}

var seoTemplateDirectoryKinds = map[string][2]string{
	"classic_php":      {seoTemplateClassicAdapter, "php"},
	"classic_css":      {seoTemplateClassicAdapter, "css"},
	"wp_template":      {wordpress.TemplateBlockAdapter, "block_markup"},
	"wp_template_part": {wordpress.TemplateBlockAdapter, "block_markup"},
	"elementor_post":   {wordpress.TemplateElementorAdapter, "elementor_slots"},
	"elementor_page":   {wordpress.TemplateElementorAdapter, "elementor_slots"},
}

func (s SEOTemplateDirectorySettings) impactRouteLimit() int {
	if s.MaxImpactRoutes == 0 {
		return templateproof.MaxRoutes
	}
	return s.MaxImpactRoutes
}

func (s SEOTemplateDirectorySettings) valid() bool {
	validList := func(values []string, allowed func(string) bool, limit int) bool {
		if len(values) == 0 || len(values) > limit {
			return false
		}
		for i, value := range values {
			if !allowed(value) || slices.Contains(values[:i], value) {
				return false
			}
		}
		return true
	}
	return (!s.AutoPublish || s.AutoImplement) &&
		s.ReviewHours >= 1 && s.ReviewHours <= 720 &&
		s.MaxPerHour >= 1 && s.MaxPerHour <= 12 &&
		s.FailureBackoffMinutes >= 1 && s.FailureBackoffMinutes <= 1440 &&
		s.MaxRepairs >= 0 && s.MaxRepairs <= 2 &&
		s.MaxImpactRoutes >= 0 && s.MaxImpactRoutes <= templateproof.MaxCapacityRoutes &&
		(s.BatchWindowMinutes == 0 || s.BatchWindowMinutes >= 20 && s.BatchWindowMinutes <= 180) &&
		(s.impactRouteLimit() <= templateproof.MaxRoutes || s.BatchWindowMinutes >= 60) &&
		validList(s.Themes, seoClassicThemeSlug.MatchString, 8) &&
		validList(s.Adapters, func(v string) bool {
			return v == seoTemplateClassicAdapter || v == wordpress.TemplateBlockAdapter || v == wordpress.TemplateElementorAdapter
		}, 3) &&
		validList(s.Capabilities, func(v string) bool {
			return slices.Contains([]string{"php", "css", "block_markup", "elementor_slots"}, v)
		}, 4) &&
		validList(s.ObjectTypes, func(v string) bool {
			rule, ok := seoTemplateDirectoryKinds[v]
			return ok && slices.Contains(s.Adapters, rule[0]) && slices.Contains(s.Capabilities, rule[1])
		}, 6)
}

func (s SEOTemplateDirectorySettings) allows(theme, adapter, kind string) bool {
	rule, ok := seoTemplateDirectoryKinds[kind]
	return ok && rule[0] == adapter && slices.Contains(s.Themes, theme) &&
		slices.Contains(s.Adapters, adapter) && slices.Contains(s.ObjectTypes, kind) && slices.Contains(s.Capabilities, rule[1])
}

type SEOTemplateDirectoryOperation struct {
	ObjectKey  string                    `json:"object_key"`
	NativeID   string                    `json:"native_id"`
	Adapter    string                    `json:"adapter"`
	Kind       string                    `json:"kind"`
	Theme      string                    `json:"stylesheet"`
	Version    string                    `json:"source_version"`
	Priority   int                       `json:"priority"`
	Basis      string                    `json:"basis"`
	State      string                    `json:"state"`
	Reason     string                    `json:"reason,omitempty"`
	NextAt     *time.Time                `json:"next_at,omitempty"`
	NextAction string                    `json:"next_action,omitempty"`
	LastTaskID string                    `json:"last_task_id,omitempty"`
	LastResult string                    `json:"last_result,omitempty"`
	Impact     SEOTemplateImpactManifest `json:"impact"`
}

type seoTemplateDirectoryCandidate struct {
	SEOTemplateDirectoryOperation
	BasisHash  string
	ValidUntil time.Time
}

type seoTemplateDirectoryObservation struct {
	path, id, latest, failure string
	evidence                  *wordpress.TemplateEvidence
	expires                   time.Time
	nextAt                    time.Time
	outside, verified         bool
}

type seoTemplateDirectoryQuery interface {
	seoReadRow
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func seoTemplateDirectoryConnection(ctx context.Context, q seoReadRow, site string) (SEOBridgeConnection, error) {
	c := SEOBridgeConnection{Site: site}
	err := q.QueryRowContext(ctx, `SELECT c.id,c.revision,c.remote_identity FROM seo.cms_connections c
JOIN seo.sites s ON s.id=c.site_id AND s.status='active'
WHERE c.site_id=$1 AND c.is_current AND c.status='verified' AND c.bridge_v2 AND c.canonical_origin=s.origin`, site).
		Scan(&c.ID, &c.Revision, &c.Remote)
	return c, err
}

func readSEOTemplateDirectoryScope(ctx context.Context, q seoTemplateDirectoryQuery, c SEOBridgeConnection, p *SEOTemplateDiscoveryPolicy,
	now time.Time) ([]seoTemplateDirectoryObservation, string, bool, time.Time, error) {
	// Older confirmed routes outside the current scope are useful evidence of
	// impact, but they can never grant authority for the new operation.
	rows, err := q.QueryContext(ctx, `WITH scope AS (
 SELECT routes.route FROM seo.cms_connections c
 JOIN seo.template_discovery_policies p ON (p.site_id,p.revision)=(c.site_id,$4)
 CROSS JOIN LATERAL (`+seoTemplateRoutes+`) routes WHERE (c.site_id,c.id)=($1,$2)
), routes AS (
 SELECT route,false AS outside FROM scope
 UNION ALL
 SELECT st.route,true FROM seo.template_route_states st
 WHERE (st.site_id,st.connection_id,st.connection_revision)=($1,$2,$3)
 AND st.latest_confirmed_version IS NOT NULL AND NOT EXISTS(SELECT 1 FROM scope WHERE scope.route=st.route)
)
SELECT route.route,route.outside,COALESCE(version.id::text,''),COALESCE(st.latest_version::text,''),COALESCE(tail.reason,''),
 version.observed_at,st.next_at,version.record
FROM routes route
LEFT JOIN seo.template_route_states st ON (st.site_id,st.connection_id,st.connection_revision,st.route)=($1,$2,$3,route.route)
AND (route.outside OR st.policy_revision=$4)
LEFT JOIN seo.template_source_versions version ON (version.site_id,version.id)=(st.site_id,st.latest_confirmed_version)
LEFT JOIN seo.template_source_versions tail ON (tail.site_id,tail.id)=(st.site_id,st.latest_version)
ORDER BY route.route`, c.Site, c.ID, c.Revision, p.Revision)
	if err != nil {
		return nil, "", false, time.Time{}, err
	}
	defer rows.Close()
	var observations []seoTemplateDirectoryObservation
	var versionParts [][3]string
	for rows.Next() {
		var item seoTemplateDirectoryObservation
		var archived, revisit sql.NullTime
		var raw []byte
		if err := rows.Scan(&item.path, &item.outside, &item.id, &item.latest, &item.failure, &archived, &revisit, &raw); err != nil {
			return nil, "", false, time.Time{}, err
		}
		item.expires = archived.Time.Add(time.Duration(p.Settings.IntervalHours) * time.Hour)
		item.nextAt = revisit.Time
		var observation SEOTemplateObservation
		if item.id != "" && json.Unmarshal(raw, &observation) == nil && observation.Status == "resolved" &&
			observation.Evidence != nil && observation.Evidence.Path == item.path {
			item.evidence = observation.Evidence
			item.verified = item.id == item.latest && item.expires.After(now)
		}
		if !item.outside {
			versionParts = append(versionParts, [3]string{item.path, item.id, item.latest})
		}
		observations = append(observations, item)
	}
	if err := rows.Err(); err != nil {
		return nil, "", false, time.Time{}, err
	}
	rows.Close()

	inventoryCurrent := !p.Settings.IncludeAssets
	var inventoryExpiry time.Time
	if p.Settings.IncludeAssets {
		var cycle int64
		var completed time.Time
		err = q.QueryRowContext(ctx, `SELECT cycle,last_completed_at FROM seo.page_catalog_cycles
WHERE (site_id,connection_id,connection_revision)=($1,$2,$3)
AND last_completed_at IS NOT NULL AND last_full_at IS NOT NULL AND cursor IS NULL AND failure='' AND watermark<>''`, c.Site, c.ID, c.Revision).
			Scan(&cycle, &completed)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, "", false, time.Time{}, err
		}
		if err == nil {
			inventoryExpiry = completed.Add(time.Duration(p.Settings.IntervalHours) * time.Hour)
			inventoryCurrent = inventoryExpiry.After(now)
			versionParts = append(versionParts, [3]string{"inventory", strconv.FormatInt(cycle, 10), completed.UTC().Format(time.RFC3339Nano)})
		}
	}
	return observations, wordpress.Digest(versionParts), inventoryCurrent, inventoryExpiry, nil
}

func currentSEOTemplateDirectory(ctx context.Context, q seoTemplateDirectoryQuery, c SEOBridgeConnection,
	p *SEOTemplateDiscoveryPolicy, filter string) ([]seoTemplateDirectoryCandidate, error) {
	now := time.Now()
	observations, directoryVersion, inventoryCurrent, inventoryExpiry, err := readSEOTemplateDirectoryScope(ctx, q, c, p, now)
	if err != nil {
		return nil, err
	}
	settings := p.Settings.Directory
	all := map[string]*seoTemplateDirectoryCandidate{}
	var unknown []SEOTemplateImpactUnresolved
	for _, observation := range observations {
		if !observation.outside && !observation.verified {
			reason := "template_route_evidence_missing"
			if observation.failure != "" {
				reason = observation.failure
			} else if observation.id != "" {
				reason = "template_route_evidence_stale"
			}
			unknown = append(unknown, SEOTemplateImpactUnresolved{Path: observation.path, Reason: reason})
		}
		if observation.evidence == nil {
			continue
		}
		e := observation.evidence
		sources := append([]wordpress.TemplateSource{e.Source}, e.Parts...)
		dependencies := make([]SEOTemplateImpactDependency, 0, len(sources))
		for _, source := range sources {
			if source.ID != "" && wordpress.ValidHash(source.Revision) {
				dependencies = append(dependencies, SEOTemplateImpactDependency{ID: source.ID, Kind: source.Kind, Version: source.Revision})
			}
		}
		slices.SortFunc(dependencies, compareSEOImpactDependencies)
		dependencies = slices.Compact(dependencies)
		seen := map[string]bool{}
		add := func(adapter, kind, native, version, relationship string) {
			if !settings.allows(e.Theme, adapter, kind) || native == "" || !wordpress.ValidHash(version) {
				return
			}
			key := wordpress.Digest([]string{c.Site, c.ID, c.Remote, e.Theme, adapter, kind, native})
			if filter != "" && key != filter || seen[key] {
				return
			}
			seen[key] = true
			op := all[key]
			if op == nil {
				op = &seoTemplateDirectoryCandidate{SEOTemplateDirectoryOperation: SEOTemplateDirectoryOperation{
					ObjectKey: key, NativeID: native, Adapter: adapter, Kind: kind, Theme: e.Theme, Version: version,
					State: "ready", Impact: SEOTemplateImpactManifest{Site: c.Site, Connection: c.ID, ConnectionRevision: c.Revision,
						Installation: c.Remote, Theme: e.Theme, ThemeVersion: e.ThemeVersion, PolicyRevision: p.Revision, Adapter: adapter,
						Kind: kind, ObjectKey: key, NativeID: native, SourceVersion: version, DirectoryVersion: directoryVersion,
						Routes: []SEOTemplateImpactRoute{}, Unresolved: []SEOTemplateImpactUnresolved{}},
				}}
				all[key] = op
			}
			op.ValidUntil = earlierSEOTemplateDirectoryTime(op.ValidUntil, observation.expires)
			if !observation.outside && !observation.nextAt.IsZero() {
				op.ValidUntil = earlierSEOTemplateDirectoryTime(op.ValidUntil, observation.nextAt)
				if !observation.nextAt.After(now) {
					op.Impact.Unresolved = append(op.Impact.Unresolved, SEOTemplateImpactUnresolved{
						Path: observation.path, Reason: "template_affected_route_needs_recapture",
					})
				}
			}
			if version != op.Version || e.ThemeVersion != op.Impact.ThemeVersion {
				op.Impact.Unresolved = append(op.Impact.Unresolved, SEOTemplateImpactUnresolved{Path: observation.path, Reason: "template_object_version_inconsistent"})
			}
			if observation.outside {
				op.Impact.Unresolved = append(op.Impact.Unresolved, SEOTemplateImpactUnresolved{Path: observation.path, Reason: "template_affected_route_outside_scope"})
			}
			if e.Builder != nil && adapter != wordpress.TemplateElementorAdapter {
				op.Impact.Unresolved = append(op.Impact.Unresolved, SEOTemplateImpactUnresolved{Path: observation.path, Reason: "template_builder_overlap_requires_adapter"})
			}
			op.Impact.Routes = append(op.Impact.Routes, SEOTemplateImpactRoute{Path: observation.path, Context: e.Context,
				Observation: observation.id, Relationship: relationship, Dependencies: dependencies})
		}
		if e.Builder != nil {
			if e.Builder.Type == "elementor" && e.Builder.Status == "discovered" && e.ObjectID > 0 &&
				(e.ObjectType == "post" || e.ObjectType == "page") && e.Builder.DocumentType == "wp-"+e.ObjectType {
				add(wordpress.TemplateElementorAdapter, "elementor_"+e.ObjectType, strconv.FormatInt(e.ObjectID, 10), e.Builder.Hash, "builder_document")
			}
		}
		for _, source := range sources {
			switch source.Adapter {
			case seoTemplateClassicAdapter:
				if source.Theme == e.Theme && e.ParentTheme == e.Theme && source.Origin == "theme_file" {
					_, err := themeartifact.Manifest([]themeartifact.File{{Path: source.RelativePath, Hash: source.Hash}})
					if err == nil && (source.Kind == "classic_php" && strings.HasSuffix(source.RelativePath, ".php") ||
						source.Kind == "classic_css" && strings.HasSuffix(source.RelativePath, ".css")) {
						add(source.Adapter, source.Kind, source.RelativePath, source.Revision, source.Role)
					}
				}
			case wordpress.TemplateBlockAdapter:
				if source.Theme == e.Theme && strings.HasPrefix(source.BlockID, e.Theme+"//") && len(source.BlockID) <= 160 &&
					(source.Origin == "database" && source.PostID > 0 || source.Origin == "theme_file" && source.PostID == 0) &&
					wordpress.ValidHash(source.EffectiveHash) {
					add(source.Adapter, source.Kind, source.BlockID, source.Revision, source.Role)
				}
			}
		}
	}

	out := make([]seoTemplateDirectoryCandidate, 0, len(all))
	for _, op := range all {
		// An ordinary Elementor document is bound to one canonical native object.
		// A failed probe elsewhere can conceal a shared theme dependency, so the
		// separate theme adapters require the complete authorized route scope.
		for _, pending := range unknown {
			if op.Adapter != wordpress.TemplateElementorAdapter ||
				slices.ContainsFunc(op.Impact.Routes, func(r SEOTemplateImpactRoute) bool { return r.Path == pending.Path }) {
				op.Impact.Unresolved = append(op.Impact.Unresolved, pending)
			}
		}
		if !inventoryCurrent {
			op.Impact.Unresolved = append(op.Impact.Unresolved, SEOTemplateImpactUnresolved{Path: "/", Reason: "template_inventory_incomplete"})
		}
		if p.Settings.IncludeAssets {
			op.ValidUntil = earlierSEOTemplateDirectoryTime(op.ValidUntil, inventoryExpiry)
		}
		if op.Adapter != wordpress.TemplateElementorAdapter {
			for _, observation := range observations {
				if !observation.outside {
					op.ValidUntil = earlierSEOTemplateDirectoryTime(op.ValidUntil, observation.expires)
				}
			}
		}
		slices.SortFunc(op.Impact.Unresolved, func(a, b SEOTemplateImpactUnresolved) int {
			if v := strings.Compare(a.Path, b.Path); v != 0 {
				return v
			}
			return strings.Compare(a.Reason, b.Reason)
		})
		op.Impact.Unresolved = slices.Compact(op.Impact.Unresolved)
		op.Impact.Coverage = "complete"
		if len(op.Impact.Unresolved) > 0 {
			op.State, op.Reason, op.Impact.Coverage = "waiting_evidence", op.Impact.Unresolved[0].Reason, "partial"
		} else if len(op.Impact.Routes) > settings.impactRouteLimit() {
			op.State, op.Reason = "waiting_impact_limit", "template_impact_exceeds_validation_capacity"
		} else if slices.ContainsFunc(op.Impact.Routes, func(route SEOTemplateImpactRoute) bool {
			return !validSEOPaths([]string{route.Path})
		}) {
			op.State, op.Reason = "waiting_impact_limit", "template_route_exceeds_validation_contract"
		}
		if op.Adapter == wordpress.TemplateElementorAdapter && len(op.Impact.Routes) != 1 {
			// The supported native Elementor contract is one canonical document route.
			op.State, op.Reason = "waiting_evidence", "template_elementor_canonical_route_unresolved"
		}
		op.Impact.Seal()
		if !op.Impact.Valid() {
			continue
		}
		semantic := op.Impact
		semantic.DirectoryVersion, semantic.Digest = "", ""
		semantic.Routes = slices.Clone(semantic.Routes)
		for i := range semantic.Routes {
			semantic.Routes[i].Observation = ""
		}
		op.BasisHash = wordpress.Digest(semantic)
		op.Priority = min(len(op.Impact.Routes), seoMaxTaskPaths)
		op.Basis = "directory_first_review"
		out = append(out, *op)
	}
	slices.SortFunc(out, func(a, b seoTemplateDirectoryCandidate) int { return strings.Compare(a.ObjectKey, b.ObjectKey) })
	return out, nil
}

func earlierSEOTemplateDirectoryTime(a, b time.Time) time.Time {
	if a.IsZero() || !b.IsZero() && b.Before(a) {
		return b
	}
	return a
}

func (x *SEOBridgeTx) refreshSEOTemplateDirectory(c SEOBridgeConnection, p *SEOTemplateDiscoveryPolicy) error {
	current, err := currentSEOTemplateDirectory(x.ctx, x.q, c, p, "")
	if err != nil {
		return err
	}
	keys := make([]string, 0, len(current))
	for _, op := range current {
		keys = append(keys, op.ObjectKey)
		raw, err := json.Marshal(op.SEOTemplateDirectoryOperation)
		if err != nil {
			return err
		}
		if _, err = x.q.ExecContext(x.ctx, `INSERT INTO seo.template_directory_objects AS old
(site_id,connection_id,connection_revision,policy_revision,object_key,record,basis_hash,state,valid_until)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)
ON CONFLICT(site_id,connection_id,connection_revision,policy_revision,object_key) DO UPDATE
SET record=EXCLUDED.record,basis_hash=EXCLUDED.basis_hash,state=EXCLUDED.state,valid_until=EXCLUDED.valid_until,
retry_at=CASE WHEN old.basis_hash=EXCLUDED.basis_hash THEN old.retry_at END,
retry_reason=CASE WHEN old.basis_hash=EXCLUDED.basis_hash THEN old.retry_reason ELSE '' END`,
			c.Site, c.ID, c.Revision, p.Revision, op.ObjectKey, raw, op.BasisHash, op.State, op.ValidUntil); err != nil {
			return err
		}
	}
	_, err = x.q.ExecContext(x.ctx, `UPDATE seo.template_directory_objects SET state='out_of_scope'
WHERE (site_id,connection_id,connection_revision,policy_revision)=($1,$2,$3,$4)
AND NOT(object_key=ANY($5::text[])) AND state<>'out_of_scope'`, c.Site, c.ID, c.Revision, p.Revision, keys)
	return err
}

func (op SEOTemplateDirectoryOperation) implementation(s *SEOTemplateDirectorySettings) (SEOTemplateImplementationSettings, error) {
	out := SEOTemplateImplementationSettings{Theme: op.Theme, MaxRepairs: s.MaxRepairs, AutoPublish: s.AutoPublish,
		MaxImpactRoutes: s.MaxImpactRoutes, BatchWindowMinutes: s.BatchWindowMinutes}
	for _, route := range op.Impact.Routes {
		out.Routes = append(out.Routes, route.Path)
	}
	switch op.Adapter {
	case seoTemplateClassicAdapter:
		out.Files = []string{op.NativeID}
	case wordpress.TemplateBlockAdapter:
		out.BlockID = op.NativeID
		out.Files = []string{"template.html"}
	case wordpress.TemplateElementorAdapter:
		out.ElementorID, _ = strconv.ParseInt(op.NativeID, 10, 64)
		out.Files = []string{"document.json"}
	default:
		return out, ErrSEOReleaseAuthority
	}
	if !out.validWithLimit(out.Routes, s.impactRouteLimit()) || !op.Impact.Valid() || op.Impact.Coverage != "complete" || len(op.Impact.Unresolved) != 0 {
		return out, ErrSEOReleaseAuthority
	}
	return out, nil
}
