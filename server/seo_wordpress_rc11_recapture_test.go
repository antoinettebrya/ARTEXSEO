package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/wordpress"
)

func testRC1PlainMetadataRecapture(t *testing.T) {
	t.Helper()
	ctx := t.Context()
	const path, oldVersion = "/rc1-seo-recapture/", "rc1-plain-before-v4"
	wp := newWPFixture(t)
	site := db.SEOSite{ID: wpFixtureSite, Origin: wpFixtureOrigin, Name: "SEO 字段补采隔离站", Language: "zh-cn", Pages: []string{"/", path}}
	f := newSEOImageWorkflowTestForSite(t, seoImageWorkflowCase{}, site, path)
	credential := wordpress.Credential{Login: "fixture-release", Signing: wp.credential.Signing,
		Password: strings.TrimSpace(string(wpFixtureFile(t, "ARTEX_WP_FIXTURE_RELEASE_PASSWORD")))}
	scope := &wpReleaseFixtureTransport{base: wp.transport.base}
	f.s.seoWordPressTransport = scope
	armSEOReleaseFixture(t, f.s, site, f.owner, seoReleaseWorkflowFixture{transport: scope, credential: credential})
	pilot := currentWPReleasePilot()
	client, err := wordpress.New(site.Origin, site.ID, credential, scope)
	if err != nil {
		t.Fatal(err)
	}
	profile, err := client.DiscoverCapabilities(ctx)
	if err != nil {
		t.Fatal(err)
	}
	identity, err := client.GetReleaseIdentity(ctx, profile.Identity)
	if err != nil {
		t.Fatal(err)
	}
	f.call(http.MethodPut, f.autonomous()+"/policy", db.SEOAutonomousPolicyChange{Revision: 1, Enabled: true, Settings: db.SEOAutonomousSettings{
		AllowedContentTypes: []string{"article"}, AllowedPaths: []string{path}, AllowedActions: []string{"update_body_blocks"},
		AllowedLanguages: []string{"zh-cn"}, MaxDailyProposals: 3, MaxDailyOperations: 3, MaxTaskTokens: 220000, MaxDailyTokens: 450000,
	}}, "", http.StatusOK)
	settings := db.SEOReleaseSettings{Enabled: true, SEOAdapter: wordpress.BridgeNativeSEO,
		Types: []string{"post"}, Paths: []string{path}, Statuses: []string{"publish"}, Actions: []string{wordpress.UpdateReleased},
		DailyUpdates: 2, DailyOperations: 3, TaskTokens: 220000, DailyTokens: 450000,
		AICostMode: db.SEOAIQualityCompletion, FinalQA: true, IndependentModels: true, Readback: true}
	var policy db.SEOReleasePolicy
	raw := f.call(http.MethodPut, f.autonomous()+"/release-policy", db.SEOReleasePolicyChange{Revision: 1, Settings: settings}, "", http.StatusOK)
	if err := json.Unmarshal(raw, &policy); err != nil || !identity.SupportsSEO(policy.SEOAdapter, policy.SEOAdapterVersion) {
		t.Fatalf("fixture policy failed to freeze the signed SEO adapter: %v", err)
	}
	before := seedRC1PlainSource(t, f, client, identity, path, oldVersion)
	sourceHash := before.Fields.SEOSourceHash()
	if !wordpress.ValidHash(sourceHash) {
		t.Fatal("isolated WordPress original SEO field digest is missing")
	}

	raw = f.call(http.MethodPost, f.autonomous()+"/tasks", db.SEOTaskRequest{Goal: "改进原文章并独立审核 SEO 字段", Paths: []string{"/", path},
		Content: &db.SEOContentRequest{Mode: "update", TargetPath: path, Language: "zh-cn"}}, "rc1-plain-recapture", http.StatusAccepted)
	var admitted db.SEOSharedTask
	if err := json.Unmarshal(raw, &admitted); err != nil || admitted.ID == "" {
		t.Fatalf("old-source task admission: %v", err)
	}
	prior := f.terminal(admitted.ID)
	priorApproval := assertRC1RecaptureApproval(t, f, prior, oldVersion)
	var stopped bool
	for _, stage := range prior.Workflow.Stages {
		if stage.Type == db.SEOReleaseStage && stage.Output != nil {
			var result db.SEOReleaseSummary
			if json.Unmarshal(stage.Output.Result, &result) == nil && result.Status == "blocked" && result.Reason == "source_recaptured" {
				stopped = true
			}
		}
	}
	unchanged, err := client.ReadSEOReleaseObject(ctx, identity, before.ID, path, false)
	if err != nil || !stopped || len(prior.Releases) != 0 || scope.posts.Load() != 0 ||
		unchanged.Version != before.Version || !unchanged.Fields.Equal(before.Fields) {
		t.Fatalf("old approval did not stop before all writes: release=%d sends=%d stopped=%v error=%v", len(prior.Releases), scope.posts.Load(), stopped, err)
	}
	var capturedVersion, bodyHash, metadataHash, editMode, captureOperationHash string
	if err := f.pg.QueryRowContext(ctx, `SELECT r.page_version_id,v.record#>>'{content,wordpress_body_sha256}',
v.record#>>'{content,wordpress_seo_sha256}',v.record#>>'{content,wordpress_edit_mode}',v.record#>>'{observed_wordpress,fields_hash}'
FROM seo.release_source_recaptures r JOIN seo.page_versions v ON (v.site_id,v.page_id,v.id)=(r.site_id,r.page_id,r.page_version_id)
WHERE (r.site_id,r.task_id,r.approval_id,r.connection_id,r.connection_revision)=($1,$2,$3,$4,$5)`,
		site.ID, prior.ID, priorApproval.ID, pilot.Connection, pilot.ConnectionRevision).
		Scan(&capturedVersion, &bodyHash, &metadataHash, &editMode, &captureOperationHash); err != nil ||
		capturedVersion == oldVersion || bodyHash != wordpress.Hash([]byte(before.Fields.Content)) ||
		metadataHash != sourceHash || editMode != db.SEOBodyPlain || captureOperationHash != before.Fields.Hash() {
		t.Fatalf("plain recapture did not preserve exact body and SEO evidence: %v", err)
	}

	defer runRC1SEOFixtureScheduler(t, f.s)()
	var nextID string
	waitSEOAcceptanceFor(t, 55*time.Second, "automatic plain metadata refresh admission", func() bool {
		err := f.pg.QueryRowContext(ctx, `SELECT task_id FROM seo.autonomous_content_runs
WHERE site_id=$1 AND record->>'source_recaptured_from_task_id'=$2`, site.ID, prior.ID).Scan(&nextID)
		return err == nil && nextID != prior.ID
	})
	followup := f.terminal(nextID)
	nextApproval := assertRC1RecaptureApproval(t, f, followup, capturedVersion)
	if nextApproval.ID == priorApproval.ID || nextApproval.QAID == priorApproval.QAID || nextApproval.SourceHash == priorApproval.SourceHash ||
		len(followup.Releases) != 1 || scope.posts.Load() != 1 {
		t.Fatalf("the scheduler must produce one new independently authorized update: approvals %s/%s releases=%d sends=%d",
			priorApproval.ID, nextApproval.ID, len(followup.Releases), scope.posts.Load())
	}
	result := followup.Releases[0]
	if result.Status != "verified" || result.Action != wordpress.UpdateReleased || result.Grant == nil || result.Receipt == nil || result.Observed == nil ||
		result.Receipt.Contract != wordpress.SEOPublishContract || result.Grant.Approval != nextApproval.ID ||
		result.Grant.SourceHash != nextApproval.SourceHash || result.Grant.QAHash != nextApproval.QAHash ||
		result.Grant.Policy != policy.ID || result.Grant.PolicyRevision != policy.Revision ||
		result.Grant.Before != before.Fields.Hash() || result.Grant.ObjectVersion != before.Version ||
		result.Public == nil || result.Public.BodyStatus != "matched" || result.Public.SEOHead == nil ||
		result.Public.SEOHead.Title != "独立搜索标题" || result.Public.SEOHead.Description != "按已核验资料编写的搜索说明" {
		t.Fatalf("V4 update did not publish and verify the newly approved metadata: %+v", result)
	}
	after, err := client.ReadSEOReleaseObject(ctx, identity, before.ID, path, false)
	if err != nil || after.Version != result.Receipt.Version || after.Version == before.Version ||
		after.Author != before.Author || after.URL != before.URL || after.Fields.Title != before.Fields.Title ||
		after.Fields.Hash() != result.Observed.Hash || after.Fields.SEOSourceHash() == sourceHash {
		t.Fatalf("independent V4 object readback did not confirm the approved update: %v", err)
	}
	var copies int
	if err := f.pg.QueryRowContext(ctx, `SELECT count(*) FROM seo.autonomous_content_runs
WHERE site_id=$1 AND record->>'source_recaptured_from_task_id'=$2`, site.ID, prior.ID).Scan(&copies); err != nil || copies != 1 {
		t.Fatalf("expected only one automatic follow-up: count=%d err=%v", copies, err)
	}
	t.Log("old plain source approval wrote zero times; automatic recapture froze body and SEO metadata; one new independent approval, one isolated Bridge update and verified SEO head")
}

