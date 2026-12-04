package db

import "github.com/Autumn-27/artex/internal/wordpress"

const (
	seoMetadataEditorialContract        = 31
	seoMetadataImageEditorialContract   = 32
	seoMetadataManagedEditorialContract = 33
)

func SEOEditorialBase(version int) int {
	switch version {
	case seoMetadataEditorialContract:
		return SEOContentStageContract
	case seoMetadataImageEditorialContract:
		return SEOImageEditorialContract
	case seoMetadataManagedEditorialContract:
		return SEOManagedEditorialContract
	default:
		return version
	}
}

func SEOEditorialHasMetadata(version int) bool {
	return version != SEOEditorialBase(version)
}

func seoMetadataEditorialVersion(base int) int {
	switch base {
	case SEOContentStageContract:
		return seoMetadataEditorialContract
	case SEOImageEditorialContract:
		return seoMetadataImageEditorialContract
	case SEOManagedEditorialContract:
		return seoMetadataManagedEditorialContract
	default:
		return base
	}
}

func (a SEOArticleDraft) ApplySEOMetadata(fields wordpress.ReleaseFields) wordpress.ReleaseFields {
	if a.SEOAdapter != "" {
		fields.SEOAdapter, fields.SEOAdapterVersion = a.SEOAdapter, a.SEOAdapterVersion
		fields.SEOTitle, fields.MetaDescription = &a.SEOTitle, &a.MetaDescription
	}
	return fields
}

func (a SEOArticleDraft) validSEOMetadata(adapter, revision string) bool {
	if adapter == "" {
		return a.SEOAdapter == "" && a.SEOAdapterVersion == "" && a.SEOTitle == "" && a.MetaDescription == ""
	}
	return a.SEOAdapter == adapter && a.SEOAdapterVersion == revision &&
		a.SEOTitle != "" && a.MetaDescription != "" && a.ApplySEOMetadata(wordpress.ReleaseFields{}).ValidSEO()
}

func (r *SEOContentRun) SEOFieldsCapability() (string, string) {
	if r.ReleasePolicy == nil {
		return "", ""
	}
	return r.ReleasePolicy.SEOAdapter, r.ReleasePolicy.SEOAdapterVersion
}

// checkSEOMetadataRelease binds the actual command fields to the immutable QA
// draft, or for recovery to the original operation's exact raw and public state.
func (x *SEOReleaseTx) checkSEOMetadataRelease(a *SEOAutonomousApproval, article *SEOArticleVersion,
	action, parent string, fields wordpress.ReleaseFields, originalHead *wordpress.SEOHead) error {
	adapter, revision := x.run.SEOFieldsCapability()
	if adapter == "" {
		if fields.HasSEO() || originalHead != nil {
			return ErrSEOReleaseAuthority
		}
		return nil
	}
	if article == nil || article.ContentHash != a.ContentHash || !article.Draft.validSEOMetadata(adapter, revision) ||
		!fields.ValidSEO() || fields.SEOAdapter != adapter || fields.SEOAdapterVersion != revision ||
		(action == wordpress.UpdateReleased || action == wordpress.RestoreRelease) != (originalHead != nil) ||
		originalHead != nil && !originalHead.Valid() {
		return ErrSEOReleaseAuthority
	}
	if action != wordpress.RestoreRelease {
		if !fields.Equal(article.Draft.ApplySEOMetadata(fields)) {
			return ErrSEOReleaseAuthority
		}
		return nil
	}
	original, err := x.ReleaseOperation(parent)
	if err != nil {
		return err
	}
	if original == nil || original.Command.Grant.Approval != a.ID || original.Command.Grant.Action != wordpress.UpdateReleased ||
		original.Command.Grant.Task != x.run.TaskID || original.BeforeFields == nil || !fields.Equal(*original.BeforeFields) ||
		original.Command.SEOOriginalHead == nil || *originalHead != *original.Command.SEOOriginalHead {
		return ErrSEOReleaseAuthority
	}
	return nil
}
