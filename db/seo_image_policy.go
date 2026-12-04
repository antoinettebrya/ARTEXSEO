package db

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

const SEOImageEditorialContract = 5

func IsSEOEditorialContract(version int) bool {
	version = SEOEditorialBase(version)
	return version == SEOContentStageContract || version == SEOImageEditorialContract || version == SEOManagedEditorialContract
}

// SEOImagePolicy is frozen with the existing site release policy. Costs use
// the release ledger's integer EUR micro-units.
type SEOImagePolicy struct {
	DefaultCount  int    `json:"default_count"`
	MaxAssets     int    `json:"max_assets"`
	MaxBodyUses   int    `json:"max_body_uses"`
	AllowFeatured bool   `json:"allow_featured"`
	Usage         string `json:"usage,omitempty"`
	PurposeGuide  string `json:"purpose_guidance,omitempty"`
	MaxAttempts   int    `json:"max_attempts"`
	RetryUnknown  bool   `json:"retry_unknown,omitempty"`
	TaskCost      int64  `json:"max_task_cost"`
	DailyCost     int64  `json:"max_daily_cost"`
}

func (p *SEOImagePolicy) valid(blocksCost bool) bool {
	if p == nil {
		return true
	}
	maxUses := p.MaxBodyUses
	if p.AllowFeatured {
		maxUses++
	}
	return p.DefaultCount >= 0 && p.DefaultCount <= min(p.MaxAssets, maxUses) &&
		p.MaxAssets >= 0 && p.MaxAssets <= 8 && p.MaxBodyUses >= 0 && p.MaxBodyUses <= p.MaxAssets &&
		(p.Usage == "" || p.Usage == "informative" || p.Usage == "decorative") &&
		utf8.ValidString(p.PurposeGuide) && utf8.RuneCountInString(p.PurposeGuide) <= 240 &&
		!strings.ContainsFunc(p.PurposeGuide, unicode.IsControl) &&
		p.MaxAttempts >= 1 && p.MaxAttempts <= 3 &&
		p.TaskCost >= 0 && p.TaskCost <= 1000000000 && p.DailyCost >= 0 && p.DailyCost <= 1000000000 &&
		(!blocksCost || p.TaskCost > 0 && p.DailyCost >= p.TaskCost)
}

func (r *SEOContentRun) HasImagePlan() bool {
	return r != nil && r.ImageCount != nil && *r.ImageCount > 0
}
