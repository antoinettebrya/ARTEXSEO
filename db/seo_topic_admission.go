package db

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/Autumn-27/artex/internal/wordpress"
	"github.com/google/uuid"
)

var (
	ErrSEOTopicScope                 = errors.New("topic_creation_scope_changed")
	ErrSEOTopicPath                  = errors.New("topic_target_already_exists")
	errSEOTopicEvidenceExpired       = seoTopicEvidenceError("topic_evidence_expired")
	errSEOTopicEvidenceSourceChanged = seoTopicEvidenceError("topic_evidence_source_changed")
)

type seoTopicEvidenceError string

func (e seoTopicEvidenceError) Error() string        { return string(e) }
func (e seoTopicEvidenceError) Is(target error) bool { return target == ErrSEOTopicEvidence }

type SEOTopicAdmissionRequest struct {
	Site       string
	Topic      string
	Version    int
	Path       string
	Title      string
	Language   string
	Permalink  string
	PolicyID   string
	ReleaseRev int
}

type seoTopicAdmission struct {
	ID, Path, Topic, QuotaDay, Timezone string
	Version, Growth                     int
}

// Bind these lateral checks to one immutable topic version v and its policy p.
const seoTopicEvidenceStatusSQL = `
LEFT JOIN LATERAL (
 SELECT CASE
 WHEN bool_or(EXISTS (SELECT 1 FROM seo.search_source_versions c
      WHERE (c.site_id,c.source)=(a.site_id,a.source) AND c.revision>a.revision))
      THEN 'topic_evidence_source_changed'
 WHEN bool_or(a.captured_at<statement_timestamp()-make_interval(hours=>(p.settings->>'evidence_max_age_hours')::int)
      OR a.captured_at>statement_timestamp()) THEN 'topic_evidence_expired'
 WHEN count(*) FILTER (WHERE a.status='ready')=0
      OR NOT COALESCE(array_agg(a.kind) FILTER (WHERE a.status='ready'),'{}'::text[]) @>
         ARRAY(SELECT jsonb_array_elements_text(COALESCE(NULLIF(p.settings->'required_evidence','null'::jsonb),'[]'::jsonb)))
      THEN 'topic_evidence_not_ready'
 ELSE '' END AS reason
 FROM seo.topic_version_evidence e JOIN seo.search_archive_versions a ON (a.site_id,a.id)=(e.site_id,e.archive_id)
 WHERE (e.site_id,e.topic_id,e.topic_revision)=(v.site_id,v.topic_id,v.revision)
) evidence ON true`

const seoTopicBacklogSQL = `
 FROM seo.optimization_opportunities o
 JOIN seo.topic_versions v ON (v.site_id,v.topic_id,v.revision)=(o.site_id,o.id,o.revision)
 LEFT JOIN seo.topic_admission_deferrals d ON (d.site_id,d.topic_id,d.topic_revision)=(v.site_id,v.topic_id,v.revision)
 ` + seoTopicEvidenceStatusSQL + `
 WHERE o.site_id=p.site_id AND o.rule='topic' AND o.state='new'
   AND v.policy_revision=p.revision AND v.qa_outcome='approved' AND v.recommendation='create_new'
   AND (d.site_id IS NULL OR d.next_at IS NOT NULL) AND evidence.reason=''`

func (d *DB) expireSEOTopicAdmissions(ctx context.Context) error {
	_, err := d.ExecContext(ctx, `WITH policy AS (
 SELECT DISTINCT ON(site_id) site_id,revision,settings FROM seo.topic_growth_versions ORDER BY site_id,revision DESC
)
INSERT INTO seo.topic_admission_deferrals AS d (site_id,topic_id,topic_revision,reason,next_at)
SELECT v.site_id,v.topic_id,v.revision,evidence.reason,NULL
FROM seo.optimization_opportunities o
JOIN seo.topic_versions v ON (v.site_id,v.topic_id,v.revision)=(o.site_id,o.id,o.revision)
JOIN policy p ON (p.site_id,p.revision)=(v.site_id,v.policy_revision)
LEFT JOIN seo.topic_admission_deferrals previous ON (previous.site_id,previous.topic_id,previous.topic_revision)=(v.site_id,v.topic_id,v.revision)
`+seoTopicEvidenceStatusSQL+`
WHERE o.rule='topic' AND o.state='new' AND v.qa_outcome='approved' AND v.recommendation='create_new'
 AND evidence.reason<>'' AND (previous.site_id IS NULL OR previous.next_at IS NOT NULL)
ORDER BY v.created_at,v.site_id,v.topic_id LIMIT 48
ON CONFLICT (site_id,topic_id,topic_revision) DO UPDATE
SET reason=excluded.reason,next_at=NULL,checked_at=clock_timestamp()
WHERE d.next_at IS NOT NULL`)
	return err
}

