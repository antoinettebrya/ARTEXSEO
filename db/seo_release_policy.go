package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/Autumn-27/artex/internal/wordpress"
	"github.com/google/uuid"
)

const (
	SEOReleaseStage      = "release"
	SEOMonitorStage      = "monitor"
	seoHostStageContract = 4

	SEOAIQualityCompletion = "quality_completion"
	SEOAIEnforceBudget     = "budget_limited"
)

func isSEOHostStage(kind string) bool {
	return kind == SEOReleaseStage || kind == SEOMonitorStage || kind == SEOImageStage || kind == SEOSearchStage || kind == SEOPageCatalogStage || kind == SEOTemplatePreviewStage || kind == SEOTemplateVisualStage || kind == SEOTemplatePublishStage
}

var ErrSEOReleaseAuthority = errors.New("autonomous release authority changed or is disabled")

type SEOReleaseSettings struct {
	SEOAdapter        string                 `json:"seo_adapter,omitempty"`
	SEOAdapterVersion string                 `json:"seo_adapter_version,omitempty"`
	Enabled           bool                   `json:"auto_publish_enabled"`
	Types             []string               `json:"allowed_post_types"`
	Paths             []string               `json:"allowed_paths"`
	CreateRules       []wordpress.CreateRule `json:"create_rules,omitempty"`
	CreatePermalink   string                 `json:"create_permalink,omitempty"`
	Actions           []string               `json:"allowed_actions"`
	Statuses          []string               `json:"allowed_statuses"`
	DailyPublishes    int                    `json:"max_daily_publishes"`
	DailyUpdates      int                    `json:"max_daily_updates"`
	DailyOperations   int                    `json:"max_daily_operations"`
	TaskTokens        int64                  `json:"max_task_tokens"`
	DailyTokens       int64                  `json:"max_daily_tokens"`
	DailyCost         int64                  `json:"max_daily_cost"`
	AICostMode        string                 `json:"ai_cost_mode,omitempty"`
	FinalQA           bool                   `json:"require_final_qa"`
	IndependentModels bool                   `json:"require_independent_models"`
	Readback          bool                   `json:"require_readback"`
	Rollback          bool                   `json:"rollback_if_unchanged"`
	MonitorHours      []int                  `json:"monitor_intervals_hours"`
	Replan            bool                   `json:"auto_replan_enabled"`
	Images            *SEOImagePolicy        `json:"images,omitempty"`
}

type SEOReleasePolicy struct {
	ID                 string    `json:"policy_id"`
	Site               string    `json:"site_id"`
	Revision           int       `json:"revision"`
	AuthorityRevision  int       `json:"authority_revision,omitempty"`
	Owner              string    `json:"actor_id"`
	MembershipRevision int       `json:"membership_revision"`
	Created            time.Time `json:"created_at"`
	SEOReleaseSettings `json:"settings"`
}

type SEOReleasePolicyChange struct {
	Revision int                `json:"expected_revision"`
	Settings SEOReleaseSettings `json:"settings"`
}

func readSEOReleasePolicy(ctx context.Context, q seoReadRow, site string) (*SEOReleasePolicy, error) {
	p := SEOReleasePolicy{Site: site}
	var raw []byte
	err := q.QueryRowContext(ctx, `SELECT id,revision,COALESCE(authority_revision,revision),actor_id,membership_revision,created_at,settings
FROM seo.release_policy_versions WHERE site_id=$1 ORDER BY revision DESC LIMIT 1`, site).
		Scan(&p.ID, &p.Revision, &p.AuthorityRevision, &p.Owner, &p.MembershipRevision, &p.Created, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &p.SEOReleaseSettings); err != nil {
		return nil, err
	}
	// Apply the current default to site settings used for new tasks. Older
	// task snapshots are decoded directly and retain the legacy budget gate.
	if p.Enabled && p.AICostMode == "" {
		p.AICostMode = SEOAIQualityCompletion
	}
	return &p, nil
}

func (x *SEOBridgeTx) ReleasePolicy() (*SEOReleasePolicy, error) {
	return readSEOReleasePolicy(x.ctx, x.q, x.Site.ID)
}