func seedRC1PlainSource(t *testing.T, f *seoImageWorkflowTest, client wordpress.Connector, identity wordpress.ReleaseIdentity, path, version string) wordpress.ReleaseObject {
	t.Helper()
	const title = "普通文章原生标题"
	body, err := wpRenderReleaseBlocks([]wpDraftBlock{
		{Kind: "heading", Level: 2, Text: "Overview"}, {Kind: "paragraph", Text: "The capture describes the topic."},
	})
	if err != nil {
		t.Fatal(err)
	}
	rawID := wpFixtureCLI(t, "post", "create", "--post_status=publish", "--post_name="+strings.Trim(path, "/"),
		fmt.Sprintf("--post_author=%d", identity.User), "--post_title="+title, "--post_content="+body, "--porcelain")
	id, err := strconv.ParseInt(rawID, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	wpFixtureCLI(t, "post", "meta", "update", rawID, "_artexseo_seo_title", "原 SEO 标题")
	before, err := client.ReadSEOReleaseObject(t.Context(), identity, id, path, false)
	if err != nil || before.Fields.Content != body || before.Fields.Title != title || before.Fields.SEOTitle == nil ||
		*before.Fields.SEOTitle != "原 SEO 标题" || before.Fields.MetaDescription != nil {
		t.Fatalf("ordinary WordPress source could not be independently read: %v", err)
	}
	original := wpReleaseCapturedSource(before.Fields)
	if original == nil || original.WordPressEditMode != db.SEOBodyPlain || !wordpress.ValidHash(original.WordPressBodyHash) {
		t.Fatal("ordinary fixture did not use the strict plain-body contract")
	}
	raw, err := json.Marshal(map[string]any{
		"response_status": http.StatusOK, "final_url": before.URL,
		"content": map[string]any{"status": "complete", "truncated": false, "blocks": original.Blocks,
			"wordpress_body_sha256": original.WordPressBodyHash, "wordpress_edit_mode": original.WordPressEditMode,
			"metadata": map[string]string{"title": original.Title, "description": original.Description}},
	})
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Add(-time.Minute)
	f.exec(`INSERT INTO seo.pages(id,site_id,url_key,created_at,captured_at,record) VALUES($1,$2,$3,$4,$4,$5)`,
		"plain-metadata-fixture", f.site.ID, before.URL, at, raw)
	f.exec(`INSERT INTO seo.page_versions(id,site_id,page_id,created_at,record) VALUES($1,$2,$3,$4,$5)`,
		version, f.site.ID, "plain-metadata-fixture", at, raw)
	f.exec(`UPDATE seo.pages SET latest_version_id=$3 WHERE site_id=$1 AND id=$2`,
		f.site.ID, "plain-metadata-fixture", version)
	tx, err := f.pg.BeginSEOBridge(t.Context(), f.site.ID, f.owner)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Close()
	c, err := tx.Connection("")
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.RememberReleaseObject(c, path, before); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return before
}

func assertRC1RecaptureApproval(t *testing.T, f *seoImageWorkflowTest, task db.SEOSharedTask, version string) *db.SEOAutonomousApproval {
	t.Helper()
	if task.State != "completed" || task.Workflow == nil || task.AutonomousApproval == nil {
		t.Fatalf("missing completed shared approval: state=%s reason=%s", task.State, task.EndReason)
	}
	var proposalID string
	if err := f.pg.QueryRowContext(t.Context(), `SELECT proposal_id FROM seo.autonomous_approvals
WHERE (site_id,task_id,id)=($1,$2,$3)`, task.SiteID, task.ID, task.AutonomousApproval.ID).Scan(&proposalID); err != nil {
		t.Fatal(err)
	}
	tx, err := f.pg.BeginSEOBridge(t.Context(), task.SiteID, f.owner)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Close()
	proposal, err := tx.AutonomousProposal(proposalID, true)
	a := proposal.Approval
	if err != nil || a == nil || a.TargetRevision != version || a.ActorType != "system_policy" ||
		!wordpress.ValidHash(a.SourceHash) || !wordpress.ValidHash(a.QAHash) ||
		a.WriterModel.Selected == nil || a.ReviewerModel.Selected == nil || a.FinalModel.Selected == nil ||
		a.WriterModel.Selected.ProfileID == a.ReviewerModel.Selected.ProfileID ||
		a.WriterModel.Selected.ProfileID == a.FinalModel.Selected.ProfileID ||
		a.ReviewerModel.Selected.ProfileID == a.FinalModel.Selected.ProfileID {
		t.Fatalf("expected independent author, reviewer and final QA on %s: %+v %v", version, a, err)
	}
	return a
}
