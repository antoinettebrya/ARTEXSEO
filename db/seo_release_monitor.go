package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/Autumn-27/artex/internal/wordpress"
	"github.com/google/uuid"
)

type SEOReleaseMonitorSchedule struct {
	Site      string `json:"site_id"`
	Operation string `json:"operation_id"`
	Hours     int    `json:"hours_after"`
	Path      string `json:"path"`
	Replan    bool   `json:"-"`
}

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

func (d *DB) PendingReleaseMonitoring(ctx context.Context) ([]SEOReleaseMonitorSchedule, error) {
	rows, err := d.QueryContext(ctx, `SELECT s.site_id,s.operation_id,s.hours_after,
  op.target_path,obs.replan_ready IS TRUE
FROM seo.release_monitor_schedules s
JOIN seo.release_operations op ON (op.site_id,op.id)=(s.site_id,s.operation_id)
JOIN seo.sites site ON site.id=s.site_id AND site.status='active'
LEFT JOIN seo.release_monitor_runs run ON (run.site_id,run.operation_id,run.hours_after)=(s.site_id,s.operation_id,s.hours_after)
LEFT JOIN seo.release_monitor_observations obs ON (obs.site_id,obs.operation_id,obs.hours_after)=(s.site_id,s.operation_id,s.hours_after)
LEFT JOIN seo.release_monitor_replans next ON (next.site_id,next.operation_id)=(s.site_id,s.operation_id)
LEFT JOIN LATERAL (
 SELECT recorded.attempt,recorded.next_attempt_at FROM seo.release_monitor_admission_attempts recorded
 WHERE (recorded.site_id,recorded.operation_id,recorded.hours_after,recorded.replan)=
       (s.site_id,s.operation_id,s.hours_after,obs.replan_ready IS TRUE)
 ORDER BY recorded.attempt DESC LIMIT 1
) retry ON true
WHERE s.due_at<=clock_timestamp() AND NOT EXISTS (
 SELECT 1 FROM seo.tasks t WHERE t.site_id=s.site_id AND t.state IN ('queued','running')
) AND ((obs.operation_id IS NULL AND run.task_id IS NULL)
  OR (obs.replan_ready AND next.task_id IS NULL AND obs.observed_at>clock_timestamp()-INTERVAL '2 days'
    AND EXISTS (SELECT 1 FROM seo.release_policy_versions p WHERE p.site_id=s.site_id AND p.id=op.policy_id
       AND p.revision=op.policy_revision AND NOT EXISTS (
          SELECT 1 FROM seo.release_policy_versions later WHERE later.site_id=p.site_id AND later.revision>p.revision
       ))))
 AND (retry.attempt IS NULL OR retry.next_attempt_at<=clock_timestamp())
ORDER BY s.due_at,s.site_id,s.operation_id LIMIT 12`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var pending []SEOReleaseMonitorSchedule
	for rows.Next() {
		var s SEOReleaseMonitorSchedule
		if err := rows.Scan(&s.Site, &s.Operation, &s.Hours, &s.Path, &s.Replan); err != nil {
			return nil, err
		}
		pending = append(pending, s)
	}
	return pending, rows.Err()
}

func (d *DB) RecordReleaseMonitorAdmission(ctx context.Context, s SEOReleaseMonitorSchedule, reason string, wait time.Duration) error {
	_, err := d.ExecContext(ctx, `WITH prior AS (
 SELECT COALESCE(max(attempt),0) AS attempt FROM seo.release_monitor_admission_attempts
 WHERE (site_id,operation_id,hours_after,replan)=($1,$2,$3,$4)
)
INSERT INTO seo.release_monitor_admission_attempts(site_id,operation_id,hours_after,replan,attempt,reason,next_attempt_at)
SELECT $1,$2,$3,$4,attempt+1,$5,CASE WHEN $6::double precision>0 AND attempt<9
  THEN clock_timestamp()+$6*(1 << least(attempt,3))*INTERVAL '1 second' END FROM prior
ON CONFLICT DO NOTHING`, s.Site, s.Operation, s.Hours, s.Replan, reason, wait.Seconds())
	return err
}

// CreateReleaseMonitorTask admits a deterministic monitor or a new supervised
// editorial run through the same shared task, site lock and bootstrap queue.
func (d *DB) CreateReleaseMonitorTask(ctx context.Context, s SEOReleaseMonitorSchedule) (*Task, error) {
	if !wordpress.ValidID(s.Operation) || !slices.Contains([]int{0, 24, 168, 672}, s.Hours) {
		return nil, ErrSEOTaskInput
	}
	key := fmt.Sprintf("release-monitor-%s-%d", s.Operation, s.Hours)
	request := SEOTaskRequest{SiteID: s.Site, Kind: SEOWorkflowKind, Paths: []string{s.Path},
		Goal: "Observe the published WordPress page, verify its revision, and record search performance evidence."}
	if s.Replan {
		key = "release-monitor-replan-" + s.Operation
		request.Goal = "Research a sustained decline in the page's recorded search impressions and clicks. Use verified evidence to propose and review a body-only update."
		request.Content = &SEOContentRequest{Mode: "update", TargetPath: s.Path}
	}
	_, task, err := d.createSEOSharedTask(ctx, request, key, "", "", &s)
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
	err = q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM seo.release_monitor_schedules schedule
LEFT JOIN seo.release_monitor_observations o USING(site_id,operation_id,hours_after)
WHERE (schedule.site_id,schedule.operation_id,schedule.hours_after)=($1,$2,$3) AND due_at<=clock_timestamp()
  AND CASE WHEN $4 THEN o.replan_ready AND o.observed_at>clock_timestamp()-INTERVAL '2 days'
     ELSE o.operation_id IS NULL AND NOT EXISTS (SELECT 1 FROM seo.release_monitor_runs run
      WHERE (run.site_id,run.operation_id,run.hours_after)=(schedule.site_id,schedule.operation_id,schedule.hours_after)) END)`,
		s.Site, s.Operation, s.Hours, s.Replan).Scan(&valid)
	if err != nil {
		return err
	}
	if !valid {
		return ErrSEOReleaseAuthority
	}
	if !s.Replan {
		return nil
	}

	p, err := x.ReleasePolicy()
	if err != nil {
		return err
	}
	g := op.Command.Grant
	if p == nil || !p.Replan || !p.allows(s.Path, wordpress.UpdateReleased) || p.Revision != g.PolicyRevision || p.ID != g.Policy ||
		op.Command.Grant.Action == wordpress.RestoreRelease {
		return ErrSEOReleaseAuthority
	}
	if err := p.currentOwner(ctx, q); err != nil {
		return err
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
	_, page, version, err := currentContentPage(ctx, q, s.Site, s.Path, profile.Origin+s.Path)
	if err != nil {
		return err
	}
	// A newer page capture or manual edit cannot be used with a stale monitoring decision.
	err = q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM seo.release_monitor_observations
WHERE (site_id,operation_id,hours_after)=($1,$2,$3) AND page_id=$4 AND page_version_id=$5)`,
		s.Site, s.Operation, s.Hours, page, version).Scan(&valid)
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
	err := d.QueryRowContext(ctx, `SELECT run.operation_id,run.hours_after,op.target_path
FROM seo.release_monitor_runs run JOIN seo.release_operations op ON (op.site_id,op.id)=(run.site_id,run.operation_id)
WHERE (run.site_id,run.task_id)=($1,$2)`, site, task).Scan(&s.Operation, &s.Hours, &s.Path)
	return s, err
}

