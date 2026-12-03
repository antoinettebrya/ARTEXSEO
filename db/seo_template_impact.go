package db

import (
	"cmp"
	"encoding/json"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Autumn-27/artex/internal/wordpress"
)

// SEOTemplateImpactManifest records the complete known scope of one logical
// object. Waiting manifests retain the full scope even when it cannot be
// validated by the current per-task limit.
type SEOTemplateImpactManifest struct {
	Site               string                        `json:"site_id"`
	Connection         string                        `json:"connection_id"`
	Installation       string                        `json:"installation_id"`
	ConnectionRevision int                           `json:"connection_revision"`
	PolicyRevision     int                           `json:"policy_revision"`
	Theme              string                        `json:"stylesheet"`
	ThemeVersion       string                        `json:"theme_version"`
	Adapter            string                        `json:"adapter"`
	Kind               string                        `json:"kind"`
	ObjectKey          string                        `json:"object_key"`
	NativeID           string                        `json:"native_id"`
	SourceVersion      string                        `json:"source_version"`
	Coverage           string                        `json:"coverage"`
	DirectoryVersion   string                        `json:"directory_version"`
	Routes             []SEOTemplateImpactRoute      `json:"routes"`
	Unresolved         []SEOTemplateImpactUnresolved `json:"unresolved,omitempty"`
	Digest             string                        `json:"digest,omitempty"`
}

type SEOTemplateImpactRoute struct {
	Path         string                        `json:"path"`
	Context      string                        `json:"context"`
	Observation  string                        `json:"observation_id"`
	Relationship string                        `json:"relationship"`
	Dependencies []SEOTemplateImpactDependency `json:"dependencies,omitempty"`
}

type SEOTemplateImpactDependency struct {
	ID      string `json:"id"`
	Kind    string `json:"kind"`
	Version string `json:"version"`
}

type SEOTemplateImpactUnresolved struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

func (m *SEOTemplateImpactManifest) Seal() {
	// Use byte ordering so the digest and task route order stay the same
	// across PostgreSQL installations with different collations.
	slices.SortFunc(m.Routes, func(a, b SEOTemplateImpactRoute) int { return cmp.Compare(a.Path, b.Path) })
	for i := range m.Routes {
		slices.SortFunc(m.Routes[i].Dependencies, compareSEOImpactDependencies)
	}
	slices.SortFunc(m.Unresolved, compareSEOImpactUnresolved)
	m.Digest = m.checksum()
}

func (m SEOTemplateImpactManifest) checksum() string {
	m.Digest = ""
	// All fields have concrete JSON-compatible types.
	wire, _ := json.Marshal(m)
	return seoDigest(wire)
}

func (m SEOTemplateImpactManifest) Valid() bool {
	if !seoSiteID.MatchString(m.Site) || !wordpress.ValidID(m.Connection) || !wordpress.ValidID(m.Installation) ||
		m.ConnectionRevision < 1 || m.PolicyRevision < 1 || !seoClassicThemeSlug.MatchString(m.Theme) ||
		!validSEOImpactText(m.ThemeVersion, 128) || !validSEOImpactText(m.Adapter, 48) ||
		!validSEOImpactText(m.Kind, 64) || !validSEOImpactText(m.NativeID, 256) ||
		!wordpress.ValidHash(m.ObjectKey) || !wordpress.ValidHash(m.SourceVersion) || !wordpress.ValidHash(m.DirectoryVersion) {
		return false
	}
	switch m.Coverage {
	case "complete":
		if len(m.Routes) == 0 || len(m.Unresolved) != 0 {
			return false
		}
	case "partial":
		if len(m.Unresolved) == 0 {
			return false
		}
	default:
		return false
	}
	for i, route := range m.Routes {
		if !wordpress.ValidTemplateProbePath(route.Path) || !validSEOImpactText(route.Context, 64) ||
			!wordpress.ValidID(route.Observation) || !validSEOImpactText(route.Relationship, 64) ||
			i > 0 && m.Routes[i-1].Path >= route.Path {
			return false
		}
		for j, dependency := range route.Dependencies {
			if !validSEOImpactText(dependency.ID, 256) || !validSEOImpactText(dependency.Kind, 64) ||
				!wordpress.ValidHash(dependency.Version) || j > 0 && compareSEOImpactDependencies(route.Dependencies[j-1], dependency) >= 0 {
				return false
			}
		}
	}
	for i, relation := range m.Unresolved {
		if !wordpress.ValidTemplateProbePath(relation.Path) || !validSEOImpactText(relation.Reason, 160) ||
			i > 0 && compareSEOImpactUnresolved(m.Unresolved[i-1], relation) >= 0 {
			return false
		}
	}
	return m.checksum() == m.Digest
}

func compareSEOImpactDependencies(a, b SEOTemplateImpactDependency) int {
	return cmp.Or(cmp.Compare(a.ID, b.ID), cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Version, b.Version))
}

func compareSEOImpactUnresolved(a, b SEOTemplateImpactUnresolved) int {
	return cmp.Or(cmp.Compare(a.Path, b.Path), cmp.Compare(a.Reason, b.Reason))
}

func validSEOImpactText(value string, limit int) bool {
	return len(value) <= limit && utf8.ValidString(value) && strings.TrimSpace(value) != "" && !strings.ContainsFunc(value, unicode.IsControl)
}

func (run SEOTemplateImplementationRun) ImpactDigest() string {
	if run.Impact == nil {
		return ""
	}
	return run.Impact.Digest
}
