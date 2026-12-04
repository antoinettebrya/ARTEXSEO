package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Autumn-27/artex/internal/wordpress"
	"github.com/google/uuid"
)

type SEOReleaseMonitorSchedule struct {
	Site      string `json:"site_id"`
	Operation string `json:"operation_id"`
	Hours     int    `json:"hours_after"`
	Path      string `json:"path"`
	Revision  int    `json:"observation_revision,omitempty"`
	Replan    bool   `json:"-"`
}

var ErrSEOReleaseMonitorNotDue = errors.New("release_monitor_not_due")

type SEOReleaseMonitor struct {
	SEOReleaseMonitorSchedule
	IndexStatus string                     `json:"index_status"`
	Status      string                     `json:"status"`
	At          time.Time                  `json:"observed_at"`
	Public      *wordpress.PublicPage      `json:"public_page,omitempty"`
	WordPress   *SEOReleaseObservation     `json:"wordpress,omitempty"`
	Sources     map[string]json.RawMessage `json:"sources,omitempty"`
	ReplanReady bool                       `json:"replan_ready"`
	DataStatus  string                     `json:"search_data_status,omitempty"`
}

func (x *SEOBridgeTx) ScheduleReleaseMonitoring(op *SEOReleaseExecution) error {
	g := op.Command.Grant
	if g.Action == wordpress.StageDraft {
		return nil
	}
	var raw []byte
	err := x.q.QueryRowContext(x.ctx, `SELECT settings FROM seo.release_policy_versions
WHERE (site_id,id,revision)=($1,$2,$3)`, g.Site, g.Policy, g.PolicyRevision).Scan(&raw)
	if err != nil {
		return err
	}
	var policy SEOReleaseSettings
	if err := json.Unmarshal(raw, &policy); err != nil {
		return err
	}
	for _, hours := range append([]int{0}, policy.MonitorHours...) {
		if _, err := x.q.ExecContext(x.ctx, `INSERT INTO seo.release_monitor_schedules(site_id,operation_id,hours_after,due_at)
VALUES($1,$2,$3,clock_timestamp()+$3::integer*INTERVAL '1 hour') ON CONFLICT DO NOTHING`, g.Site, g.ID, hours); err != nil {
			return err
		}
	}
	return nil
}