func (p *SEOReleasePolicy) EffectiveAuthorityRevision() int {
	if p.AuthorityRevision != 0 {
		return p.AuthorityRevision
	}
	return p.Revision
}

func (p *SEOReleasePolicy) SameAuthority(id string, revision int) bool {
	return p != nil && p.Enabled && p.ID == id && revision > 0 && p.EffectiveAuthorityRevision() == revision
}

func (p *SEOReleasePolicy) Authorizes(frozen *SEOReleasePolicy) bool {
	return frozen != nil && frozen.Enabled && p.SameAuthority(frozen.ID, frozen.EffectiveAuthorityRevision()) &&
		p.Site == frozen.Site && p.Owner == frozen.Owner && p.MembershipRevision == frozen.MembershipRevision
}

// BlocksAICost preserves the monetary gates for policies and task snapshots
// saved before the quality/completion mode was introduced.
func (s SEOReleaseSettings) BlocksAICost() bool {
	return s.AICostMode != SEOAIQualityCompletion
}

func validSEOReleaseSettings(s SEOReleaseSettings, paths []string) bool {
	if !s.Enabled {
		return true
	}
	blocksCost := s.BlocksAICost()
	if (s.SEOAdapter == "") != (s.SEOAdapterVersion == "") ||
		s.SEOAdapter != "" && (s.SEOAdapter != wordpress.BridgeNativeSEO || !wordpress.ValidHash(s.SEOAdapterVersion)) {
		return false
	}
	if (s.AICostMode != "" && s.AICostMode != SEOAIQualityCompletion && s.AICostMode != SEOAIEnforceBudget) ||
		!s.Images.valid(blocksCost) || !s.FinalQA || !s.IndependentModels || !s.Readback || !slices.Equal(s.Types, []string{"post"}) ||
		!slices.Equal(s.Statuses, []string{"publish"}) || len(s.Paths)+len(s.CreateRules) == 0 || !validSEOSitePaths(s.Paths) ||
		len(s.Actions) < 1 || len(s.Actions) > 2 || s.DailyOperations < 1 || s.DailyOperations > 120 ||
		s.DailyPublishes < 0 || s.DailyPublishes > s.DailyOperations ||
		s.DailyUpdates < 0 || s.DailyUpdates > s.DailyOperations ||
		s.TaskTokens < 2048 || s.TaskTokens > 300000 || s.DailyTokens < s.TaskTokens || s.DailyTokens > 10000000 ||
		s.DailyCost < 0 || s.DailyCost > 1000000000 || blocksCost && s.DailyCost == 0 || len(s.MonitorHours) > 3 {
		return false
	}
	for _, p := range s.Paths {
		if !wordpress.ValidReleasePath(p) || !slices.Contains(paths, p) {
			return false
		}
	}
	if len(s.CreateRules) > 8 || (len(s.CreateRules) == 0) != (s.CreatePermalink == "") ||
		len(s.CreateRules) > 0 && !slices.Contains(s.Actions, wordpress.PublishDraft) {
		return false
	}
	for i, rule := range s.CreateRules {
		example := "sample"
		if rule.SlugPrefix != "" {
			example = rule.SlugPrefix + "-" + example
		}
		if !rule.Allows(strings.Replace(s.CreatePermalink, "%postname%", example, 1), s.CreatePermalink) ||
			slices.Contains(s.CreateRules[:i], rule) {
			return false
		}
	}
	for i, action := range s.Actions {
		if slices.Contains(s.Actions[:i], action) ||
			(action != wordpress.PublishDraft && action != wordpress.UpdateReleased) ||
			(action == wordpress.PublishDraft && (s.DailyPublishes < 1 || s.DailyOperations < 2)) ||
			(action == wordpress.UpdateReleased && s.DailyUpdates < 1) {
			return false
		}
	}
	for i, interval := range s.MonitorHours {
		if !slices.Contains([]int{24, 168, 672}, interval) || slices.Contains(s.MonitorHours[:i], interval) {
			return false
		}
	}
	return (!s.Rollback || s.DailyUpdates >= 2 && s.DailyOperations >= 2) &&
		(!(s.Rollback || s.Replan) || slices.Contains(s.Actions, wordpress.UpdateReleased))
}

