package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

var (
	ErrSEOModelBindingInvalid  = errors.New("invalid SEO role or Profile binding")
	ErrSEOModelBindingConflict = errors.New("SEO model binding or legacy role changed")
	ErrSEOModelBindingMissing  = errors.New("SEO role has no model binding")
	ErrSEOModelUnavailable     = errors.New("SEO model Profile is unavailable")
	ErrSEOModelBudget          = errors.New("invalid SEO model budget")
)

var seoModelRoleKey = regexp.MustCompile(`^seo_[a-z][a-z0-9_]{0,59}$`)

// SEOModelBinding stores references to the existing Profiles. Revision 0 creates
// a binding; later writes have to supply the current binding revision.
type SEOModelBinding struct {
	Role               string  `json:"role"`
	Revision           int64   `json:"revision"`
	PrimaryProfileID   int64   `json:"primary_profile_id"`
	BackupProfileIDs   []int64 `json:"backup_profile_ids"`
	LegacyRoleRevision int64   `json:"legacy_role_revision,omitempty"`
}

type SEOLegacyModelRole struct {
	Role               string `json:"role"`
	Revision           int64  `json:"revision"`
	LegacyConnectionID string `json:"legacy_connection_id,omitempty"`
	Provider           string `json:"provider,omitempty"`
	Model              string `json:"model,omitempty"`
}

type SEOProfileRef struct {
	ProfileID       int64 `json:"profile_id,string"`
	ProfileRevision int64 `json:"profile_revision"`
}

type SEOProfileStatus struct {
	SEOProfileRef
	Usable  bool `json:"usable"`
	Revoked bool `json:"revoked"`
}