func (d *DB) DueSEOTopicAdmissions(ctx context.Context) ([]SEOTopicAdmissionRequest, error) {
	if err := d.expireSEOTopicAdmissions(ctx); err != nil {
		return nil, err
	}
	rows, err := d.QueryContext(ctx, `WITH latest AS (
 SELECT DISTINCT ON(site_id,topic_id) site_id,topic_id,revision,policy_revision,recommendation,qa_outcome,record,created_at
 FROM seo.topic_versions ORDER BY site_id,topic_id,revision DESC
), growth AS (
 SELECT DISTINCT ON(site_id) site_id,revision,auto_admit,settings FROM seo.topic_growth_versions ORDER BY site_id,revision DESC
), release AS (
 SELECT DISTINCT ON(site_id) site_id,id,revision,settings FROM seo.release_policy_versions ORDER BY site_id,revision DESC
)
SELECT v.site_id,v.topic_id,v.revision,v.record#>>'{candidate,suggested_path}',v.record#>>'{candidate,title}',
 v.record->>'language',r.settings->>'create_permalink',r.id,r.revision
FROM latest v JOIN growth p ON (p.site_id,p.revision)=(v.site_id,v.policy_revision) AND p.auto_admit
JOIN release r ON r.site_id=v.site_id AND r.settings->>'auto_publish_enabled'='true' AND r.settings?'create_permalink'
JOIN seo.sites s ON s.id=v.site_id AND s.status='active'
JOIN seo.optimization_opportunities o ON (o.site_id,o.id)=(v.site_id,v.topic_id) AND o.state='new'
LEFT JOIN seo.topic_admission_deferrals d ON (d.site_id,d.topic_id,d.topic_revision)=(v.site_id,v.topic_id,v.revision)
`+seoTopicEvidenceStatusSQL+`
WHERE v.recommendation='create_new' AND v.qa_outcome='approved' AND v.record#>>'{qa,duplicate_topic_id}'=''
 AND evidence.reason=''
 AND (d.site_id IS NULL OR d.next_at<=clock_timestamp())
 AND NOT EXISTS (SELECT 1 FROM seo.topic_admissions a WHERE (a.site_id,a.topic_id)=(v.site_id,v.topic_id))
 AND NOT EXISTS (SELECT 1 FROM seo.tasks t WHERE t.site_id=v.site_id AND t.state IN ('queued','running'))
ORDER BY COALESCE(d.next_at,v.created_at),v.site_id,v.topic_id LIMIT 12`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SEOTopicAdmissionRequest
	for rows.Next() {
		var item SEOTopicAdmissionRequest
		if err := rows.Scan(&item.Site, &item.Topic, &item.Version, &item.Path, &item.Title, &item.Language,
			&item.Permalink, &item.PolicyID, &item.ReleaseRev); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (d *DB) DeferSEOTopic(ctx context.Context, req SEOTopicAdmissionRequest, reason string, next *time.Time) error {
	_, err := d.ExecContext(ctx, `INSERT INTO seo.topic_admission_deferrals AS d (site_id,topic_id,topic_revision,reason,next_at)
VALUES($1,$2,$3,$4,$5) ON CONFLICT (site_id,topic_id,topic_revision)
DO UPDATE SET reason=excluded.reason,next_at=excluded.next_at,checked_at=clock_timestamp()
WHERE d.next_at IS NOT NULL`,
		req.Site, req.Topic, req.Version, reason, next)
	return err
}

func (d *DB) CreateSEOTopicTask(ctx context.Context, req SEOTopicAdmissionRequest) (string, *Task, error) {
	if !wordpress.ValidReleasePath(req.Path) || !strings.HasPrefix(req.Topic, "topic-") ||
		!wordpress.ValidHash(strings.TrimPrefix(req.Topic, "topic-")) || req.Title == "" || req.Version < 1 {
		return "", nil, ErrSEOTaskInput
	}
	task := SEOTaskRequest{SiteID: req.Site, Kind: SEOWorkflowKind, Goal: "研究并制作已准入主题。主题：" + req.Title,
		Paths: []string{"/", req.Path}, Content: &SEOContentRequest{Mode: "create", TargetPath: req.Path, Language: req.Language}}
	return d.createSEOSharedTask(ctx, task, req.Topic, "", "", nil, nil, nil, &req, nil, nil)
}

func prepareSEOTopicAdmission(ctx context.Context, tx *sql.Tx, profile SEOSiteProfile, req *SEOTopicAdmissionRequest) (*seoTopicAdmission, error) {
	var state string
	if err := tx.QueryRowContext(ctx, `SELECT state FROM seo.optimization_opportunities
WHERE (site_id,id)=($1,$2) AND rule='topic' FOR UPDATE`, req.Site, req.Topic).Scan(&state); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrSEOTopicScope
		}
		return nil, err
	}
	if state != "new" {
		return nil, ErrSEOTopicScope
	}
	var latest int
	if err := tx.QueryRowContext(ctx, `SELECT max(revision) FROM seo.topic_versions WHERE (site_id,topic_id)=($1,$2)`,
		req.Site, req.Topic).Scan(&latest); err != nil {
		return nil, err
	}
	if latest != req.Version {
		return nil, ErrSEOTopicScope
	}
	topic, err := readSEOTopicVersion(ctx, tx, req.Site, req.Topic, req.Version)
	if err != nil {
		return nil, err
	}
	growth, err := readSEOTopicGrowthPolicy(ctx, tx, req.Site)
	if err != nil {
		return nil, err
	}
	if topic == nil || growth == nil {
		return nil, ErrSEOTopicScope
	}
	decision := topic.admissionDecision()
	if !growth.Settings.AutoAdmit || !growth.Settings.AutoDiscover ||
		topic.PolicyRevision != growth.Revision || decision.Outcome != "approved" || decision.Recommendation != "create_new" ||
		decision.DuplicateTopicID != "" || len(decision.CoveragePaths) > 0 || len(topic.Candidate.CoveragePaths) > 0 ||
		topic.Candidate.Path != req.Path || topic.Candidate.Title != req.Title || topic.Language != req.Language ||
		topic.Language != growth.Settings.Language || topic.Market != growth.Settings.Market ||
		!slices.ContainsFunc(growth.Settings.CreateRules, func(r wordpress.CreateRule) bool { return r.Allows(req.Path, req.Permalink) }) {
		return nil, ErrSEOTopicScope
	}
	if err := requireTopicOwner(ctx, tx, growth); err != nil {
		return nil, err
	}
	release, err := readSEOReleasePolicy(ctx, tx, req.Site)
	if err != nil {
		return nil, err
	}
	if release == nil || release.ID != req.PolicyID || release.Revision != req.ReleaseRev ||
		release.CreatePermalink != req.Permalink || !release.allowsTopicPath(req.Path) {
		return nil, ErrSEOTopicScope
	}
	if err := release.currentOwner(ctx, tx); err != nil {
		return nil, err
	}
	if err := requireTopicEvidenceFresh(ctx, tx, req.Site, req.Topic, req.Version); err != nil {
		return nil, err
	}
	var conflict bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (
 SELECT 1 FROM seo.topic_admissions WHERE site_id=$1 AND (topic_id=$2 OR path=$3)
 UNION ALL SELECT 1 FROM seo.pages WHERE site_id=$1 AND url_key IN ($3,$4)
 UNION ALL SELECT 1 FROM seo.cms_objects WHERE site_id=$1 AND source_path=$3
 UNION ALL SELECT 1 FROM seo.autonomous_content_runs r JOIN seo.tasks t ON (t.site_id,t.id)=(r.site_id,r.task_id)
 WHERE r.site_id=$1 AND r.target_path=$3 AND t.state IN ('queued','running','completed'))`,
		req.Site, req.Topic, req.Path, profile.Origin+req.Path).Scan(&conflict); err != nil {
		return nil, err
	}
	if slices.Contains(profile.Pages, req.Path) || conflict {
		return nil, ErrSEOTopicPath
	}
	var quota, backlog int
	var day string
	if err := tx.QueryRowContext(ctx, `SELECT (statement_timestamp() AT TIME ZONE $2)::date::text,
 count(*) FILTER (WHERE a.created_at>=(date_trunc('day',statement_timestamp() AT TIME ZONE $2) AT TIME ZONE $2)),
 count(*) FILTER (WHERE t.state IN ('queued','running'))
FROM seo.topic_admissions a JOIN seo.tasks t ON (t.site_id,t.id)=(a.site_id,a.task_id) WHERE a.site_id=$1`,
		req.Site, growth.Settings.Timezone).Scan(&day, &quota, &backlog); err != nil {
		return nil, err
	}
	if quota >= growth.Settings.DailyNewTopics || backlog >= growth.Settings.Backlog {
		return nil, ErrSEOAutonomousQuota
	}
	return &seoTopicAdmission{ID: uuid.NewString(), Topic: req.Topic, Version: req.Version, Growth: growth.Revision,
		Path: req.Path, QuotaDay: day, Timezone: growth.Settings.Timezone}, nil
}

func saveSEOTopicAdmission(ctx context.Context, tx *sql.Tx, site, task string, record *seoTopicAdmission) error {
	if record == nil {
		return nil
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO seo.topic_admissions
(site_id,id,topic_id,topic_revision,growth_revision,path,task_id,quota_day,timezone)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)`, site, record.ID, record.Topic, record.Version, record.Growth, record.Path, task, record.QuotaDay, record.Timezone)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE seo.optimization_opportunities SET state='planned'
WHERE (site_id,id)=($1,$2) AND state='new'`, site, record.Topic)
	return err
}

func requireTopicOwner(ctx context.Context, q seoReadRow, p *SEOTopicGrowthPolicy) error {
	var allowed bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM seo.site_memberships m JOIN seo.accounts a ON a.id=m.account_id
WHERE (m.site_id,m.account_id,m.revision)=($1,$2,$3) AND m.role='site_owner' AND m.revoked_at IS NULL AND a.status='active')`,
		p.Site, p.Owner, p.MembershipRevision).Scan(&allowed)
	if err != nil {
		return err
	}
	if !allowed {
		return ErrSEOTopicScope
	}
	return nil
}