func (x *SEOBridgeTx) SaveReleasePolicy(owner SEOBridgeMember, change SEOReleasePolicyChange) (*SEOReleasePolicy, error) {
	if !owner.Operator() || owner.ID == "" || owner.Revision < 1 {
		return nil, ErrSEOBridgeDenied
	}
	p, err := x.ReleasePolicy()
	if err != nil {
		return nil, err
	}
	if p == nil {
		p = &SEOReleasePolicy{ID: uuid.NewString(), Site: x.Site.ID}
	}
	if p.Revision != change.Revision {
		return nil, ErrSEOAutonomousConflict
	}
	if change.Settings.Enabled && change.Settings.AICostMode == "" {
		change.Settings.AICostMode = SEOAIQualityCompletion
		if p.Enabled {
			change.Settings.AICostMode = p.AICostMode
		}
	}
	if change.Settings.Enabled && x.Site.Status != "active" || !validSEOReleaseSettings(change.Settings, x.Site.Paths) {
		return nil, ErrSEOTaskInput
	}
	// Disabling creates a new immutable revision and needs no current path scope.
	if !change.Settings.Enabled {
		change.Settings = SEOReleaseSettings{}
	}
	var authority int
	if p.Enabled && change.Settings.Enabled && p.Owner == owner.ID && p.MembershipRevision == owner.Revision &&
		reflect.DeepEqual(seoReleaseAuthoritySettings(p.SEOReleaseSettings), seoReleaseAuthoritySettings(change.Settings)) {
		authority = p.EffectiveAuthorityRevision()
	}
	body, err := json.Marshal(change.Settings)
	if err != nil {
		return nil, err
	}
	p.Revision++
	p.Owner, p.MembershipRevision, p.SEOReleaseSettings = owner.ID, owner.Revision, change.Settings
	err = x.q.QueryRowContext(x.ctx, `INSERT INTO seo.release_policy_versions(site_id,id,revision,actor_id,membership_revision,settings,authority_revision)
VALUES($1,$2,$3,$4,$5,$6,NULLIF($7::integer,0)) RETURNING created_at,COALESCE(authority_revision,revision)`,
		p.Site, p.ID, p.Revision, p.Owner, p.MembershipRevision, body, authority).Scan(&p.Created, &p.AuthorityRevision)
	return p, err
}

// Running tasks keep their frozen AI costs and retry opt-in across these preferences.
// Other settings still invalidate the previous release authority.
func seoReleaseAuthoritySettings(settings SEOReleaseSettings) SEOReleaseSettings {
	settings.AICostMode, settings.DailyCost = "", 0
	if len(settings.MonitorHours) == 0 {
		settings.MonitorHours = nil
	}
	if settings.Images != nil {
		images := *settings.Images
		images.TaskCost, images.DailyCost, images.RetryUnknown = 0, 0, false
		settings.Images = &images
	}
	return settings
}

func (p *SEOReleasePolicy) allows(path, action string) bool {
	if p == nil || !p.Enabled || !slices.Equal(p.Types, []string{"post"}) ||
		!slices.Equal(p.Statuses, []string{"publish"}) || !p.FinalQA || !p.IndependentModels || !p.Readback {
		return false
	}
	if !slices.Contains(p.Paths, path) && !((action == wordpress.StageDraft || action == wordpress.PublishDraft) && p.allowsTopicPath(path)) {
		return false
	}
	switch action {
	case wordpress.StageDraft:
		action = wordpress.PublishDraft
	case wordpress.RestoreRelease:
		if !p.Rollback {
			return false
		}
		action = wordpress.UpdateReleased
	}
	return slices.Contains(p.Actions, action)
}