// Both the scheduler and the site-locked admission transaction use this
// selector. A due quota wait with expired evidence can only admit an observation.
const seoReleaseMonitorCandidates = `FROM seo.release_monitor_schedules s
JOIN seo.release_operations op ON (op.site_id,op.id)=(s.site_id,s.operation_id)
JOIN seo.sites site ON site.id=s.site_id AND site.status='active'
JOIN seo.tasks source ON (source.site_id,source.id)=(op.site_id,op.task_id)
LEFT JOIN public.tasks source_task ON source_task.id=source.shared_task_id
LEFT JOIN seo.release_monitor_replans next ON (next.site_id,next.operation_id)=(s.site_id,s.operation_id)
CROSS JOIN LATERAL (
 SELECT COALESCE((SELECT enabled FROM seo.search_source_versions c
    WHERE c.site_id=s.site_id AND c.source='gsc' ORDER BY c.revision DESC LIMIT 1),false) AS search_enabled
) search
LEFT JOIN LATERAL (
 SELECT r.revision, task.status IS DISTINCT FROM 'done' OR task.paused OR
        task.deleted_at IS NOT NULL OR task.archived_at IS NOT NULL AS stopped
 FROM seo.release_monitor_runs r JOIN seo.tasks monitor ON (monitor.site_id,monitor.id)=(r.site_id,r.task_id)
 LEFT JOIN public.tasks task ON task.id=monitor.shared_task_id
 WHERE (r.site_id,r.operation_id,r.hours_after)=(s.site_id,s.operation_id,s.hours_after)
 ORDER BY r.revision DESC LIMIT 1
) run ON true
LEFT JOIN LATERAL (
 SELECT o.revision,o.replan_ready,o.observed_at,o.record->>'search_data_status' AS data_status,
        o.observed_at>statement_timestamp()-INTERVAL '48 hours' AS fresh
 FROM seo.release_monitor_observations o
 WHERE (o.site_id,o.operation_id,o.hours_after)=(s.site_id,s.operation_id,s.hours_after)
 ORDER BY o.revision DESC LIMIT 1
) obs ON true
LEFT JOIN LATERAL (
 SELECT a.next_attempt_at, bool_or(a.reason='daily_quota') OVER () AS waited_for_quota
 FROM seo.release_monitor_admission_attempts a
 WHERE (a.site_id,a.operation_id,a.hours_after,a.revision)=(s.site_id,s.operation_id,s.hours_after,obs.revision)
 AND a.replan ORDER BY a.attempt DESC LIMIT 1
) wait ON true
CROSS JOIN LATERAL (
 SELECT obs.replan_ready IS TRUE AND obs.fresh IS TRUE AS replan, CASE
 WHEN obs.revision IS NULL AND run.revision IS NULL THEN 1
 WHEN search.search_enabled AND s.hours_after>=168 AND obs.data_status='data_not_ready'
      AND obs.revision<6 AND obs.observed_at<=statement_timestamp()-INTERVAL '8 hours'
      AND run.revision=obs.revision AND run.stopped IS NOT TRUE AND source_task.status='done'
      AND NOT source_task.paused AND source_task.deleted_at IS NULL AND source_task.archived_at IS NULL
 THEN obs.revision+1
 WHEN obs.replan_ready AND next.task_id IS NULL AND COALESCE(run.revision,0)<=obs.revision
     AND run.stopped IS NOT TRUE AND source_task.status='done'
     AND NOT source_task.paused AND source_task.deleted_at IS NULL AND source_task.archived_at IS NULL
     AND EXISTS (SELECT 1 FROM seo.release_policy_versions bound
         WHERE (bound.site_id,bound.id,bound.revision)=(op.site_id,op.policy_id,op.policy_revision)
         AND NOT EXISTS (
           SELECT 1 FROM seo.release_policy_versions later WHERE ` + seoLaterReleaseAuthority + `
         ))
 THEN CASE WHEN obs.fresh THEN obs.revision
           WHEN wait.waited_for_quota AND wait.next_attempt_at<=statement_timestamp() THEN obs.revision+1 END
 END AS revision
) candidate
LEFT JOIN LATERAL (
 SELECT recorded.attempt,recorded.next_attempt_at FROM seo.release_monitor_admission_attempts recorded
 WHERE (recorded.site_id,recorded.operation_id,recorded.hours_after,recorded.revision,recorded.replan)=
       (s.site_id,s.operation_id,s.hours_after,candidate.revision,candidate.replan)
 ORDER BY recorded.attempt DESC LIMIT 1
) retry ON true
WHERE s.due_at<=statement_timestamp() AND candidate.revision IS NOT NULL
 AND (NOT search.search_enabled OR s.hours_after<168 OR s.due_at+INTERVAL '4 days'<=statement_timestamp())
 AND (retry.attempt IS NULL OR retry.next_attempt_at<=statement_timestamp())`

