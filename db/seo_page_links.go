package db

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"

	"github.com/Autumn-27/artex/internal/wordpress"
)

type SEOPageLinkTarget struct {
	Path      string `json:"path"`
	Canonical string `json:"canonical"`
	Kind      string `json:"object_type,omitempty"`
	ObjectID  int64  `json:"object_id,omitempty"`
	Status    string `json:"status"`
	Title     string `json:"title"`
	Evidence  string `json:"evidence_version"`
	Version   string `json:"remote_version,omitempty"`
}

// Only bind targets whose own current object version has a successful public
// observation. A conflicting canonical or noindex excludes the reference.
const eligibleSEOPageLinks = `FROM seo.page_assets a
JOIN LATERAL (SELECT obs.evidence#>>'{public_page,canonical}' AS canonical,
 obs.evidence#>>'{public_page,final_url}' AS final_url,
 obs.evidence#>>'{public_page,http_status}' AS status,obs.evidence#>>'{public_page,noindex}' AS noindex,
 COALESCE(obs.evidence_version,obs.task_id) AS version_id
 FROM seo.page_check_observations obs
 WHERE (obs.site_id,obs.connection_id,obs.object_type,obs.object_id,obs.remote_version)=
 (a.site_id,a.connection_id,a.object_type,a.object_id,a.remote_version)
 AND obs.observed_at>=statement_timestamp()-make_interval(hours=>$4)
 ORDER BY obs.observed_at DESC LIMIT 1) proof ON true
WHERE (a.site_id,a.connection_id)=($1,$2) AND a.path<>$3 AND a.asset_state='published'
AND proof.status='200' AND proof.final_url=a.url AND COALESCE(NULLIF(proof.canonical,''),a.url)=a.url
AND COALESCE(proof.noindex,'false')='false'`

func selectSEOPageLinks(ctx context.Context, tx *sql.Tx, site, connection, path, title string, freshness int) ([]SEOPageLinkTarget, error) {
	rows, err := tx.QueryContext(ctx, `SELECT a.path,a.url,a.object_type,a.object_id,a.asset_state,left(a.title,120),proof.version_id,a.remote_version
`+eligibleSEOPageLinks, site, connection, path, freshness)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	terms := seoTopicTerms(title + " " + path)
	terms = terms[:min(len(terms), 48)]
	var matches []seoTopicCoverageHit[SEOPageLinkTarget]
	for rows.Next() {
		var target SEOPageLinkTarget
		if err := rows.Scan(&target.Path, &target.Canonical, &target.Kind, &target.ObjectID, &target.Status, &target.Title, &target.Evidence, &target.Version); err != nil {
			return nil, err
		}
		if !wordpress.ValidManagedReleasePath(target.Kind, target.Path) {
			continue
		}
		searchable := seoTopicKeywordKey(target.Title + " " + target.Path)
		score := 0
		for _, term := range terms {
			if strings.Contains(searchable, term) {
				score += 5
			}
		}
		matches = addSEOTopicCoverage(matches, target.Path, target, score, 4)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return projectSEOTopicCoverage([][]seoTopicCoverageHit[SEOPageLinkTarget]{matches}, 4), nil
}

func modelSEOPageLinks(targets []SEOPageLinkTarget) []SEOPageLinkTarget {
	if len(targets) == 0 {
		return nil
	}
	refs := slices.Clone(targets)
	for i := range refs {
		refs[i].Kind, refs[i].ObjectID, refs[i].Version = "", 0, ""
	}
	return refs
}

func (x *SEOReleaseTx) CheckManagedLinkTargets(paths []string) ([]SEOPageLinkTarget, error) {
	r := x.run.PageUpdate
	if r == nil {
		return nil, ErrSEOReleaseAuthority
	}
	if len(paths) == 0 {
		return nil, nil
	}
	policy, err := readSEOPagePolicy(x.ctx, x.q, r.Site)
	if err != nil {
		return nil, err
	}
	if policy == nil || policy.Revision != r.PolicyRevision {
		return nil, ErrSEOPageUpdateStale
	}
	var targets []SEOPageLinkTarget
	for _, path := range paths {
		index := slices.IndexFunc(r.LinkTargets, func(target SEOPageLinkTarget) bool { return target.Path == path })
		if index < 0 {
			return nil, ErrSEOPageUpdateStale
		}
		target := r.LinkTargets[index]
		var version string
		err := x.q.QueryRowContext(x.ctx, `SELECT proof.version_id `+eligibleSEOPageLinks+`
 AND (a.path,a.url,a.object_type,a.object_id,a.remote_version)=($5,$6,$7,$8,$9) FOR SHARE OF a`,
			r.Site, r.Connection, r.Path, policy.Settings.EvidenceMaxHours, path, target.Canonical, target.Kind, target.ObjectID, target.Version).Scan(&version)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrSEOPageUpdateStale
		}
		if err != nil {
			return nil, err
		}
		targets = append(targets, target)
	}
	return targets, nil
}
