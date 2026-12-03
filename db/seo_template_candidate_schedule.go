package db

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
)

type SEOTemplateImplementationDue struct {
	Policy             SEOTemplateDiscoveryPolicy
	Connection         string
	ConnectionRevision int
	Evidence           map[string]string
	SourceDigest       string
	Directory          *SEOTemplateDirectoryOperation
	DirectoryBasis     string
}

func (d *DB) DueSEOTemplateImplementation(ctx context.Context, mounted []string) ([]SEOTemplateImplementationDue, error) {
	rows, err := d.QueryContext(ctx, `SELECT p.site_id,p.revision,p.actor_id,p.membership_revision,p.settings,
c.id,c.revision,proof.versions,proof.digests
FROM seo.cms_connections c JOIN seo.sites s ON s.id=c.site_id AND s.status='active'
JOIN LATERAL (SELECT * FROM seo.template_discovery_policies WHERE site_id=c.site_id ORDER BY revision DESC LIMIT 1) p ON true
JOIN seo.site_memberships m ON (m.site_id,m.account_id,m.revision)=(p.site_id,p.actor_id,p.membership_revision)
 AND m.role='site_owner' AND m.revoked_at IS NULL
JOIN seo.accounts owner ON (owner.id,owner.status)=(m.account_id,'active')
JOIN LATERAL (
 SELECT count(*) AS routes,count(v.id) AS actual,jsonb_object_agg(selected.route,v.id) AS versions,
  jsonb_object_agg(selected.route,v.digest) AS digests
 FROM jsonb_array_elements_text(COALESCE(NULLIF(p.settings#>'{implementation,routes}','null'),'[]'::jsonb)) selected(route)
 LEFT JOIN seo.template_route_states st ON (st.site_id,st.connection_id,st.connection_revision,st.policy_revision,st.route)
  =(c.site_id,c.id,c.revision,p.revision,selected.route)
 LEFT JOIN seo.template_source_versions v ON (v.site_id,v.id)=(st.site_id,st.latest_version)
  AND st.latest_version=st.latest_confirmed_version AND v.status='resolved'
  AND v.observed_at>=statement_timestamp()-make_interval(hours=>(p.settings->>'interval_hours')::int)
) proof ON proof.routes>0 AND proof.actual=proof.routes
WHERE c.is_current AND c.status='verified' AND c.bridge_v2 AND c.site_id=ANY($1::text[])
 AND p.settings->>'enabled'='true' AND jsonb_typeof(p.settings->'implementation')='object'
 AND NOT EXISTS(SELECT 1 FROM seo.tasks t WHERE t.site_id=c.site_id AND t.state IN ('queued','running'))
 AND NOT EXISTS(SELECT 1 FROM seo.template_implementation_runs r
   WHERE r.site_id=c.site_id AND r.policy_revision=p.revision
   AND r.record->'evidence_versions'=proof.versions)
ORDER BY p.created_at,c.site_id LIMIT 12`, mounted)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SEOTemplateImplementationDue
	for rows.Next() {
		var v SEOTemplateImplementationDue
		var settings, evidence, digest []byte
		if err := rows.Scan(&v.Policy.Site, &v.Policy.Revision, &v.Policy.Owner, &v.Policy.MembershipRevision, &settings,
			&v.Connection, &v.ConnectionRevision, &evidence, &digest); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(settings, &v.Policy.Settings); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(evidence, &v.Evidence); err != nil {
			return nil, err
		}
		var versions map[string]string
		if err := json.Unmarshal(digest, &versions); err != nil {
			return nil, err
		}
		ordered := make([]string, 0, len(versions))
		for route, hash := range versions {
			ordered = append(ordered, route+"="+hash)
		}
		sort.Strings(ordered)
		raw, err := json.Marshal(ordered)
		if err != nil {
			return nil, err
		}
		v.SourceDigest = seoDigest(raw)
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	directory, err := d.dueSEOTemplateDirectory(ctx, mounted)
	return append(out, directory...), err
}

func (v SEOTemplateImplementationDue) IdempotencyKey(source string) string {
	// Within a collection cycle, the same source only produces one task.
	// Recapture is a different cycle, even when its effective bytes match.
	cycle, _ := json.Marshal(v.Evidence)
	return "template-candidate-" + seoDigest([]byte(fmt.Sprintf("%d:%s:%s:%s", v.Policy.Revision, v.SourceDigest, source, seoDigest(cycle))))
}

func (v SEOTemplateImplementationDue) Paths() []string {
	if v.Policy.Settings.Implementation == nil {
		return nil
	}
	return slices.Clone(v.Policy.Settings.Implementation.Files)
}
