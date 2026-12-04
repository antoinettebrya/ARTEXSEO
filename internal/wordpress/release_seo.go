package wordpress

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	SEOPublishContract = "WordPressPublish@4"
	BridgeNativeSEO    = "bridge_native"
)

func (i ReleaseIdentity) seoMetadataProof() ([]string, bool) {
	if i.SEOContract == "" && i.SEOState == "" && i.SEOAdapter == "" && i.SEOVersion == "" && len(i.SEOFields) == 0 &&
		i.SEOReason == "" && i.SEOOutputOwner == "" {
		return nil, true
	}
	if i.SEOContract != SEOPublishContract || i.SEOAdapter != BridgeNativeSEO || !ValidHash(i.SEOVersion) ||
		!slices.Contains([]string{"supported", "disabled", "unsupported"}, i.SEOState) ||
		i.SEOState == "supported" && !slices.Equal(i.SEOFields, []string{"meta_description", "seo_title"}) ||
		i.SEOState != "supported" && len(i.SEOFields) != 0 {
		return nil, false
	}
	parts := []string{i.SEOContract, i.SEOState, i.SEOAdapter, i.SEOVersion, strings.Join(i.SEOFields, ",")}
	if i.SEOReason == "" && i.SEOOutputOwner == "" {
		return parts, true
	}
	var valid bool
	switch i.SEOState {
	case "supported":
		valid = i.SEOReason == "" && i.SEOOutputOwner == BridgeNativeSEO
	case "disabled":
		valid = i.SEOReason == "disabled_by_config" && i.SEOOutputOwner == ""
	case "unsupported":
		if i.SEOReason == "seo_plugin_conflict" {
			valid = slices.Contains([]string{"Yoast SEO", "Rank Math", "AIOSEO", "SEOPress", "The SEO Framework", "Slim SEO", "Squirrly SEO", "SmartCrawl"}, i.SEOOutputOwner)
		} else {
			valid = i.SEOOutputOwner == "" && slices.Contains([]string{"title_renderer_unsupported", "metadata_configuration_unsupported"}, i.SEOReason)
		}
	}
	return append(parts, i.SEOReason, i.SEOOutputOwner), valid
}

func (i ReleaseIdentity) SupportsSEO(adapter, revision string) bool {
	return i.SEOContract == SEOPublishContract && i.SEOState == "supported" && adapter == BridgeNativeSEO &&
		i.SEOAdapter == adapter && ValidHash(revision) && i.SEOVersion == revision
}

// ValidSEOText checks either an explicitly staged empty field or bounded plain
// text. A nil field on a V4 object represents absent WordPress metadata.
func ValidSEOText(value string, limit int) bool {
	return strings.TrimSpace(value) == value && utf8.ValidString(value) && utf8.RuneCountInString(value) <= limit && (limit != 140 || len(value) <= 512) &&
		!strings.ContainsAny(value, "<>") && !strings.ContainsFunc(value, unicode.IsControl)
}

func (f ReleaseFields) HasSEO() bool {
	return f.SEOAdapter != "" || f.SEOAdapterVersion != "" || f.SEOTitle != nil || f.MetaDescription != nil
}

// SEOSourceHash identifies the independent metadata snapshot before a proposal.
func (f ReleaseFields) SEOSourceHash() string {
	if !f.ValidSEO() {
		return ""
	}
	return (ReleaseFields{SEOAdapter: f.SEOAdapter, SEOAdapterVersion: f.SEOAdapterVersion,
		SEOTitle: f.SEOTitle, MetaDescription: f.MetaDescription}).Hash()
}

func (f ReleaseFields) ValidSEO() bool {
	return f.SEOAdapter == BridgeNativeSEO && ValidHash(f.SEOAdapterVersion) &&
		(f.SEOTitle == nil || ValidSEOText(*f.SEOTitle, 140)) &&
		(f.MetaDescription == nil || ValidSEOText(*f.MetaDescription, 260))
}

// BaseHash is the WordPress revision's original native content projection.
// V4 protects the separate metadata through full before and after hashes.
func (f ReleaseFields) BaseHash() string {
	f.SEOAdapter, f.SEOAdapterVersion, f.SEOTitle, f.MetaDescription = "", "", nil, nil
	return f.Hash()
}

func sameSEOValue(a, b *string) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}

type SEOHead struct {
	TitleCount       int    `json:"title_count"`
	Title            string `json:"title"`
	DescriptionCount int    `json:"description_count"`
	Description      string `json:"description"`
}

func (h SEOHead) Valid() bool {
	return h.TitleCount == 1 && utf8.RuneCountInString(h.Title) <= 512 &&
		(h.DescriptionCount == 0 && h.Description == "" || h.DescriptionCount == 1 && utf8.RuneCountInString(h.Description) <= 512)
}

func sameSEOHead(a, b *SEOHead) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}

func normalizedSEOHeadValue(raw string) string {
	return strings.Join(strings.Fields(raw), " ")
}

func (p *PublicPage) ObserveSEOHead() SEOHead {
	head := p.head
	p.SEOHead = &head
	p.SchemaCount = p.schemaCount
	return head
}

func (p *PublicPage) VerifyReleaseSEO(command ReleaseCommand) bool {
	head := p.ObserveSEOHead()
	if command.Grant.Action == RestoreRelease {
		return command.SEOOriginalHead != nil && head == *command.SEOOriginalHead
	}
	return head.Valid() && command.Fields.SEOTitle != nil && command.Fields.MetaDescription != nil &&
		head.Title == normalizedSEOHeadValue(*command.Fields.SEOTitle) && head.DescriptionCount == 1 &&
		head.Description == normalizedSEOHeadValue(*command.Fields.MetaDescription)
}
