package db

const SEOImageEditorialContract = 5

func IsSEOEditorialContract(version int) bool {
	return version == SEOContentStageContract || version == SEOImageEditorialContract
}

// SEOImagePolicy is frozen with the existing site release policy. Costs use
// the release ledger's integer EUR micro-units.
type SEOImagePolicy struct {
	DefaultCount  int   `json:"default_count"`
	MaxAssets     int   `json:"max_assets"`
	MaxBodyUses   int   `json:"max_body_uses"`
	AllowFeatured bool  `json:"allow_featured"`
	MaxAttempts   int   `json:"max_attempts"`
	TaskCost      int64 `json:"max_task_cost"`
	DailyCost     int64 `json:"max_daily_cost"`
}

func (p *SEOImagePolicy) valid() bool {
	return p == nil || p.DefaultCount >= 0 && p.DefaultCount <= p.MaxAssets &&
		p.MaxAssets >= 0 && p.MaxAssets <= 8 && p.MaxBodyUses >= 0 && p.MaxBodyUses <= p.MaxAssets &&
		p.MaxAttempts >= 1 && p.MaxAttempts <= 3 && p.TaskCost >= 1 &&
		p.DailyCost >= p.TaskCost && p.DailyCost <= 1000000000
}