func (d *DB) PendingReleaseMonitoring(ctx context.Context) ([]SEOReleaseMonitorSchedule, error) {
	rows, err := d.QueryContext(ctx, `SELECT s.site_id,s.operation_id,s.hours_after,
  op.target_path,candidate.revision,candidate.replan `+seoReleaseMonitorCandidates+`
 AND NOT EXISTS (
 SELECT 1 FROM seo.tasks t WHERE t.site_id=s.site_id AND t.state IN ('queued','running')
)
ORDER BY s.due_at,s.site_id,s.operation_id LIMIT 12`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var pending []SEOReleaseMonitorSchedule
	for rows.Next() {
		var s SEOReleaseMonitorSchedule
		if err := rows.Scan(&s.Site, &s.Operation, &s.Hours, &s.Path, &s.Revision, &s.Replan); err != nil {
			return nil, err
		}
		pending = append(pending, s)
	}
	return pending, rows.Err()
}

func (d *DB) RecordReleaseMonitorAdmission(ctx context.Context, s SEOReleaseMonitorSchedule, reason string, wait time.Duration, reset *time.Time) error {
	_, err := d.ExecContext(ctx, `WITH prior AS (
 SELECT COALESCE(max(attempt),0) AS attempt,count(*) FILTER (WHERE reason<>'daily_quota') AS failures
 FROM seo.release_monitor_admission_attempts
 WHERE (site_id,operation_id,hours_after,revision,replan)=($1,$2,$3,$4,$5)
)
INSERT INTO seo.release_monitor_admission_attempts(site_id,operation_id,hours_after,revision,replan,attempt,reason,next_attempt_at)
SELECT $1,$2,$3,$4,$5,attempt+1,$6,COALESCE($8::timestamptz,CASE WHEN $7::double precision>0 AND failures<9
  THEN clock_timestamp()+$7*(1 << least(failures,3)::integer)*INTERVAL '1 second' END) FROM prior
WHERE attempt=0 OR EXISTS (SELECT 1 FROM seo.release_monitor_admission_attempts a
 WHERE (a.site_id,a.operation_id,a.hours_after,a.revision,a.replan,a.attempt)=($1,$2,$3,$4,$5,prior.attempt)
 AND a.next_attempt_at<=clock_timestamp())
ON CONFLICT DO NOTHING`, s.Site, s.Operation, s.Hours, max(s.Revision, 1), s.Replan, reason, wait.Seconds(), reset)
	return err
}

// CreateReleaseMonitorTask admits a deterministic monitor or a new supervised
// editorial run through the same shared task, site lock and bootstrap queue.
func (d *DB) CreateReleaseMonitorTask(ctx context.Context, s SEOReleaseMonitorSchedule) (*Task, error) {
	if !wordpress.ValidID(s.Operation) || !slices.Contains([]int{0, 24, 168, 672}, s.Hours) {
		return nil, ErrSEOTaskInput
	}
	key := fmt.Sprintf("release-monitor-%s-%d", s.Operation, s.Hours)
	s.Revision = max(s.Revision, 1)
	if s.Revision > 1 {
		key = fmt.Sprintf("%s-r%d", key, s.Revision)
	}
	request := SEOTaskRequest{SiteID: s.Site, Kind: SEOWorkflowKind, Paths: []string{s.Path},
		Goal: "Observe the published WordPress page, verify its revision, and record search performance evidence."}
	if s.Replan {
		key = "release-monitor-replan-" + s.Operation
		request.Goal = "Research a sustained decline in the page's recorded search impressions and clicks. Use verified evidence to propose and review a body-only update."
		request.Content = &SEOContentRequest{Mode: "update", TargetPath: s.Path}
	}
	_, task, err := d.createSEOSharedTask(ctx, request, key, "", "", &s, nil, nil, nil, nil, nil)
	return task, err
}

func verifySEOMonitorAdmission(ctx context.Context, q *sql.Tx, s *SEOReleaseMonitorSchedule, profile SEOSiteProfile) error {
	x := SEOBridgeTx{q: q, ctx: ctx, Site: SEOConsoleSite{ID: s.Site}}
	op, err := x.ReleaseOperation(s.Operation)
	if err != nil {
		return err
	}
	if op == nil || op.Summary.Status != "verified" || op.Summary.Observed == nil || op.Summary.Receipt == nil ||
		op.Command.Grant.Action == wordpress.StageDraft || op.Command.Path != s.Path {
		return ErrSEOReleaseAuthority
	}
	var valid bool
	err = q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 `+seoReleaseMonitorCandidates+`
 AND (s.site_id,s.operation_id,s.hours_after,candidate.revision,candidate.replan)=($1,$2,$3,$4,$5))`,
		s.Site, s.Operation, s.Hours, s.Revision, s.Replan).Scan(&valid)
	if err != nil {
		return err
	}
	if !valid {
		return ErrSEOReleaseMonitorNotDue
	}
	if !s.Replan && s.Revision == 1 {
		return nil
	}
	if !s.Replan {
		var recoveringSearch bool
		if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM seo.release_monitor_observations
WHERE (site_id,operation_id,hours_after,revision)=($1,$2,$3,$4) AND record->>'search_data_status'='data_not_ready')`,
			s.Site, s.Operation, s.Hours, s.Revision-1).Scan(&recoveringSearch); err != nil {
			return err
		}
		if recoveringSearch {
			return nil
		}
	}

	p, err := x.ReleasePolicy()
	if err != nil {
		return err
	}
	g := op.Command.Grant
	if p == nil || !p.Replan || !p.allows(s.Path, wordpress.UpdateReleased) || p.ID != g.Policy ||
		op.Summary.Grant.Revoked != nil || g.Action == wordpress.RestoreRelease {
		return ErrSEOReleaseAuthority
	}
	if err := p.currentOwner(ctx, q); err != nil {
		return err
	}
	editorial, err := x.AutonomousPolicy()
	if err != nil {
		return err
	}
	if editorial == nil || !editorial.Enabled || !slices.Contains(editorial.Settings.AllowedPaths, s.Path) ||
		!slices.Contains(editorial.Settings.AllowedActions, seoUpdateBody) ||
		!slices.Contains(editorial.Settings.AllowedLanguages, strings.ToLower(profile.Language)) {
		return ErrSEOReleaseAuthority
	}
	latest, err := x.LatestReleaseOperation(op)
	if err != nil {
		return err
	}
	c, err := x.Connection("")
	if err != nil {
		return err
	}
	if !latest || c.ID != g.Connection || c.Remote != g.Remote || c.Revision != g.ConnectionRevision || c.Status != "verified" ||
		c.Origin != profile.Origin {
		return ErrSEOReleaseAuthority
	}
	if !s.Replan {
		return nil // The new read-only observation checks the current object and archives fresh evidence.
	}
	_, page, version, err := currentContentPage(ctx, q, s.Site, s.Path, profile.Origin+s.Path)
	if err != nil {
		return err
	}
	// A newer page capture or manual edit cannot be used with a stale monitoring decision.
	err = q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM seo.release_monitor_observations
