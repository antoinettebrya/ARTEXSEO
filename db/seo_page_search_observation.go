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
)

const seoPageSearchDecline = "search_clicks_declined"

type seoPageSearchComparison struct {
	Current  SEOPageSearchEvidence `json:"current"`
	Previous SEOPageSearchEvidence `json:"previous"`
}

func seoPageSearchComparable(windows []SEOPageSearchEvidence) (seoPageSearchComparison, bool) {
	if len(windows) < 2 {
		return seoPageSearchComparison{}, false
	}
	current := windows[0]
	start, a := time.Parse(time.DateOnly, current.From)
	end, b := time.Parse(time.DateOnly, current.Through)
	if a != nil || b != nil || end.Sub(start) != 6*24*time.Hour || current.Days != 7 || current.Property == "" {
		return seoPageSearchComparison{}, false
	}
	from, through := start.AddDate(0, 0, -7).Format(time.DateOnly), start.AddDate(0, 0, -1).Format(time.DateOnly)
	for _, previous := range windows[1:] {
		if previous.From == from && previous.Through == through && previous.Property == current.Property && previous.Days == 7 {
			return seoPageSearchComparison{Current: current, Previous: previous}, true
		}
	}
	return seoPageSearchComparison{}, false
}

func (p seoPageSearchComparison) declined() bool {
	return p.Current.Impressions >= 100 && p.Previous.Impressions >= 100 && p.Previous.Clicks >= 20 &&
		p.Current.Clicks*4 <= p.Previous.Clicks*3
}

func (p seoPageSearchComparison) basis() string {
	// The Page aggregation and measurement fields match those used for admission.
	// Archive identifiers and collection timestamps are provenance only.
	return seoDigest([]byte(fmt.Sprintf("gsc-page-comparison@1\n%s\n%s\n%s\n%d\n%d\n%d\n%s\n%s\n%d\n%d\n%d",
		p.Current.Property, p.Current.From, p.Current.Through, p.Current.Days, p.Current.Clicks, p.Current.Impressions,
		p.Previous.From, p.Previous.Through, p.Previous.Days, p.Previous.Clicks, p.Previous.Impressions)))
}

type seoPageSearchObservation struct {
	Operation string `json:"operation_id"`
	Status    string `json:"status"`
	From      string `json:"comparison_not_before"`
	Basis     string `json:"basis_hash"`
}

type seoPageSearchScope struct {
	site, connection, remote, kind, path string
	objectID                             int64
}

func (s seoPageSearchScope) observation(ctx context.Context, q seoReadRow, property string) (*seoPageSearchObservation, error) {
	var o seoPageSearchObservation
	err := q.QueryRowContext(ctx, `SELECT o.operation_id,o.basis_hash,GREATEST(o.compare_from,
 COALESCE((SELECT ((r.evidence->>'restored_at')::timestamptz AT TIME ZONE 'America/Los_Angeles')::date+1
 FROM seo.page_search_observation_resolutions r WHERE (r.site_id,r.operation_id,r.status)=(o.site_id,o.operation_id,'rolled_back')),o.compare_from))::text,
 COALESCE((SELECT r.status FROM seo.page_search_observation_resolutions r WHERE (r.site_id,r.operation_id)=(o.site_id,o.operation_id)
 ORDER BY r.observed_at DESC LIMIT 1),'pending')
FROM seo.page_search_observations o WHERE (o.site_id,o.connection_id,o.remote_identity,o.object_type,o.object_id,o.path,o.property)=($1,$2,$3,$4,$5,$6,$7)
ORDER BY o.published_at DESC,o.operation_id DESC LIMIT 1`,
		s.site, s.connection, s.remote, s.kind, s.objectID, s.path, property).
		Scan(&o.Operation, &o.Basis, &o.From, &o.Status)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return &o, err
}

func (o seoPageSearchObservation) allows(p seoPageSearchComparison) bool {
	return p.Previous.From >= o.From && p.basis() != o.Basis
}

func (x *SEOBridgeTx) assessSEOPageSearch(work SEOPageCatalogWork, asset SEOPageAsset, windows []SEOPageSearchEvidence) (bool, *seoPageSearchObservation, error) {
	p, comparable := seoPageSearchComparable(windows)
	source, err := readSearchSource(x.ctx, x.q, x.Site.ID, "gsc")
	if err != nil || source == nil || !source.Enabled {
		return false, nil, err
	}
	c := work.Connection
	scope := seoPageSearchScope{c.Site, c.ID, c.Remote, asset.Kind, asset.Path, asset.ID}
	o, err := scope.observation(x.ctx, x.q, source.Settings.Property)
	if err != nil || o == nil {
		return comparable && p.declined(), nil, err
	}
	if !comparable || !o.allows(p) {
		return false, o, nil
	}
	if o.Status == "pending" {
		o.Status = "reassessed_no_decline"
		if p.declined() {
			o.Status = "reassessed_decline"
		}
		raw, err := json.Marshal(struct {
			Basis   string                  `json:"basis_hash"`
			Windows seoPageSearchComparison `json:"windows"`
		}{p.basis(), p})
		if err != nil {
			return false, nil, err
		}
		if _, err := x.q.ExecContext(x.ctx, `INSERT INTO seo.page_search_observation_resolutions (site_id,operation_id,status,evidence)
VALUES($1,$2,$3,$4) ON CONFLICT DO NOTHING`, c.Site, o.Operation, o.Status, raw); err != nil {
			return false, nil, err
		}
	}
	return p.declined(), o, nil
}