func (d *DB) SEOProfileStatuses(ctx context.Context) ([]SEOProfileStatus, error) {
	rows, err := d.QueryContext(ctx, `SELECT id, config_revision,
seo_revoked_at IS NULL AND btrim(model) <> '' AND (format='ollama' OR COALESCE(api_key,'') <> ''),
seo_revoked_at IS NOT NULL FROM llm_profiles ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	statuses := []SEOProfileStatus{}
	for rows.Next() {
		var status SEOProfileStatus
		if err := rows.Scan(&status.ProfileID, &status.ProfileRevision, &status.Usable, &status.Revoked); err != nil {
			return nil, err
		}
		statuses = append(statuses, status)
	}
	return statuses, rows.Err()
}

type SEOModelBudget struct {
	TaskTokens      int32 `json:"task_tokens"`
	StageTokens     int32 `json:"stage_tokens"`
	MaxOutputTokens int32 `json:"max_output_tokens"`
	TimeoutSeconds  int32 `json:"timeout_seconds"`
}

type SEOModelPrice struct {
	Currency       string  `json:"currency"`
	InputPerM      float64 `json:"input_per_m,omitempty"`
	OutputPerM     float64 `json:"output_per_m,omitempty"`
	CacheReadPerM  float64 `json:"cache_read_per_m,omitempty"`
	CacheWritePerM float64 `json:"cache_write_per_m,omitempty"`
	ImageMicros    int64   `json:"image_micros,omitempty"`
}

type SEOModelCandidate struct {
	SEOProfileRef
	Provider        string        `json:"provider"`
	Model           string        `json:"model"`
	MaxOutputTokens int           `json:"max_output_tokens"`
	ContextWindowK  int           `json:"context_window_k"`
	ImageGeneration bool          `json:"image_generation,omitempty"`
	VisionInput     bool          `json:"vision_input,omitempty"`
	RatePerSecond   float64       `json:"rate_per_second"`
	RatePerMinute   float64       `json:"rate_per_minute"`
	Retry           RetryOverride `json:"retry"`
	Price           SEOModelPrice `json:"price"`
}

// SEOModelSnapshot is embedded in a task record, never in the credential store.
// The referenced Profile revision identifies both the parameters and price.
type SEOModelSnapshot struct {
	Version         int                 `json:"version"`
	Role            string              `json:"role"`
	BindingRevision int64               `json:"binding_revision"`
	Candidates      []SEOModelCandidate `json:"candidates"`
	RetryPolicy     LLMRetryPolicy      `json:"retry_policy"`
	Budget          SEOModelBudget      `json:"budget"`
}

// sealedSEOProfile is serialized only inside the encrypted Profile version.
type sealedSEOProfile struct {
	SEOProfileRef
	Profile       LLMProfile `json:"profile"`
	APIKey        string     `json:"api_key"`
	CustomHeaders string     `json:"custom_headers"`
}

const seoBindingColumns = `role_key, revision, primary_profile_id, backup_profile_ids, COALESCE(legacy_role_revision,0)`

func scanSEOModelBinding(row interface{ Scan(...any) error }) (SEOModelBinding, error) {
	var binding SEOModelBinding
	var backups []byte
	err := row.Scan(&binding.Role, &binding.Revision, &binding.PrimaryProfileID, &backups, &binding.LegacyRoleRevision)
	if err == nil {
		err = json.Unmarshal(backups, &binding.BackupProfileIDs)
	}
	return binding, err
}

func (d *DB) SEOModelBindings(ctx context.Context) ([]SEOModelBinding, error) {
	rows, err := d.QueryContext(ctx, `SELECT `+seoBindingColumns+` FROM seo.llm_role_bindings ORDER BY role_key`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	bindings := []SEOModelBinding{}
	for rows.Next() {
		binding, err := scanSEOModelBinding(rows)
		if err != nil {
			return nil, err
		}
		bindings = append(bindings, binding)
	}
	return bindings, rows.Err()
}

func (d *DB) SEOLegacyModelRoles(ctx context.Context) ([]SEOLegacyModelRole, error) {
	var exists bool
	if err := d.QueryRowContext(ctx, `SELECT to_regclass('seo.agents') IS NOT NULL`).Scan(&exists); err != nil {
		return nil, err
	}
	roles := []SEOLegacyModelRole{}
	if !exists {
		return roles, nil
	}
	rows, err := d.QueryContext(ctx, `SELECT key, revision, COALESCE(config->>'model_connection_id',''),
COALESCE(config->>'model_provider',''), COALESCE(config->>'model','') FROM seo.agents ORDER BY key`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var role SEOLegacyModelRole
		if err := rows.Scan(&role.Role, &role.Revision, &role.LegacyConnectionID, &role.Provider, &role.Model); err != nil {
			return nil, err
		}
		if seoModelRoleKey.MatchString(role.Role) {
			roles = append(roles, role)
		}
	}
	return roles, rows.Err()
}

func (b SEOModelBinding) profileIDs() []int64 {
	return append([]int64{b.PrimaryProfileID}, b.BackupProfileIDs...)
}

func (d *DB) SaveSEOModelBinding(ctx context.Context, binding SEOModelBinding) (SEOModelBinding, error) {
	if !seoModelRoleKey.MatchString(binding.Role) || binding.Revision < 0 || binding.LegacyRoleRevision < 0 {
		return SEOModelBinding{}, ErrSEOModelBindingInvalid
	}
	ids := binding.profileIDs()
	ordered := slices.Clone(ids)
	slices.Sort(ordered)
	if ordered[0] <= 0 || len(slices.Compact(ordered)) != len(ids) {
		return SEOModelBinding{}, ErrSEOModelBindingInvalid
	}
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return SEOModelBinding{}, err
	}
	defer tx.Rollback()

	old, err := scanSEOModelBinding(tx.QueryRowContext(ctx, `SELECT `+seoBindingColumns+` FROM seo.llm_role_bindings WHERE role_key=$1 FOR UPDATE`, binding.Role))
	switch {
	case errors.Is(err, sql.ErrNoRows) && binding.Revision != 0:
		return SEOModelBinding{}, ErrSEOModelBindingConflict
	case err != nil && !errors.Is(err, sql.ErrNoRows):
		return SEOModelBinding{}, err
	case err == nil && old.Revision != binding.Revision:
		return SEOModelBinding{}, ErrSEOModelBindingConflict
	}

	profiles, err := lockSEOModelProfiles(ctx, tx, ids)
	if err != nil {
		return SEOModelBinding{}, err
	}
	if len(profiles) != len(ids) {
		return SEOModelBinding{}, ErrSEOModelUnavailable
	}
	for _, candidate := range profiles {
		if !profileSupportsSEORole(candidate.Profile, binding.Role) {
			return SEOModelBinding{}, ErrSEOModelBindingInvalid
		}
	}
	if binding.LegacyRoleRevision > 0 && binding.LegacyRoleRevision != old.LegacyRoleRevision {
		var exists bool
		if err := tx.QueryRowContext(ctx, `SELECT to_regclass('seo.agents') IS NOT NULL`).Scan(&exists); err != nil {
			return SEOModelBinding{}, err
		}
		if !exists {
			return SEOModelBinding{}, ErrSEOModelBindingConflict
		}
		var revision int64
		var provider, model string
		err := tx.QueryRowContext(ctx, `SELECT revision, COALESCE(config->>'model_provider',''),
COALESCE(config->>'model','') FROM seo.agents WHERE key=$1 FOR SHARE`, binding.Role).Scan(&revision, &provider, &model)
		if errors.Is(err, sql.ErrNoRows) {
			return SEOModelBinding{}, ErrSEOModelBindingConflict
		}
		if err != nil {
			return SEOModelBinding{}, err
		}
		primary := profiles[binding.PrimaryProfileID].Profile
		if revision != binding.LegacyRoleRevision ||
			(provider != "" && provider != primary.Format) || (model != "" && model != primary.Model) {
			return SEOModelBinding{}, ErrSEOModelBindingConflict
		}
	}
	backups, err := json.Marshal(append([]int64{}, binding.BackupProfileIDs...))
	if err != nil {
		return SEOModelBinding{}, err
	}
	if binding.Revision == 0 {
		binding, err = scanSEOModelBinding(tx.QueryRowContext(ctx, `
INSERT INTO seo.llm_role_bindings(role_key,revision,primary_profile_id,backup_profile_ids,legacy_role_revision)
VALUES ($1,1,$2,$3,NULLIF($4::bigint,0)) ON CONFLICT (role_key) DO NOTHING RETURNING `+seoBindingColumns,
			binding.Role, binding.PrimaryProfileID, backups, binding.LegacyRoleRevision))
	} else {
		binding, err = scanSEOModelBinding(tx.QueryRowContext(ctx, `
UPDATE seo.llm_role_bindings SET revision=revision+1,primary_profile_id=$2,backup_profile_ids=$3,
legacy_role_revision=COALESCE(NULLIF($4::bigint,0),legacy_role_revision),updated_at=now()
WHERE role_key=$1 AND revision=$5 RETURNING `+seoBindingColumns,
			binding.Role, binding.PrimaryProfileID, backups, binding.LegacyRoleRevision, binding.Revision))
	}
	if errors.Is(err, sql.ErrNoRows) {
		return SEOModelBinding{}, ErrSEOModelBindingConflict
	}
	if err != nil {
		return SEOModelBinding{}, err
	}
	return binding, tx.Commit()
}

// Take locks in ID order, then return the selected Profiles in a lookup so that
// each binding can keep its own primary and backup order.
func lockSEOModelProfiles(ctx context.Context, tx *sql.Tx, ids []int64) (map[int64]sealedSEOProfile, error) {
	ordered := slices.Clone(ids)
	slices.Sort(ordered)
	profiles := make(map[int64]sealedSEOProfile, len(ordered))
	for _, id := range ordered {
		var profile LLMProfile
		var revision int64
		var revoked sql.NullTime
		err := scanProfile(tx.QueryRowContext(ctx, `SELECT `+profileColsKey+`,config_revision,seo_revoked_at
FROM llm_profiles WHERE id=$1 FOR SHARE`, id), &profile.APIKey, &profile, &revision, &revoked)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && (revoked.Valid || strings.TrimSpace(profile.Model) == "" ||
			(profile.Format != "ollama" && profile.APIKey == "") || (id != ids[0] && profile.PoolExclude && !profile.ImageGeneration))) {
			continue
		}
		if err != nil {
			return nil, err
		}
		profiles[id] = sealedSEOProfile{
			SEOProfileRef: SEOProfileRef{ProfileID: id, ProfileRevision: revision},
			Profile:       profile, APIKey: profile.APIKey, CustomHeaders: profile.CustomHeaders,
		}
	}
	return profiles, nil
}

func profileSupportsSEORole(profile LLMProfile, role string) bool {
	switch role {
	case SEOImageGenRole:
		return profile.ImageGeneration
	case SEOVisualQARole:
		return profile.VisionInput && !profile.ImageGeneration
	default:
		return !profile.ImageGeneration
	}
}

func (d *DB) FreezeSEOModelBinding(ctx context.Context, role string, budget SEOModelBudget) (SEOModelSnapshot, error) {
	policy := d.LLMRetryPolicy()
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return SEOModelSnapshot{}, err
	}
	defer tx.Rollback()
	snapshot, err := freezeSEOModelBinding(ctx, tx, role, budget, policy)
	if err != nil {
		return SEOModelSnapshot{}, err
	}
	return snapshot, tx.Commit()
}

func freezeSEOModelBinding(ctx context.Context, tx *sql.Tx, role string, budget SEOModelBudget, policy LLMRetryPolicy) (SEOModelSnapshot, error) {
	if !seoModelRoleKey.MatchString(role) {
		return SEOModelSnapshot{}, ErrSEOModelBindingInvalid
	}
	if budget.TimeoutSeconds <= 0 || budget.MaxOutputTokens <= 0 ||
		budget.MaxOutputTokens > budget.StageTokens || budget.StageTokens > budget.TaskTokens {
		return SEOModelSnapshot{}, ErrSEOModelBudget
	}
	binding, err := scanSEOModelBinding(tx.QueryRowContext(ctx, `SELECT `+seoBindingColumns+` FROM seo.llm_role_bindings WHERE role_key=$1 FOR SHARE`, role))
	if errors.Is(err, sql.ErrNoRows) {
		return SEOModelSnapshot{}, ErrSEOModelBindingMissing
	}
	if err != nil {
		return SEOModelSnapshot{}, err
	}
	ids := binding.profileIDs()
	profiles, err := lockSEOModelProfiles(ctx, tx, ids)
	if err != nil {
		return SEOModelSnapshot{}, err
	}

	for id, frozen := range profiles {
		if !profileSupportsSEORole(frozen.Profile, role) {
			delete(profiles, id)
		}
	}
	if len(profiles) == 0 {
		return SEOModelSnapshot{}, ErrSEOModelUnavailable
	}
	ids = slices.DeleteFunc(ids, func(id int64) bool {
		_, available := profiles[id]
		return !available
	})
	// Concurrent admissions can freeze the same Profiles in different priority
	// orders. Insert the shared versions in ID order to avoid lock inversion.
	ordered := slices.Clone(ids)
	slices.Sort(ordered)
	for _, id := range ordered {
		frozen := profiles[id]
		body, err := json.Marshal(frozen)
		if err != nil {
			return SEOModelSnapshot{}, err
		}
		sealed, err := sealSecret(colLLMProfileVersion, string(body))
		if err != nil {
			return SEOModelSnapshot{}, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO llm_profile_versions(profile_id,config_revision,sealed_profile)
VALUES($1,$2,$3) ON CONFLICT (profile_id,config_revision) DO NOTHING`, id, frozen.ProfileRevision, sealed); err != nil {
			return SEOModelSnapshot{}, err
		}
	}
	snapshot := SEOModelSnapshot{Version: 1, Role: role, BindingRevision: binding.Revision, RetryPolicy: policy, Budget: budget}
	for _, id := range ids {
		frozen := profiles[id]
		p := frozen.Profile
		maxOutput := int(budget.MaxOutputTokens)
		if p.MaxTokens > 0 {
			maxOutput = min(maxOutput, p.MaxTokens)
		}
		snapshot.Candidates = append(snapshot.Candidates, SEOModelCandidate{
			SEOProfileRef: frozen.SEOProfileRef, Provider: p.Format, Model: p.Model,
			MaxOutputTokens: maxOutput, ContextWindowK: p.ContextWindowK,
			ImageGeneration: p.ImageGeneration, VisionInput: p.VisionInput,
			RatePerSecond: p.RatePerSecond, RatePerMinute: p.RatePerMinute,
			Retry: RetryOverride{Connect: p.Retry.Connect.Or(policy.Connect), Empty: p.Retry.Empty.Or(policy.Empty), Stream: p.Retry.Stream.Or(policy.Stream)},
			Price: SEOModelPrice{Currency: "EUR", InputPerM: p.PriceInputPerM, OutputPerM: p.PriceOutputPerM,
				CacheReadPerM: p.PriceCacheReadPerM, CacheWritePerM: p.PriceCacheWritePerM, ImageMicros: p.PriceImageMicros},
		})
	}
	return snapshot, nil
}

