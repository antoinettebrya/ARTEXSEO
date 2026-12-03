package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
)

func requireSEOPageUpdateEvidence(ctx context.Context, tx *sql.Tx, r *SEOPageUpdateAdmission, p *SEOPageOperationPolicy) error {
	needsTopic := slices.Contains(r.Reasons, "topic_update_existing")
	needsSearch := slices.Contains(r.Reasons, seoPageSearchDecline)
	if !needsTopic && !needsSearch {
		return nil
	}
	var proof struct {
		Topics []SEOPageTopicEvidence  `json:"topics"`
		Search []SEOPageSearchEvidence `json:"search_archives"`
	}
	if err := json.Unmarshal(r.Evidence, &proof); err != nil {
		return err
	}
	if needsTopic {
		if err := requireSEOPageTopicProof(ctx, tx, r, p.Settings.EvidenceMaxHours, proof.Topics); err != nil {
			return err
		}
	}
	if needsSearch {
		return requireSEOPageSearchProof(ctx, tx, r, p.Settings.EvidenceMaxHours, proof.Search)
	}
	return nil
}

func requireSEOPageTopicProof(ctx context.Context, tx *sql.Tx, r *SEOPageUpdateAdmission, freshness int, topics []SEOPageTopicEvidence) error {
	growth, err := readSEOTopicGrowthPolicy(ctx, tx, r.Site)
	if err != nil {
		return err
	}
	if growth == nil || !growth.Settings.AutoDiscover || len(topics) == 0 {
		return ErrSEOPageUpdateStale
	}
	if err := growth.currentOwner(ctx, tx); err != nil {
		if errors.Is(err, ErrSEOAutonomousPolicy) {
			return ErrSEOPageUpdateStale
		}
		return err
	}
	keys := make([]string, 0, len(topics))
	for _, topic := range topics {
		var verified bool
		err := tx.QueryRowContext(ctx, `SELECT EXISTS (
 SELECT 1 FROM seo.topic_versions v JOIN seo.optimization_opportunities o ON (o.site_id,o.id,o.revision)=(v.site_id,v.topic_id,v.revision)
 WHERE (v.site_id,v.topic_id,v.revision,v.policy_revision)=($1,$2,$3,$4) AND o.state='new'
 AND v.qa_outcome='approved' AND v.recommendation='update_existing' AND v.record#>'{qa,coverage_paths}' ? $5
 AND v.created_at BETWEEN statement_timestamp()-make_interval(hours=>$6) AND statement_timestamp()
 AND NOT EXISTS (
   SELECT 1 FROM seo.topic_version_evidence e JOIN seo.search_archive_versions a ON (a.site_id,a.id)=(e.site_id,e.archive_id)
   JOIN seo.search_source_versions src ON (src.site_id,src.source,src.revision)=(a.site_id,a.source,a.revision)
   WHERE (e.site_id,e.topic_id,e.topic_revision)=(v.site_id,v.topic_id,v.revision)
     AND (NOT src.enabled OR NOT EXISTS (
       SELECT 1 FROM seo.site_memberships m JOIN seo.accounts account ON account.id=m.account_id
       WHERE (m.site_id,m.account_id,m.revision)=(src.site_id,src.owner_id,src.membership_revision)
        AND m.role='site_owner' AND m.revoked_at IS NULL AND account.status='active'
       FOR SHARE OF m,account
     ))
 )
)`, r.Site, topic.ID, topic.Revision, growth.Revision, r.Path, freshness).Scan(&verified)
		if err != nil {
			return err
		}
		if !verified || slices.Contains(keys, topic.ID) {
			return ErrSEOPageUpdateStale
		}
		keys = append(keys, topic.ID)
		if err := requireTopicEvidenceFresh(ctx, tx, r.Site, topic.ID, topic.Revision); err != nil {
			if errors.Is(err, ErrSEOTopicEvidence) || errors.Is(err, ErrSEOTopicScope) || errors.Is(err, sql.ErrNoRows) {
				return ErrSEOPageUpdateStale
			}
			return err
		}
	}
	return nil
}

func requireSEOPageSearchProof(ctx context.Context, tx *sql.Tx, r *SEOPageUpdateAdmission, freshness int, windows []SEOPageSearchEvidence) error {
	source, err := readSearchSource(ctx, tx, r.Site, "gsc")
	if err != nil {
		return err
	}
	if source == nil || !source.Enabled || !seoPageSearchDeclined(windows) {
		return ErrSEOPageUpdateStale
	}
	var account string
	err = tx.QueryRowContext(ctx, `SELECT a.id FROM seo.site_memberships m JOIN seo.accounts a ON a.id=m.account_id
WHERE (m.site_id,m.account_id,m.revision)=($1,$2,$3) AND m.role='site_owner' AND m.revoked_at IS NULL AND a.status='active'
FOR SHARE OF m,a`, r.Site, source.owner, source.membership).Scan(&account)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrSEOPageUpdateStale
	}
	if err != nil {
		return err
	}
	valid := make([]SEOPageSearchEvidence, 0, len(windows))
	for _, window := range windows {
		if window.Property != source.Settings.Property {
			continue
		}
		var matched bool
		err := tx.QueryRowContext(ctx, `SELECT EXISTS (
 SELECT 1 FROM seo.search_archive_versions a JOIN seo.sites s ON s.id=a.site_id
 WHERE a.site_id=$1 AND a.id=$2 AND a.source='gsc' AND a.kind='search_analytics' AND a.status='ready' AND a.revision=$3
 AND a.captured_at BETWEEN statement_timestamp()-make_interval(hours=>$4) AND statement_timestamp()
 AND a.requested->>'start_date'=$5 AND a.requested->>'end_date'=$6
 AND (a.requested->'paths' ? $7 OR a.requested->>'site_research'='true')
 AND a.version->>'property'=$8 AND a.version->>'complete'='true'
 AND COALESCE(a.version->>'first_incomplete_date','')='' AND a.version->>'url_aggregation'='byPage'
 AND EXISTS(SELECT 1 FROM jsonb_array_elements(COALESCE(a.version->'url_rows','[]'::jsonb)) row WHERE row->>'page'=s.origin||$7)
)`, r.Site, window.ID, source.Revision, freshness, window.From, window.Through, r.Path, source.Settings.Property).Scan(&matched)
		if err != nil {
			return err
		}
		if matched {
			valid = append(valid, window)
		}
	}
	pair, comparable := seoPageSearchComparable(valid)
	if len(valid) == 0 || valid[0].ID != windows[0].ID || !comparable || !pair.declined() {
		return ErrSEOPageUpdateStale
	}
	scope := seoPageSearchScope{r.Site, r.Connection, r.Remote, r.Kind, r.Path, r.ObjectID}
	if scope.connection == "" || scope.remote == "" || scope.objectID <= 0 {
		return ErrSEOPageUpdateStale
	}
	o, err := scope.observation(ctx, tx, pair.Current.Property)
	if err != nil {
		return err
	}
	if o != nil && !o.allows(pair) {
		return ErrSEOPageUpdateStale
	}
	return nil
}