func (p *SEOReleasePolicy) allowsTopicPath(path string) bool {
	return p != nil && p.Enabled && slices.Contains(p.Actions, wordpress.PublishDraft) &&
		slices.ContainsFunc(p.CreateRules, func(r wordpress.CreateRule) bool { return r.Allows(path, p.CreatePermalink) })
}

func (p *SEOReleasePolicy) allowsManagedUpdate(action string) bool {
	return p != nil && p.Enabled && slices.Equal(p.Statuses, []string{"publish"}) &&
		p.FinalQA && p.IndependentModels && p.Readback && slices.Contains(p.Actions, wordpress.UpdateReleased) &&
		(action == wordpress.UpdateReleased || action == wordpress.RestoreRelease && p.Rollback)
}

func (p *SEOReleasePolicy) currentOwner(ctx context.Context, tx *sql.Tx) error {
	var owner string
	err := tx.QueryRowContext(ctx, `SELECT m.account_id FROM seo.site_memberships m
JOIN seo.accounts a ON a.id=m.account_id
WHERE m.site_id=$1 AND m.account_id=$2 AND m.revision=$3 AND m.role='site_owner'
  AND m.revoked_at IS NULL AND a.status='active' FOR SHARE OF m,a`, p.Site, p.Owner, p.MembershipRevision).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrSEOReleaseAuthority
	}
	return err
}

func validateSEOReleaseCost(ctx context.Context, q seoReadRow, run *SEOContentRun, reserve int, price SEOModelPrice) error {
	p := run.ReleasePolicy
	if p == nil {
		return nil
	}
	blocksCost := p.BlocksAICost()
	var extra float64
	if blocksCost && reserve > 0 {
		priceCap := max(price.InputPerM, price.OutputPerM, price.CacheReadPerM, price.CacheWritePerM)
		if price.Currency != "EUR" || price.InputPerM <= 0 || price.OutputPerM <= 0 ||
			math.IsInf(priceCap, 0) || math.IsNaN(priceCap) {
			return ErrSEOAutonomousQuota
		}
		extra = math.Ceil(float64(reserve) * priceCap)
	}
	var task, daily int64
	var cost float64
	var unpriced int
	err := q.QueryRowContext(ctx, `WITH charged AS (
 SELECT seo_task_id, GREATEST(COALESCE(actual_tokens,0),reserved_tokens) AS tokens,
        (dispatch->>'dispatched_at')::timestamptz >= `+seoUTCDay+` AS today,
        dispatch->'price' AS price,
        COALESCE((output_snapshot->'usage'->>'cost_eur')::numeric*1000000,0) AS actual_cost
 FROM seo.task_stages WHERE site_id=$1 AND dispatch IS NOT NULL AND dispatch ? 'dispatched_at'
)
SELECT COALESCE(sum(tokens) FILTER (WHERE seo_task_id=$2),0),
       COALESCE(sum(tokens) FILTER (WHERE today),0),
       COALESCE(sum(GREATEST(actual_cost,ceil(tokens*GREATEST(
           (price->>'input_per_m')::numeric,(price->>'output_per_m')::numeric,
           (price->>'cache_read_per_m')::numeric,(price->>'cache_write_per_m')::numeric)))) FILTER (WHERE $3::boolean AND today),0),
       count(*) FILTER (WHERE $3::boolean AND today AND ((price->>'currency') IS DISTINCT FROM 'EUR'
           OR COALESCE((price->>'input_per_m')::numeric,0)<=0 OR COALESCE((price->>'output_per_m')::numeric,0)<=0))
FROM charged`, run.SiteID, run.TaskID, blocksCost).Scan(&task, &daily, &cost, &unpriced)
	if err != nil {
		return err
	}
	images, err := seoImageSpend(ctx, q, run.SiteID, run.TaskID)
	if err != nil {
		return err
	}
	task += images.TaskTokens
	daily += images.DayTokens
	if task+int64(reserve) > p.TaskTokens || daily+int64(reserve) > p.DailyTokens ||
		blocksCost && (cost+float64(images.DayMicros)+extra > float64(p.DailyCost) || unpriced != 0 || images.UnpricedDay != 0) {
		return ErrSEOAutonomousQuota
	}
	return nil
}