func requireTopicEvidenceFresh(ctx context.Context, tx *sql.Tx, site, topic string, version int) error {
	var reason string
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(CASE WHEN d.next_at IS NULL THEN d.reason END,evidence.reason)
FROM seo.topic_versions v JOIN seo.topic_growth_versions p ON (p.site_id,p.revision)=(v.site_id,v.policy_revision)
LEFT JOIN seo.topic_admission_deferrals d ON (d.site_id,d.topic_id,d.topic_revision)=(v.site_id,v.topic_id,v.revision)
`+seoTopicEvidenceStatusSQL+`
WHERE (v.site_id,v.topic_id,v.revision)=($1,$2,$3)`, site, topic, version).Scan(&reason)
	if err != nil {
		return err
	}
	switch reason {
	case "":
		return nil
	case "topic_evidence_expired":
		return errSEOTopicEvidenceExpired
	case "topic_evidence_source_changed":
		return errSEOTopicEvidenceSourceChanged
	case "topic_target_already_exists":
		return ErrSEOTopicPath
	default:
		return ErrSEOTopicEvidence
	}
}

// Every post-admission writer, reviewer and publisher shares this authority
// check. An old admission stays bound to one task and cannot be repurposed.
func requireSEOTopicAdmission(ctx context.Context, tx *sql.Tx, run *SEOContentRun) error {
	if run == nil || run.TopicAdmission == "" || run.Mode != "create" || run.ReleasePolicy == nil ||
		!run.ReleasePolicy.allowsTopicPath(run.TargetPath) {
		return ErrSEOTopicScope
	}
	var revision int
	err := tx.QueryRowContext(ctx, `SELECT growth_revision FROM seo.topic_admissions
WHERE (site_id,id,task_id,path)=($1,$2,$3,$4)`, run.SiteID, run.TopicAdmission, run.TaskID, run.TargetPath).Scan(&revision)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrSEOTopicScope
	}
	if err != nil {
		return err
	}
	growth, err := readSEOTopicGrowthPolicy(ctx, tx, run.SiteID)
	if err != nil {
		return err
	}
	if growth == nil || growth.Revision != revision || !growth.Settings.AutoAdmit || growth.Settings.Language != run.Language ||
		!slices.ContainsFunc(growth.Settings.CreateRules, func(r wordpress.CreateRule) bool {
			return r.Allows(run.TargetPath, run.ReleasePolicy.CreatePermalink)
		}) {
		return ErrSEOTopicScope
	}
	return requireTopicOwner(ctx, tx, growth)
}
