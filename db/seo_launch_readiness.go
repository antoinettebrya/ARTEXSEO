package db

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
)

// SEOLaunchMigrationCheck compares the running binary's embedded migrations
// with the database without applying or repairing migrations.
type SEOLaunchMigrationCheck struct {
	Latest    string
	Applied   int
	Expected  int
	Available bool
	Matches   bool
}

type SEOLaunchDatabaseStatus struct {
	Version   string
	Main, SEO SEOLaunchMigrationCheck
}

func (d *DB) SEOLaunchDatabaseStatus(ctx context.Context) SEOLaunchDatabaseStatus {
	var out SEOLaunchDatabaseStatus
	if err := d.QueryRowContext(ctx, "SELECT current_setting('server_version')").Scan(&out.Version); err != nil {
		return out
	}
	out.Main = d.seoLaunchMigrationCheck(ctx, migrationsFS(), `SELECT CASE WHEN split_part(name,'_',1)=lpad(version::text,4,'0') THEN name ELSE '' END,
COALESCE(checksum,'') FROM public.schema_migrations`, "")
	if files, err := fs.Sub(embeddedSEOMigrations, "seo_migrations"); err == nil {
		out.SEO = d.seoLaunchMigrationCheck(ctx, files, `SELECT version,checksum FROM seo.schema_migrations`, "migrations/")
	}
	return out
}

func (d *DB) seoLaunchMigrationCheck(ctx context.Context, files fs.FS, query, prefix string) SEOLaunchMigrationCheck {
	migrations, err := loadMigrations(files)
	if err != nil || len(migrations) == 0 {
		return SEOLaunchMigrationCheck{}
	}
	out := SEOLaunchMigrationCheck{Latest: migrations[len(migrations)-1].name, Expected: len(migrations)}
	known := make(map[string]string, len(migrations))
	for _, migration := range migrations {
		known[prefix+migration.name] = migration.checksum
	}
	rows, err := d.QueryContext(ctx, query)
	if err != nil {
		return out
	}
	defer rows.Close()
	out.Available = true
	matches := true
	for rows.Next() {
		var name, checksum string
		if err := rows.Scan(&name, &checksum); err != nil {
			out.Available = false
			return out
		}
		out.Applied++
		if checksum == "" || known[name] != checksum {
			matches = false
		}
		delete(known, name)
	}
	out.Available = rows.Err() == nil
	out.Matches = out.Available && matches && len(known) == 0
	return out
}

type SEOLaunchModelBinding struct {
	Role       string
	Bound      bool
	Candidates []SEOModelCandidate
}

type SEOLaunchModelStatus struct {
	Roles           []SEOLaunchModelBinding
	TextIndependent bool
}

func (x *SEOBridgeTx) SEOLaunchModels(content *SEOAutonomousPolicy, release *SEOReleasePolicy) (SEOLaunchModelStatus, error) {
	models := make(map[string]SEOModelSnapshot)
	out := SEOLaunchModelStatus{}
	roles := append(append([]string{}, seoContentRoles...), SEOImageGenRole, SEOVisualQARole)
	for _, role := range roles {
		item := SEOLaunchModelBinding{Role: role}
		binding, err := scanSEOModelBinding(x.q.QueryRowContext(x.ctx, `SELECT `+seoBindingColumns+` FROM seo.llm_role_bindings WHERE role_key=$1`, role))
		if errors.Is(err, sql.ErrNoRows) {
			out.Roles = append(out.Roles, item)
			continue
		}
		if err != nil {
			return out, err
		}
		item.Bound = true
		ids := binding.profileIDs()
		profiles, err := lockSEOModelProfiles(x.ctx, x.q, ids)
		if err != nil {
			return out, err
		}
		for _, id := range ids {
			profile, ok := profiles[id]
			if !ok || !profileSupportsSEORole(profile.Profile, role) {
				continue
			}
			p := profile.Profile
			item.Candidates = append(item.Candidates, SEOModelCandidate{
				SEOProfileRef: profile.SEOProfileRef, Provider: p.Format, Model: p.Model,
				ImageGeneration: p.ImageGeneration, VisionInput: p.VisionInput,
				Price: SEOModelPrice{Currency: "EUR", InputPerM: p.PriceInputPerM, OutputPerM: p.PriceOutputPerM,
					CacheReadPerM: p.PriceCacheReadPerM, CacheWritePerM: p.PriceCacheWritePerM, ImageMicros: p.PriceImageMicros},
			})
		}
		if role == SEOImageGenRole || role == SEOVisualQARole {
			costBlocks := release != nil && release.Enabled && release.BlocksAICost()
			stageTokens := 12000
			if content != nil {
				stageTokens = min(stageTokens, int(content.Settings.MaxTaskTokens))
			}
			item.Candidates = selectSEOImageModelCandidates(item.Candidates, role, costBlocks, stageTokens, models)
		}
		models[role] = SEOModelSnapshot{Role: role, Candidates: item.Candidates}
		out.Roles = append(out.Roles, item)
	}
	if content != nil && content.Enabled {
		out.TextIndependent = independentSEOModels(models, content.Settings)
	}
	return out, nil
}

// SEOLaunchPolicyStatus uses the production owner binding and returns a
// sanitized boolean for each stored policy whose authority is still current.
func (x *SEOBridgeTx) SEOLaunchReleaseOwner(policy *SEOReleasePolicy) (bool, error) {
	if policy == nil || !policy.Enabled {
		return false, nil
	}
	err := policy.currentOwner(x.ctx, x.q)
	if errors.Is(err, ErrSEOReleaseAuthority) {
		return false, nil
	}
	return err == nil, err
}

func (x *SEOBridgeTx) SEOLaunchTemplatePolicy() (*SEOTemplateDiscoveryPolicy, bool, error) {
	policy, err := readSEOTemplatePolicy(x.ctx, x.q, x.Site.ID)
	if err != nil || policy == nil || !policy.Settings.Enabled {
		return policy, false, err
	}
	err = requireSEOTemplatePolicyOwner(x.ctx, x.q, policy)
	if errors.Is(err, ErrSEOReleaseAuthority) {
		return policy, false, nil
	}
	return policy, err == nil, err
}