WHERE (site_id,operation_id,hours_after,revision)=($1,$2,$3,$4) AND page_id=$5 AND page_version_id=$6)`,
		s.Site, s.Operation, s.Hours, s.Revision, page, version).Scan(&valid)
	if err == nil && !valid {
		err = ErrSEOReleaseAuthority
	}
	return err
}

func (x *SEOBridgeTx) LatestReleaseOperation(op *SEOReleaseExecution) (bool, error) {
	var latest bool
	err := x.q.QueryRowContext(x.ctx, `SELECT NOT EXISTS (
 SELECT 1 FROM seo.release_operations newer
 JOIN seo.release_execution_events verified ON (verified.site_id,verified.operation_id)=(newer.site_id,newer.id)
 WHERE newer.site_id=$1 AND newer.id<>$2 AND verified.event='verified' AND newer.action<>'create_reviewed_draft'
 AND newer.target_path=$3
 AND verified.observed_at>(SELECT observed_at FROM seo.release_execution_events
    WHERE site_id=$1 AND operation_id=$2 AND event='verified')
)`, x.Site.ID, op.Command.Grant.ID, op.Command.Path).Scan(&latest)
	return latest, err
}

func (d *DB) LoadSEOReleaseMonitor(ctx context.Context, site, task string) (SEOReleaseMonitorSchedule, error) {
	s := SEOReleaseMonitorSchedule{Site: site}
	err := d.QueryRowContext(ctx, `SELECT run.operation_id,run.hours_after,op.target_path,run.revision
