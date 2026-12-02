package server

import (
	"context"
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

const (
	seoRecapturePath    = "/r621-recapture/"
	seoSourceDriftPath  = "/r621-source-drift/"
	seoHashedSourcePath = "/r621-structured/"
	seoLegacySourcePath = "/r621-legacy/"
	seoBeforeSource     = "Wait... The original text has 12x34 examples."
	seoAfterSource      = "Wait... The revised text has 12x34 examples."
)

var seoSourceUpdatePaths = []string{seoRecapturePath, seoSourceDriftPath, seoHashedSourcePath, seoLegacySourcePath}

func seoSourceUpdateDraft(input db.SEOEditorialInput) db.SEOArticleDraft {
	draft := editorialTestDraft(input, false)
	draft.Sections = []db.SEOArticleSection{
		{Level: 2, Heading: "Keep the layout", Paragraphs: []string{seoAfterSource}},
		{Level: 2, Heading: "Summary", Paragraphs: []string{"Keep the ending."}},
	}
	draft.Citations[0].Claim = "The captured source contains an example."
	return draft
}

func runSEOSourceUpdateAcceptance(t *testing.T, s *Server, site db.SEOSite, owner string,
	wp *seoReleaseWorkflowFixture, call seoAcceptanceCall) {
	t.Helper()
	ctx, pg := t.Context(), s.m.pg
	client, err := wordpress.New(site.Origin, site.ID, wp.credential, wp.transport)
	if err != nil {
		t.Fatal(err)
	}
	pilot := currentWPReleasePilot()
	profile, err := client.DiscoverCapabilities(ctx)
	if err != nil {
		t.Fatal(err)
	}
	identity, err := client.GetReleaseIdentity(ctx, profile.Identity)
	if err != nil {
		t.Fatal(err)
	}
	structured, _ := releaseFixtureBodies(t)
	base := "/api/seo/v1/sites/" + site.ID + "/autonomous"

	readObject := func(t *testing.T, path string, id int64) wordpress.ReleaseObject {
		t.Helper()
		object, err := client.ReadReleaseObject(ctx, identity, id, path)
		if err != nil {
			t.Fatalf("read isolated WordPress source %s: %v", path, err)
		}
		return object
	}
	archive := func(t *testing.T, path string, fields wordpress.ReleaseFields, withHash bool) (wordpress.ReleaseObject, string) {
		t.Helper()
		slug := strings.Trim(path, "/")
		id, err := strconv.ParseInt(wpFixtureCLI(t, "post", "create", "--post_status=publish", "--post_name="+slug,
			fmt.Sprintf("--post_author=%d", identity.User), "--post_title="+fields.Title, "--post_content="+fields.Content, "--porcelain"), 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		object := readObject(t, path, id)
		if object.Fields != fields || object.URL != site.Origin+path {
			t.Fatalf("fixture post differs from its source: %+v", object)
		}
		public, err := client.ProbeReleasedPage(ctx, path, false)
		public.VerifyBody(object.Fields.Content)
		if err != nil || public.Status != http.StatusOK || public.BodyStatus != "matched" {
			t.Fatalf("public source verification: %+v, %v", public, err)
		}
		original := wpReleaseCapturedSource(object.Fields)
		if original == nil {
			t.Fatal("could not extract editable slots from fixture post")
		}
		content := map[string]any{
			"status": "complete", "truncated": false, "blocks": original.Blocks,
			"metadata": map[string]string{"title": original.Title, "description": original.Description},
		}
		if withHash {
			content["wordpress_body_sha256"] = original.WordPressBodyHash
		}
		raw, err := json.Marshal(map[string]any{
			"response_status": public.Status, "final_url": public.URL, "content": content,
		})
		if err != nil {
			t.Fatal(err)
		}
		version := slug + "-source-v1"
		at := time.Now().UTC().Add(-time.Minute)
		if _, err := pg.ExecContext(ctx, `INSERT INTO seo.pages(id,site_id,url_key,created_at,captured_at,record)
VALUES($1,$2,$3,$4,$4,$5)`, slug, site.ID, object.URL, at, raw); err != nil {
			t.Fatal(err)
		}
		if _, err := pg.ExecContext(ctx, `INSERT INTO seo.page_versions(id,site_id,page_id,created_at,record)
VALUES($1,$2,$3,$4,$5)`, version, site.ID, slug, at, raw); err != nil {
			t.Fatal(err)
		}
		if _, err := pg.ExecContext(ctx, `UPDATE seo.pages SET latest_version_id=$3 WHERE site_id=$1 AND id=$2`,
			site.ID, slug, version); err != nil {
			t.Fatal(err)
		}
		tx, err := pg.BeginSEOBridge(ctx, site.ID, owner)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Close()
		conn, err := tx.Connection(pilot.Connection)
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.RememberReleaseObject(conn, path, object); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		return object, version
	}
	detail := func(t *testing.T, id string) db.SEOSharedTask {
		t.Helper()
		task, err := pg.GetSEOSharedTask(ctx, site.ID, id)
		if err != nil {
			t.Fatal(err)
		}
		return task
	}
	await := func(t *testing.T, id string) db.SEOSharedTask {
		t.Helper()
		var done db.SEOSharedTask
		waitSEOAcceptanceFor(t, 25*time.Second, "source-bound workflow "+id, func() bool {
			done = detail(t, id)
			return done.State == "completed" || done.State == "failed"
		})
		return done
	}
	submit := func(t *testing.T, path string) db.SEOSharedTask {
		t.Helper()
		request := fmt.Sprintf(`{"goal":"Improve the archived WordPress article","paths":[%q],"content":{"mode":"update","target_path":%q,"language":"en"}}`, path, path)
		var admitted db.SEOSharedTask
		raw := call(http.MethodPost, base+"/tasks", request, "update-"+strings.Trim(path, "/"), http.StatusAccepted)
		if err := json.Unmarshal(raw, &admitted); err != nil || admitted.ID == "" {
			t.Fatalf("could not identify accepted task: %v", err)
		}
		return await(t, admitted.ID)
	}
	approval := func(t *testing.T, task db.SEOSharedTask, version string) *db.SEOAutonomousApproval {
		t.Helper()
		if task.State != "completed" || task.AutonomousApproval == nil {
			t.Fatalf("no completed machine approval for archive version %s: state=%s workflow=%+v", version, task.State, task.Workflow)
		}
		var id string
		if err := pg.QueryRowContext(ctx, `SELECT proposal_id FROM seo.autonomous_approvals WHERE (site_id,task_id,id)=($1,$2,$3)`,
			site.ID, task.ID, task.AutonomousApproval.ID).Scan(&id); err != nil {
			t.Fatal(err)
		}
		tx, err := pg.BeginSEOBridge(ctx, site.ID, owner)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Close()
		proposal, err := tx.AutonomousProposal(id, true)
		if err != nil {
			t.Fatal(err)
		}
		a := proposal.Approval
		if a == nil || a.TaskID != task.ID || a.TargetRevision != version ||
			a.ActorType != "system_policy" || a.QAID == "" || !wordpress.ValidHash(a.QAHash) || !wordpress.ValidHash(a.SourceHash) ||
			a.WriterModel.Selected == nil || a.ReviewerModel.Selected == nil || a.FinalModel.Selected == nil ||
			a.WriterModel.Selected.ProfileID == a.ReviewerModel.Selected.ProfileID ||
			a.WriterModel.Selected.ProfileID == a.FinalModel.Selected.ProfileID ||
			a.ReviewerModel.Selected.ProfileID == a.FinalModel.Selected.ProfileID {
			t.Fatalf("the archive did not drive independent QA and machine approval at version %s: state=%s approval=%+v workflow=%+v",
				version, task.State, a, task.Workflow)
		}
		if task.Workflow == nil {
			t.Fatal("missing shared stage ledger")
		}
		for _, stage := range task.Workflow.Stages {
			if stage.ID == a.FinalModel.StageID && stage.Type == "final_qa" && stage.Dispatch != nil && stage.State == "succeeded" {
				return a
			}
		}
		t.Fatal("machine approval did not bind to an executed Final QA stage")
		return nil
	}
	assertBlocked := func(t *testing.T, task db.SEOSharedTask, reason string) {
		t.Helper()
		if len(task.Releases) != 0 || task.Workflow == nil {
			t.Fatalf("blocked release unexpectedly reserved an operation: %+v", task.Releases)
		}
		for _, stage := range task.Workflow.Stages {
			if stage.Type != db.SEOReleaseStage || stage.Output == nil {
				continue
			}
			var result db.SEOReleaseSummary
			if err := json.Unmarshal(stage.Output.Result, &result); err != nil || result.Status != "blocked" || result.Reason != reason {
				t.Fatalf("expected blocked release %s: %+v %v", reason, result, err)
			}
			return
		}
		t.Fatal("no durable release stage output")
	}
	assertVerified := func(t *testing.T, task db.SEOSharedTask, before wordpress.ReleaseObject, path, version string, withProof bool) {
		t.Helper()
		a := approval(t, task, version)
		if len(task.Releases) != 1 {
			t.Fatalf("expected a single release: %+v", task.Releases)
		}
		result := task.Releases[0]
		if result.Action != wordpress.UpdateReleased || result.Status != "verified" || result.Grant == nil ||
			result.Grant.Approval != a.ID || result.Grant.SourceHash != a.SourceHash || result.Grant.QAHash != a.QAHash ||
			result.Grant.ObjectID != before.ID || result.Grant.ObjectVersion != before.Version ||
			result.Receipt == nil || result.Observed == nil || result.Public == nil || result.Public.BodyStatus != "matched" {
			t.Fatalf("shared release did not bind QA, source and verified readbacks: %+v", result)
		}
		tx, err := pg.BeginSEOBridge(ctx, site.ID, owner)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Close()
		op, err := tx.ReleaseOperation(result.ID)
		if err != nil || op == nil {
			t.Fatalf("no durable prepared release: %v", err)
		}
		body := op.Command.Body
		if (body != nil) != withProof || withProof &&
			(body.Contract != wordpress.BodyContract || body.Source != wordpress.Hash([]byte(before.Fields.Content))) {
			t.Fatalf("prepared release source proof does not match expected mode: %+v", body)
		}
		after := readObject(t, path, before.ID)
		want := before.Fields
		want.Content = strings.Replace(want.Content, seoBeforeSource, seoAfterSource, 1)
		if after.Version != result.Receipt.Version || after.Version == before.Version || after.Fields != want ||
			result.Observed.Hash != after.Fields.Hash() {
			t.Fatal("the saved object changed outside the authorized paragraph or did not verify")
		}
	}

	t.Run("MissingHashReapproved", func(t *testing.T) {
		before, oldVersion := archive(t, seoRecapturePath, structured, false)
		writes := wp.transport.posts.Load()
		prior := submit(t, seoRecapturePath)
		oldApproval := approval(t, prior, oldVersion)
		assertBlocked(t, prior, "source_recaptured")
		if wp.transport.posts.Load() != writes || readObject(t, seoRecapturePath, before.ID).Version != before.Version {
			t.Fatal("the unbound historical approval wrote to WordPress")
		}
		var version, sourceHash string
		if err := pg.QueryRowContext(ctx, `SELECT r.page_version_id,v.record#>>'{content,wordpress_body_sha256}'
FROM seo.release_source_recaptures r JOIN seo.page_versions v ON (v.site_id,v.page_id,v.id)=(r.site_id,r.page_id,r.page_version_id)
WHERE (r.site_id,r.task_id,r.approval_id)=($1,$2,$3)`, site.ID, prior.ID, oldApproval.ID).Scan(&version, &sourceHash); err != nil ||
			version == oldVersion || sourceHash != wordpress.Hash([]byte(before.Fields.Content)) {
			t.Fatalf("recapture did not archive the exact raw body as a fresh version: %q %q %v", version, sourceHash, err)
		}
		if _, err := pg.ExecContext(ctx, `UPDATE seo.release_source_recaptures SET page_version_id=$3 WHERE (site_id,task_id)=($1,$2)`,
			site.ID, prior.ID, oldVersion); err == nil {
			t.Fatal("source recapture lineage was mutable")
		}
		scheduleCtx, cancel := context.WithCancel(ctx)
		scheduler := newScheduler(s)
		scheduler.tick = 150 * time.Millisecond
		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			scheduler.Run(scheduleCtx)
		}()
		defer func() {
			cancel()
			<-stopped
		}()
		var next string
		waitSEOAcceptance(t, "one recapture follow-up", func() bool {
			err := pg.QueryRowContext(ctx, `SELECT task_id FROM seo.autonomous_content_runs
WHERE site_id=$1 AND record->>'source_recaptured_from_task_id'=$2`, site.ID, prior.ID).Scan(&next)
			return err == nil && next != prior.ID
		})
		followup := await(t, next)
		newApproval := approval(t, followup, version)
		if newApproval.ID == oldApproval.ID || newApproval.QAID == oldApproval.QAID || newApproval.SourceHash == oldApproval.SourceHash {
			t.Fatal("follow-up reused the prior proposal authorization or QA evidence")
		}
		assertVerified(t, followup, before, seoRecapturePath, version, true)
		waitSEOAcceptance(t, "the verified follow-up's immediate monitor", func() bool {
			for _, item := range detail(t, next).Monitoring {
				if item.Hours == 0 && item.Status == "completed" {
					return true
				}
			}
			return false
		})
		if wp.transport.posts.Load()-writes != 1 || len(detail(t, prior.ID).Releases) != 0 {
			t.Fatal("recapture did not result in exactly one authorized WordPress POST")
		}
		var count int
		if err := pg.QueryRowContext(ctx, `SELECT count(*) FROM seo.autonomous_content_runs
WHERE site_id=$1 AND record->>'source_recaptured_from_task_id'=$2`, site.ID, prior.ID).Scan(&count); err != nil || count != 1 {
			t.Fatalf("scheduler did not admit exactly one follow-up: %d %v", count, err)
		}
		t.Log("the old archive wrote zero times and the independently approved recapture wrote once")
	})
	t.Run("ChangedSourceBlocked", func(t *testing.T) {
		before, version := archive(t, seoSourceDriftPath, structured, true)
		changed := strings.Replace(before.Fields.Content, "Keep item 30.", "Independently edited item.", 1)
		wpFixtureCLI(t, "post", "update", strconv.FormatInt(before.ID, 10), "--post_content="+changed)
		writes := wp.transport.posts.Load()
		task := submit(t, seoSourceDriftPath)
		approval(t, task, version)
		assertBlocked(t, task, "target_or_capability_changed")
		if wp.transport.posts.Load() != writes || readObject(t, seoSourceDriftPath, before.ID).Fields.Content != changed {
			t.Fatal("stale approved source overwrote an independently edited protected block")
		}
		t.Log("changed source wrote zero times")
	})
	t.Run("StructuredUpdatePreservesBytes", func(t *testing.T) {
		before, version := archive(t, seoHashedSourcePath, structured, true)
		writes := wp.transport.posts.Load()
		assertVerified(t, submit(t, seoHashedSourcePath), before, seoHashedSourcePath, version, true)
		if wp.transport.posts.Load()-writes != 1 {
			t.Fatal("bound structured update did not send exactly one POST")
		}
		t.Log("structured update wrote once and retained all other raw bytes")
	})
	t.Run("LegacyPlainUpdate", func(t *testing.T) {
		fields := structured
		fields.Content, err = wpRenderReleaseBlocks([]wpDraftBlock{
			{Kind: "heading", Level: 2, Text: "Keep the layout"}, {Kind: "paragraph", Text: seoBeforeSource},
			{Kind: "heading", Level: 2, Text: "Summary"}, {Kind: "paragraph", Text: "Keep the ending."},
		})
		if err != nil {
			t.Fatal(err)
		}
		before, version := archive(t, seoLegacySourcePath, fields, false)
		writes := wp.transport.posts.Load()
		assertVerified(t, submit(t, seoLegacySourcePath), before, seoLegacySourcePath, version, false)
		if wp.transport.posts.Load()-writes != 1 {
			t.Fatal("legacy plain update did not send exactly one POST")
		}
		t.Log("legacy strict plain text wrote once")
	})
}
