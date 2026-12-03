package db

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"unicode"
)

type seoTopicMatch struct {
	candidate SEOTopicCandidate
	phrases   []string
	terms     []string
}

func seoTopicTerms(s string) []string {
	var terms []string
	for _, word := range strings.Fields(seoTopicKeywordKey(s)) {
		letters := []rune(word)
		for i, letter := range letters {
			if unicode.Is(unicode.Han, letter) && i+1 < len(letters) && unicode.Is(unicode.Han, letters[i+1]) {
				terms = append(terms, string(letters[i:i+2]))
			}
		}
		if len(letters) >= 3 {
			terms = append(terms, word)
		}
	}
	slices.Sort(terms)
	return slices.Compact(terms)
}

var seoTopicIntentTerms = map[string][]string{
	"informational": {"指南", "教程", "原理", "怎么", "guide", "how", "tutorial"},
	"commercial":    {"比较", "评测", "选购", "compare", "review", "best"},
	"transactional": {"购买", "价格", "下单", "buy", "price", "order"},
	"navigational":  {"首页", "入口", "官网", "home", "official"},
}

func (m seoTopicMatch) score(path, subject, context, intent string) int {
	if path != "" && (m.candidate.Path != "" && strings.TrimSuffix(path, "/") == strings.TrimSuffix(m.candidate.Path, "/") ||
		slices.Contains(m.candidate.CoveragePaths, path)) {
		return 1000
	}
	primary := seoTopicKeywordKey(path + " " + subject)
	secondary := seoTopicKeywordKey(context)
	score := 0
	for _, phrase := range m.phrases {
		switch {
		case strings.Contains(primary, phrase):
			score += 35
		case strings.Contains(secondary, phrase):
			score += 16
		}
	}
	for _, term := range m.terms {
		switch {
		case strings.Contains(primary, term):
			score += 5
		case strings.Contains(secondary, term):
			score += 2
		}
	}
	if score == 0 {
		return 0
	}
	if intent == m.candidate.Intent || slices.ContainsFunc(seoTopicIntentTerms[m.candidate.Intent], func(term string) bool {
		return strings.Contains(primary, term)
	}) {
		score += 4
	}
	return score
}

type seoTopicCoverageHit[T any] struct {
	key   string
	value T
	score int
}

func addSEOTopicCoverage[T any](hits []seoTopicCoverageHit[T], key string, value T, score, limit int) []seoTopicCoverageHit[T] {
	if score == 0 || len(hits) == limit && (score < hits[limit-1].score ||
		score == hits[limit-1].score && key > hits[limit-1].key) {
		return hits
	}
	hits = append(hits, seoTopicCoverageHit[T]{key: key, value: value, score: score})
	slices.SortFunc(hits, func(a, b seoTopicCoverageHit[T]) int {
		if a.score != b.score {
			return b.score - a.score
		}
		return strings.Compare(a.key, b.key)
	})
	return hits[:min(len(hits), limit)]
}

func projectSEOTopicCoverage[T any](lists [][]seoTopicCoverageHit[T], limit int) []T {
	out := make([]T, 0, limit)
	seen := map[string]bool{}
	for rank := range limit {
		for _, hits := range lists {
			if rank >= len(hits) || seen[hits[rank].key] {
				continue
			}
			hit := hits[rank]
			seen[hit.key] = true
			out = append(out, hit.value)
			if len(out) == limit {
				return out
			}
		}
	}
	return out
}

