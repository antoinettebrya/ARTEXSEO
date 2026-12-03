package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/Autumn-27/artex/internal/wordpress"
)

const SEOImageManifestContract = "SEOImageManifest@1"

type SEOImageManifest struct {
	Contract       string             `json:"contract"`
	Site           string             `json:"site_id"`
	Task           string             `json:"task_id"`
	Admission      string             `json:"topic_admission_id,omitempty"`
	Path           string             `json:"path"`
	Approval       string             `json:"approval_id"`
	Revision       int                `json:"proposal_revision"`
	Policy         string             `json:"release_policy_id"`
	PolicyRevision int                `json:"release_policy_revision"`
	ContentHash    string             `json:"content_hash"`
	TextQAHash     string             `json:"text_qa_hash"`
	Images         []SEOApprovedImage `json:"images"`
}

func buildSEOImageManifest(ctx context.Context, tx *sql.Tx, run *SEOContentRun, approval string, ev seoApprovalEvidence) ([]byte, error) {
	if !run.HasImagePlan() {
		return nil, nil
	}
	if run.ReleasePolicy == nil || run.ReleasePolicy.Images == nil || ev.article.Draft.Body == nil ||
		len(ev.article.Draft.Images) != *run.ImageCount {
		return nil, ErrSEOAutonomousConflict
	}
	current, err := readSEOReleasePolicy(ctx, tx, run.SiteID)
	if err != nil {
		return nil, err
	}
	if !current.Authorizes(run.ReleasePolicy) {
		return nil, ErrSEOAutonomousConflict
	}
	if err := current.currentOwner(ctx, tx); err != nil {
		return nil, err
	}
	images, err := ApprovedSEOImages(ctx, tx, run, ev.article.Revision, ev.article.Draft)
	if err != nil {
		return nil, err
	}
	if images == nil {
		images = []SEOApprovedImage{}
	}
	manifest := SEOImageManifest{Contract: SEOImageManifestContract, Site: run.SiteID, Task: run.TaskID,
		Admission: run.TopicAdmission, Path: run.TargetPath, Approval: approval, Revision: ev.article.Revision, Policy: run.ReleasePolicy.ID,
		PolicyRevision: run.ReleasePolicy.Revision, ContentHash: ev.article.ContentHash, TextQAHash: ev.final.OutputHash, Images: images}
	return json.Marshal(manifest)
}

func readSEOImageManifest(ctx context.Context, q seoReadRow, run *SEOContentRun, approval *SEOAutonomousApproval) (*SEOImageManifest, string, error) {
	if !run.HasImagePlan() {
		return nil, "", nil
	}
	if run.ReleasePolicy == nil || run.ReleasePolicy.Images == nil {
		return nil, "", ErrSEOAutonomousConflict
	}
	var raw []byte
	var digest string
	err := q.QueryRowContext(ctx, `SELECT record,sha256 FROM seo.image_manifests
WHERE (site_id,task_id,approval_id)=($1,$2,$3)`, run.SiteID, run.TaskID, approval.ID).Scan(&raw, &digest)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", ErrSEOAutonomousConflict
	}
	if err != nil {
		return nil, "", err
	}
	var m SEOImageManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, "", err
	}
	if m.Contract != SEOImageManifestContract || m.Site != run.SiteID || m.Task != run.TaskID ||
		m.Admission != run.TopicAdmission || m.Path != run.TargetPath ||
		m.Approval != approval.ID || m.Revision != approval.ProposalRevision || m.ContentHash != approval.ContentHash ||
		m.TextQAHash != approval.QAHash || m.Policy != run.ReleasePolicy.ID || m.PolicyRevision != run.ReleasePolicy.Revision ||
		len(m.Images) > *run.ImageCount || !wordpress.ValidHash(digest) {
		return nil, "", ErrSEOAutonomousConflict
	}
	canonical, err := json.Marshal(m)
	if err != nil {
		return nil, "", err
	}
	if seoDigest(canonical) != digest {
		return nil, "", ErrSEOAutonomousConflict
	}
	return &m, digest, nil
}