// ResolveSEOProfile is for the execution boundary. Resolve again before each
// outbound attempt so an emergency revocation also blocks queued retries.
func (d *DB) ResolveSEOProfile(ctx context.Context, ref SEOProfileRef) (*LLMProfile, error) {
	var sealed string
	err := d.QueryRowContext(ctx, `SELECT version.sealed_profile FROM llm_profile_versions version
JOIN llm_profiles profile ON profile.id=version.profile_id
WHERE version.profile_id=$1 AND version.config_revision=$2 AND profile.seo_revoked_at IS NULL`, ref.ProfileID, ref.ProfileRevision).Scan(&sealed)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrSEOModelUnavailable
	}
	if err != nil {
		return nil, err
	}
	raw, err := openSecret(colLLMProfileVersion, sealed)
	if err != nil {
		return nil, err
	}
	var frozen sealedSEOProfile
	if err := json.Unmarshal([]byte(raw), &frozen); err != nil {
		return nil, errors.New("invalid encrypted SEO Profile version")
	}
	if frozen.SEOProfileRef != ref || frozen.Profile.ID != ref.ProfileID {
		return nil, errors.New("SEO Profile version identity mismatch")
	}
	frozen.Profile.APIKey, frozen.Profile.CustomHeaders = frozen.APIKey, frozen.CustomHeaders
	return &frozen.Profile, nil
}

// Revocation applies to all revisions of this Profile for SEO. A new credential
// can be configured in an ordinary Profile and explicitly bound to the role.
func (d *DB) RevokeSEOProfile(ctx context.Context, id int64) error {
	result, err := d.ExecContext(ctx, `UPDATE llm_profiles SET seo_revoked_at=COALESCE(seo_revoked_at,now()) WHERE id=$1`, id)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("revoke SEO Profile: %w", err)
	}
	if count == 0 {
		return ErrLLMProfileNotFound
	}
	return nil
}