FROM seo.release_monitor_runs run JOIN seo.release_operations op ON (op.site_id,op.id)=(run.site_id,run.operation_id)
WHERE (run.site_id,run.task_id)=($1,$2)`, site, task).Scan(&s.Operation, &s.Hours, &s.Path, &s.Revision)
	return s, err
}

func (x *SEOBridgeTx) ReleaseMonitorObservation(s SEOReleaseMonitorSchedule) (*SEOReleaseMonitor, error) {
	var body []byte
	err := x.q.QueryRowContext(x.ctx, `SELECT record FROM seo.release_monitor_observations
WHERE (site_id,operation_id,hours_after,revision)=($1,$2,$3,$4)`, x.Site.ID, s.Operation, s.Hours, max(s.Revision, 1)).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var result SEOReleaseMonitor
	return &result, json.Unmarshal(body, &result)
}

func (x *SEOBridgeTx) RecordSEOReleaseMonitor(s SEOReleaseMonitor, original *SEOOriginalContent) error {
	if s.Site != x.Site.ID || !wordpress.ValidID(s.Operation) {
		return ErrSEOBridgeState
	}
	var err error
	var page, version string
	s.Revision = max(s.Revision, 1)
	if original != nil && s.Public != nil && s.WordPress != nil {
		page, version, err = x.archiveMonitorPage(s, original)
		if err != nil {
			return err
		}
	}
	record, err := json.Marshal(s)
	if err != nil {
		return err
	}
	_, err = x.q.ExecContext(x.ctx, `INSERT INTO seo.release_monitor_observations
(site_id,operation_id,hours_after,revision,observed_at,record,page_id,page_version_id,replan_ready)
VALUES($1,$2,$3,$4,$5,$6,NULLIF($7,''),NULLIF($8,''),$9)`, s.Site, s.Operation, s.Hours, s.Revision, s.At, record, page, version, s.ReplanReady)
	return err
}

func (x *SEOBridgeTx) archiveMonitorPage(s SEOReleaseMonitor, content *SEOOriginalContent) (string, string, error) {
	return x.archiveWordPressPage(s.Path, s.At, map[string]any{
		"source_type": "wordpress_release_monitor", "response_status": s.Public.Status, "final_url": s.Public.URL,
		"captured_at": s.At, "release_id": s.Operation, "observed_wordpress": s.WordPress,
		"signals": map[string]string{"canonical": s.Public.Canonical, "robots": s.Public.Robots, "title": s.Public.Title},
		"content": wordpressPageContent(content),
	})
}

func wordpressPageContent(content *SEOOriginalContent) map[string]any {
	projection := map[string]any{"status": "complete", "truncated": false, "blocks": content.Blocks,
		"wordpress_body_sha256": content.WordPressBodyHash, "wordpress_edit_mode": content.WordPressEditMode,
		"protected_blocks": content.ProtectedBlocks,
		"metadata":         map[string]string{"title": content.Title, "description": content.Description}}
	if content.WordPressSEOHash != "" {
		projection["wordpress_seo_sha256"] = content.WordPressSEOHash
	}
	if content.ManagedBody != nil {
		projection["managed_body"] = content.ManagedBody
	}
	return projection
}

func (x *SEOBridgeTx) archiveWordPressPage(path string, at time.Time, capture map[string]any) (string, string, error) {
	target := x.Site.Origin + path
	record, err := json.Marshal(capture)
	if err != nil {
		return "", "", err
	}
	var page string
	err = x.q.QueryRowContext(x.ctx, `SELECT id FROM seo.pages WHERE site_id=$1 AND url_key IN ($2,$3)
ORDER BY captured_at DESC,id DESC LIMIT 1`, x.Site.ID, path, target).Scan(&page)
	if errors.Is(err, sql.ErrNoRows) {
		page = uuid.NewString()
		_, err = x.q.ExecContext(x.ctx, `INSERT INTO seo.pages(id,site_id,url_key,created_at,captured_at,record)