func (x *SEOBridgeTx) ReleaseMonitorObservation(s SEOReleaseMonitorSchedule) (*SEOReleaseMonitor, error) {
	var body []byte
	err := x.q.QueryRowContext(x.ctx, `SELECT record FROM seo.release_monitor_observations
WHERE (site_id,operation_id,hours_after)=($1,$2,$3)`, x.Site.ID, s.Operation, s.Hours).Scan(&body)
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
(site_id,operation_id,hours_after,observed_at,record,page_id,page_version_id,replan_ready)
VALUES($1,$2,$3,$4,$5,NULLIF($6,''),NULLIF($7,''),$8)`, s.Site, s.Operation, s.Hours, s.At, record, page, version, s.ReplanReady)
	return err
}

func (x *SEOBridgeTx) archiveMonitorPage(s SEOReleaseMonitor, content *SEOOriginalContent) (string, string, error) {
	target := x.Site.Origin + s.Path
	record, err := json.Marshal(map[string]any{
		"source_type": "wordpress_release_monitor", "response_status": s.Public.Status, "final_url": s.Public.URL,
		"captured_at": s.At, "release_id": s.Operation, "observed_wordpress": s.WordPress,
		"signals": map[string]string{"canonical": s.Public.Canonical, "robots": s.Public.Robots, "title": s.Public.Title},
		"content": map[string]any{"status": "complete", "truncated": false, "blocks": content.Blocks,
			"metadata": map[string]string{"title": content.Title, "description": content.Description}},
	})
	if err != nil {
		return "", "", err
	}
	var page string
	err = x.q.QueryRowContext(x.ctx, `SELECT id FROM seo.pages WHERE site_id=$1 AND url_key IN ($2,$3)
ORDER BY captured_at DESC,id DESC LIMIT 1`, s.Site, s.Path, target).Scan(&page)
	if errors.Is(err, sql.ErrNoRows) {
		page = uuid.NewString()
		_, err = x.q.ExecContext(x.ctx, `INSERT INTO seo.pages(id,site_id,url_key,created_at,captured_at,record)
VALUES($1,$2,$3,$4,$4,$5)`, page, s.Site, target, s.At, record)
	}
	if err != nil {
		return "", "", err
	}
	version := uuid.NewString()
	_, err = x.q.ExecContext(x.ctx, `INSERT INTO seo.page_versions(id,site_id,page_id,created_at,record)
VALUES($1,$2,$3,$4,$5)`, version, s.Site, page, s.At, record)
	if err == nil {
		_, err = x.q.ExecContext(x.ctx, `UPDATE seo.pages SET captured_at=$3,latest_version_id=$4,record=$5
WHERE (site_id,id)=($1,$2) AND captured_at<=$3`, s.Site, page, s.At, version, record)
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