func (x *SEOBridgeTx) rememberSEOPageSearchObservation(op *SEOReleaseExecution, object wordpress.ReleaseObject, published time.Time, admission SEOPageUpdateAdmission) error {
	g := op.Command.Grant
	if g.Action == wordpress.RestoreRelease {
		_, err := x.q.ExecContext(x.ctx, `INSERT INTO seo.page_search_observation_resolutions(site_id,operation_id,status,evidence)
SELECT site_id,operation_id,'rolled_back',jsonb_build_object('restore_operation_id',$3::text,'version',$4::text,'restored_at',$5::timestamptz)
FROM seo.page_search_observations WHERE (site_id,operation_id)=($1,$2)
ON CONFLICT DO NOTHING`, g.Site, op.Command.Parent, g.ID, object.Version, published)
		return err
	}
	if !slices.Contains(admission.Reasons, seoPageSearchDecline) {
		return nil
	}
	var proof struct {
		Search []SEOPageSearchEvidence `json:"search_archives"`
	}
	if err := json.Unmarshal(admission.Evidence, &proof); err != nil {
		return err
	}
	p, ok := seoPageSearchComparable(proof.Search)
	if !ok || !p.declined() {
		return ErrSEOBridgeState
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	_, err = x.q.ExecContext(x.ctx, `INSERT INTO seo.page_search_observations
(site_id,operation_id,connection_id,remote_identity,object_type,object_id,path,property,policy_revision,object_version,published_at,compare_from,basis_hash,windows)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)
ON CONFLICT DO NOTHING`, g.Site, g.ID, g.Connection, g.Remote, object.Kind, object.ID, op.Command.Path, p.Current.Property,
		admission.PolicyRevision, object.Version, published, searchPacificDay(published).AddDate(0, 0, 1).Format(time.DateOnly), p.basis(), raw)
	return err
}

// The callers hold the site lock used for catalog, policy and deployment writes.
// Each terminal event keeps the original window and release evidence intact.
func (x *SEOBridgeTx) closeSEOPageSearchObservations(status, predicate string, args ...any) error {
	values := []any{x.Site.ID, status}
	values = append(values, args...)
	_, err := x.q.ExecContext(x.ctx, `INSERT INTO seo.page_search_observation_resolutions(site_id,operation_id,status,evidence)
SELECT o.site_id,o.operation_id,$2,'{}'::jsonb FROM seo.page_search_observations o
WHERE o.site_id=$1 AND NOT EXISTS (SELECT 1 FROM seo.page_search_observation_resolutions r
 WHERE (r.site_id,r.operation_id)=(o.site_id,o.operation_id)) AND (`+predicate+`)
ON CONFLICT DO NOTHING`, values...)
	return err
}

func scheduleSEOPageSearchReassessment(ctx context.Context, tx *sql.Tx, site, archive string) error {
	// There is no separate monitoring job. A comparable GSC arrival can pull
	// forward the normal catalog check while the site task is still serialized.
	_, err := tx.ExecContext(ctx, `UPDATE seo.page_assets p SET next_due_at=LEAST(p.next_due_at,clock_timestamp())
FROM seo.page_search_observations o JOIN seo.search_archive_versions a ON a.site_id=o.site_id
WHERE a.site_id=$1 AND a.id=$2
 AND (p.site_id,p.connection_id,p.object_type,p.object_id,p.path)=(o.site_id,o.connection_id,o.object_type,o.object_id,o.path)
 AND p.asset_state='published' AND a.version->>'property'=o.property AND a.version->>'complete'='true'
 AND COALESCE(a.version->>'first_incomplete_date','')='' AND a.version->>'url_aggregation'='byPage'
 AND (a.requested->>'start_date')::date>=o.compare_from
 AND (a.requested->>'end_date')::date-(a.requested->>'start_date')::date=6
 AND EXISTS (SELECT 1 FROM jsonb_array_elements(a.version->'url_rows') row WHERE row->>'page'=p.url)
 AND NOT EXISTS (SELECT 1 FROM seo.page_search_observation_resolutions r WHERE (r.site_id,r.operation_id)=(o.site_id,o.operation_id))`,
		site, archive)
	return err
}