VALUES($1,$2,$3,$4,$4,$5)`, page, x.Site.ID, target, at, record)
	}
	if err != nil {
		return "", "", err
	}
	version := uuid.NewString()
	_, err = x.q.ExecContext(x.ctx, `INSERT INTO seo.page_versions(id,site_id,page_id,created_at,record)
VALUES($1,$2,$3,$4,$5)`, version, x.Site.ID, page, at, record)
	if err == nil {
		_, err = x.q.ExecContext(x.ctx, `UPDATE seo.pages SET captured_at=$3,latest_version_id=$4,record=$5
WHERE (site_id,id)=($1,$2) AND captured_at<=$3`, x.Site.ID, page, at, version, record)
	}
	return page, version, err
}

type SEOReleaseSearchWindow struct {
	ID          string    `json:"version_id"`
	Property    string    `json:"property"`
	From        string    `json:"start_date"`
	Through     string    `json:"end_date"`
	Captured    time.Time `json:"captured_at"`
	Impressions int64     `json:"impressions"`
	Clicks      int64     `json:"clicks"`
	Position    float64   `json:"weighted_position"`
}

// ReleaseSearchWindows uses daily URL totals with comparable dimensions.
// Search Console dates follow Pacific time. Each window needs one archived
// page total per closed reporting day.
func (d *DB) ReleaseSearchWindows(ctx context.Context, site, target string, since, upto time.Time) ([]SEOReleaseSearchWindow, error) {
	rows, err := d.QueryContext(ctx, `WITH windows AS (
 SELECT DISTINCT ON (v.start_date,v.end_date) v.id,v.property,v.start_date,v.end_date,v.created_at
 FROM seo.gsc_versions v JOIN seo.gsc_connections c
 ON (c.site_id,c.property)=(v.site_id,v.property) AND c.status='connected'
 WHERE v.site_id=$1 AND v.created_at<=$4
   AND v.start_date>to_char($3::timestamptz AT TIME ZONE 'America/Los_Angeles','YYYY-MM-DD')
   AND v.end_date<to_char(v.created_at AT TIME ZONE 'America/Los_Angeles','YYYY-MM-DD')
   AND v.start_date ~ '^[0-9]{4}-[0-9]{2}-[0-9]{2}$' AND v.end_date ~ '^[0-9]{4}-[0-9]{2}-[0-9]{2}$'
 ORDER BY v.start_date,v.end_date,v.created_at DESC,v.id DESC
), totals AS (
 SELECT v.id,v.property,v.start_date,v.end_date,v.created_at,count(DISTINCT r.day) days,count(*) records,
  sum(r.impressions) impressions,sum(r.clicks) clicks,sum(r.position*r.impressions)/sum(r.impressions) position
 FROM windows v JOIN seo.gsc_rows r ON r.site_id=$1 AND r.version_id=v.id
 WHERE r.page=$2 AND r.query='' AND r.country='' AND r.device='' AND r.day BETWEEN v.start_date AND v.end_date
 GROUP BY v.id,v.property,v.start_date,v.end_date,v.created_at
)
SELECT id,property,start_date,end_date,created_at,impressions,clicks,position
FROM totals WHERE days>=7 AND days=records AND days=end_date::date-start_date::date+1
ORDER BY end_date DESC,created_at DESC LIMIT 8`, site, target, since, upto)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var windows []SEOReleaseSearchWindow
	for rows.Next() {
		var item SEOReleaseSearchWindow
		if err := rows.Scan(&item.ID, &item.Property, &item.From, &item.Through, &item.Captured,
			&item.Impressions, &item.Clicks, &item.Position); err != nil {
			return nil, err
		}
		windows = append(windows, item)
	}
	return windows, rows.Err()
}

func (d *DB) BeginSEOMonitor(ctx context.Context, shared, intent int64, claim string) (*SEOBridgeTx, error) {
	tx, _, err := d.beginSEOHost(ctx, shared, intent, claim, SEOMonitorStage)
	return tx, err
}
