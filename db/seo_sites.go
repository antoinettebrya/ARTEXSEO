package db

import (
	"context"
	"encoding/json"
	"net"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
)

var seoSiteID = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

type SEOSite struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Origin   string   `json:"origin"`
	Market   string   `json:"market"`
	Language string   `json:"language"`
	Timezone string   `json:"timezone,omitempty"`
	Pages    []string `json:"pages"`
}

type SEOSiteProfile struct {
	SEOSite
	Version    int       `json:"version"`
	ConfigHash string    `json:"config_hash"`
	CreatedAt  time.Time `json:"created_at"`
}

func validateSEOSite(site SEOSite) (SEOSite, error) {
	site.Name = strings.TrimSpace(site.Name)
	if !seoSiteID.MatchString(site.ID) || site.Name == "" || len(site.Name) > 120 ||
		len(site.Market) > 32 || len(site.Language) > 32 {
		return SEOSite{}, ErrSEOTaskInput
	}
	u, err := url.Parse(site.Origin)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" ||
		u.ForceQuery || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") ||
		!strings.Contains(u.Hostname(), ".") || len(u.Hostname()) > 253 || net.ParseIP(u.Hostname()) != nil {
		return SEOSite{}, ErrSEOTaskInput
	}
	site.Origin = "https://" + strings.ToLower(u.Hostname())
	if site.Timezone == "" {
		site.Timezone = "UTC"
	}
	if len(site.Timezone) > 64 || site.Timezone == "Local" {
		return SEOSite{}, ErrSEOTaskInput
	}
	if _, err := time.LoadLocation(site.Timezone); err != nil {
		return SEOSite{}, ErrSEOTaskInput
	}
	if len(site.Pages) == 0 {
		site.Pages = []string{"/"}
	}
	if !validSEOSitePaths(site.Pages) || !slices.Contains(site.Pages, "/") {
		return SEOSite{}, ErrSEOTaskInput
	}
	return site, nil
}

const (
	seoMaxSitePaths = 512
	seoMaxTaskPaths = 12
)

func validSEOSitePaths(paths []string) bool {
	return validSEOPathList(paths, seoMaxSitePaths)
}

func validSEOPaths(paths []string) bool {
	return validSEOPathList(paths, seoMaxTaskPaths)
}

func validSEOPathList(paths []string, limit int) bool {
	if len(paths) > limit {
		return false
	}
	seen := make(map[string]bool, len(paths))
	for _, page := range paths {
		if !strings.HasPrefix(page, "/") || len(page) > 256 ||
			(page != "/" && path.Clean(page) != strings.TrimSuffix(page, "/")) ||
			strings.ContainsAny(page, "?#%\\") || strings.ContainsFunc(page, unicode.IsControl) || seen[page] {
			return false
		}
		seen[page] = true
	}
	return true
}

// RegisterSEOSite initializes an operator-approved site and its first profile.
// Existing sites keep their current revision and configuration.
func (d *DB) RegisterSEOSite(ctx context.Context, site SEOSite) (SEOSiteProfile, error) {
	site, err := validateSEOSite(site)
	if err != nil {
		return SEOSiteProfile{}, err
	}
	body, err := json.Marshal(site)
	if err != nil {
		return SEOSiteProfile{}, err
	}
	profile := SEOSiteProfile{SEOSite: site, Version: 1, ConfigHash: seoDigest(body), CreatedAt: time.Now().UTC()}
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return SEOSiteProfile{}, err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `INSERT INTO seo.sites(id,origin,status,revision,current_profile_version)
VALUES($1,$2,'active',1,1) ON CONFLICT DO NOTHING`, site.ID, site.Origin)
	if err != nil {
		return SEOSiteProfile{}, err
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return SEOSiteProfile{}, ErrSEOSiteConflict
	}
	record, err := json.Marshal(profile)
	if err != nil {
		return SEOSiteProfile{}, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO seo.site_profile_versions(site_id,version,config_hash,created_at,record)
VALUES($1,1,$2,$3,$4)`, site.ID, profile.ConfigHash, profile.CreatedAt, record)
	if err != nil {
		return SEOSiteProfile{}, err
	}
	return profile, tx.Commit()
}

func (d *DB) SEOPlanningProfile(ctx context.Context, site, origin string, version int) (map[string]any, error) {
	var market, language string
	err := d.QueryRowContext(ctx, `SELECT COALESCE(left(v.record->>'market',32),''), COALESCE(left(v.record->>'language',32),'')
FROM seo.site_profile_versions v JOIN seo.sites s ON s.id=v.site_id
WHERE v.site_id=$1 AND s.origin=$2 AND v.version=$3 AND s.status='active'`,
		site, origin, version).Scan(&market, &language)
	return map[string]any{"profile_version": version, "market": market, "language": language}, err
}