// Match every candidate against the site's directory before freezing the QA
// input. Keep each candidate represented even when another produces many matches.
func (d *DB) RankSEOTopicCoverage(ctx context.Context, site string, input *SEOTopicInput) error {
	input.KnownPages, input.Neighbors = []SEOTopicPage{}, []SEOTopicNeighbor{}
	if len(input.Candidates) == 0 {
		return nil
	}
	matches := make([]seoTopicMatch, 0, len(input.Candidates))
	for _, candidate := range input.Candidates {
		matches = append(matches, seoTopicMatch{candidate: candidate, phrases: topicKeywordKeys(candidate),
			terms: seoTopicTerms(candidate.Keyword + " " + strings.Join(candidate.LongTails, " ") + " " + candidate.Title + " " + candidate.Relevance)})
	}
	pages := make([][]seoTopicCoverageHit[SEOTopicPage], len(matches))
	rows, err := d.QueryContext(ctx, `SELECT DISTINCT ON (path) path,title,context,state FROM (
 SELECT a.path,left(a.title,60) AS title,
   left(COALESCE(v.record#>>'{content,metadata,description}',v.record#>>'{signals,description}',''),72) AS context,
   CASE WHEN a.managed_source<>'' THEN 'managed' ELSE 'published' END AS state,0 AS priority
 FROM seo.page_assets a JOIN seo.cms_connections c ON (c.site_id,c.id)=(a.site_id,a.connection_id)
 LEFT JOIN seo.page_versions v ON (v.site_id,v.id)=(a.site_id,a.evidence_version)
 WHERE a.site_id=$1 AND a.asset_state='published' AND c.is_current AND c.status='verified'
 UNION ALL
 SELECT CASE WHEN left(p.url_key,length(s.origin)+1)=s.origin||'/' THEN substr(p.url_key,length(s.origin)+1) ELSE p.url_key END path,
   left(COALESCE(v.record#>>'{signals,title}',v.record#>>'{content,metadata,title}',''),60) title,
   left(concat_ws(' ',v.record#>>'{signals,heading}',COALESCE(v.record#>>'{signals,description}',v.record#>>'{content,metadata,description}')),72) context,
   'captured'::text state,1 priority
 FROM seo.pages p JOIN seo.sites s ON s.id=p.site_id
 LEFT JOIN seo.page_versions v ON (v.site_id,v.id)=(p.site_id,p.latest_version_id) WHERE p.site_id=$1
 UNION ALL SELECT o.source_path,'','','managed',2 FROM seo.cms_objects o
 JOIN seo.cms_connections c ON (c.site_id,c.id,c.remote_identity)=(o.site_id,o.connection_id,o.remote_identity)
 WHERE o.site_id=$1 AND o.object_type IN ('post','page') AND c.is_current
 UNION ALL SELECT r.target_path,COALESCE(left(t.record->>'goal',60),''),'','in_production',3 FROM seo.autonomous_content_runs r
 JOIN seo.tasks t ON (t.site_id,t.id)=(r.site_id,r.task_id)
 WHERE r.site_id=$1 AND t.state IN ('queued','running','completed')
 UNION ALL SELECT page,'','','registered',4 FROM seo.sites s
 JOIN seo.site_profile_versions p ON (p.site_id,p.version)=(s.id,s.current_profile_version)
 CROSS JOIN LATERAL jsonb_array_elements_text(COALESCE(NULLIF(p.record->'pages','null'::jsonb),'[]'::jsonb)) page
 WHERE s.id=$1
) directory WHERE left(path,1)='/' AND left(path,2)<>'//' ORDER BY path,priority,title NULLS LAST`, site)
	if err != nil {
		return err
	}
	for rows.Next() {
		var page SEOTopicPage
		if err := rows.Scan(&page.Path, &page.Title, &page.Context, &page.State); err != nil {
			rows.Close()
			return err
		}
		for n, match := range matches {
			pages[n] = addSEOTopicCoverage(pages[n], page.Path, page, match.score(page.Path, page.Title, page.Context, ""), 4)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	input.KnownPages = projectSEOTopicCoverage(pages, 12)
	neighbors := make([][]seoTopicCoverageHit[SEOTopicNeighbor], len(matches))
	rows, err = d.QueryContext(ctx, `SELECT o.id,o.state,COALESCE(o.record#>>'{candidate,keyword}',''),
 COALESCE(o.record#>>'{candidate,intent}',''),COALESCE(o.record#>>'{candidate,title}',''),
 COALESCE(o.record#>>'{candidate,suggested_path}',''),
 COALESCE(o.record#>'{candidate,long_tail_cluster}','[]'::jsonb),
 COALESCE(CASE WHEN d.next_at IS NULL THEN d.reason END,o.record#>>'{admission_decision,reason}','')
FROM seo.optimization_opportunities o
LEFT JOIN seo.topic_admission_deferrals d ON (d.site_id,d.topic_id,d.topic_revision)=(o.site_id,o.id,o.revision)
WHERE o.site_id=$1 AND o.rule='topic' AND o.state<>'dismissed' AND o.record->>'language'=$2 AND o.record->>'market'=$3`,
		site, input.Growth.Language, input.Growth.Market)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var topic SEOTopicNeighbor
		var title, reason string
		var longTails []byte
		if err := rows.Scan(&topic.ID, &topic.State, &topic.Keyword, &topic.Intent, &title, &topic.Path, &longTails, &reason); err != nil {
			return err
		}
		if err := json.Unmarshal(longTails, &topic.LongTails); err != nil {
			return err
		}
		subject := topic.Keyword + " " + title
		context := strings.Join(topic.LongTails, " ")
		topic.LongTails = topic.LongTails[:min(len(topic.LongTails), 2)]
		for n, match := range matches {
			// A non-admitted candidate can be reviewed in a new immutable
			// version while aliases still resolve to the original Topic ID.
			if topic.State == "new" && seoTopicNeedsRecheck(reason) && slices.Contains(match.phrases, seoTopicKeywordKey(topic.Keyword)) {
				continue
			}
			neighbors[n] = addSEOTopicCoverage(neighbors[n], topic.ID, topic,
				match.score(topic.Path, subject, context, topic.Intent), 4)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	input.Neighbors = projectSEOTopicCoverage(neighbors, 8)
	return nil
}
