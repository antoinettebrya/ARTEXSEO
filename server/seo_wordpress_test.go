package server

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/wordpress"
	"github.com/google/uuid"
)

const wpFixtureSite = "wp-fixture"
const wpFixtureOrigin = "https://wp.r4.test"
const wpFixtureRoute = "/api/seo/v1/sites/" + wpFixtureSite + "/wordpress"

type wpFixtureTransport struct {
	base   http.RoundTripper
	drop   atomic.Bool
	hide   atomic.Bool
	tamper atomic.Bool
	sends  atomic.Int32
	posts  atomic.Int32
}

func (f *wpFixtureTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method == http.MethodPost {
		f.posts.Add(1)
	}
	post := r.Method == "POST" && strings.HasSuffix(r.URL.Path, "artexseo/v2/executions")
	if post {
		f.sends.Add(1)
		if f.tamper.Swap(false) {
			raw, err := io.ReadAll(r.Body)
			r.Body.Close()
			var body map[string]any
			if err != nil || json.Unmarshal(raw, &body) != nil {
				return nil, errors.New("fixture cannot read the signed action")
			}
			body["plan"] = body["plan"].(string) + " "
			changed, _ := json.Marshal(body)
			r = r.Clone(r.Context())
			r.Body = io.NopCloser(bytes.NewReader(changed))
			r.ContentLength = int64(len(changed))
		}
	}
	if f.hide.Load() && strings.Contains(r.URL.Path, "/artexseo/v2/executions/") {
		return nil, errors.New("test hides the receipt until recovery")
	}
	res, err := f.base.RoundTrip(r)
	if err == nil && post && f.drop.Swap(false) {
		res.Body.Close()
		return nil, errors.New("simulated loss after WordPress committed")
	}
	return res, err
}

type wpFixture struct {
	t                                  *testing.T
	pg                                 *db.DB
	s                                  *Server
	router                             http.Handler
	transport                          *wpFixtureTransport
	credential                         wordpress.Credential
	owner, viewer, reviewer, requester string
	session                            map[string]string
	admin                              string
}

func wpFixtureFile(t *testing.T, key string) []byte {
	t.Helper()
	b, err := os.ReadFile(os.Getenv(key))
	if err != nil {
		t.Fatal(key, "fixture unavailable")
	}
	return b
}

func newWPFixture(t *testing.T) *wpFixture {
	t.Helper()
	addr := os.Getenv("ARTEX_WP_FIXTURE_ADDR")
	if addr == "" {
		if os.Getenv("ARTEX_WP_FIXTURE_REQUIRED") == "1" {
			t.Fatal("required ARTEX_WP_FIXTURE_ADDR is missing")
		}
		t.Skip("run integrations/wordpress/test/isolated.sh for the isolated WordPress")
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil || host != "127.0.0.1" {
		t.Fatal("fixture must be on loopback")
	}
	ca := x509.NewCertPool()
	if !ca.AppendCertsFromPEM(wpFixtureFile(t, "ARTEX_WP_FIXTURE_CERT")) {
		t.Fatal("invalid fixture TLS CA")
	}
	transport := &wpFixtureTransport{base: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: ca, MinVersion: tls.VersionTLS12},
		DialContext: func(ctx context.Context, network, dest string) (net.Conn, error) {
			if dest != "wp.r4.test:443" {
				return nil, errors.New("fixture is restricted to its isolated site")
			}
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		}}}
	t.Cleanup(transport.base.(*http.Transport).CloseIdleConnections)
	pg := seoRuntimeTestDB(t)
	m := &Manager{pg: pg, legacyHistoryOnly: true, tasks: map[string]*Task{}}
	s := &Server{m: m, engine: NewEngine(m), ctx: t.Context(), jwtKey: []byte("wp-isolated-test-signing-key"), skillDir: "../skills", seoWordPressTransport: transport}
	if err := s.prepareSEORegistry(); err != nil {
		t.Fatal(err)
	}
	for _, site := range []db.SEOSite{
		{ID: wpFixtureSite, Name: "Fixture WordPress", Origin: wpFixtureOrigin, Pages: []string{"/", "/draft", "/link-target", "/other-draft"}},
		{ID: "second-site", Name: "Second site", Origin: "https://other.r4.test"},
	} {
		if _, err := pg.RegisterSEOSite(t.Context(), site); err != nil {
			t.Fatal(err)
		}
	}
	token, err := signJWT(s.jwtKey)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("ARTEX_SEO_WORDPRESS_WRITE_PILOT", "")
	t.Setenv("ARTEX_SEO_PUBLIC_ORIGIN", "")
	f := &wpFixture{t: t, pg: pg, s: s, router: s.Handler(), transport: transport, admin: token, session: map[string]string{},
		credential: wordpress.Credential{Login: "fixture-pilot", Password: strings.TrimSpace(string(wpFixtureFile(t, "ARTEX_WP_FIXTURE_PASSWORD"))),
			Signing: os.Getenv("ARTEX_WP_FIXTURE_KEY")}}
	f.owner = f.member("fixture-owner", "site_owner", wpFixtureSite)
	f.viewer = f.member("fixture-viewer", "read_only", wpFixtureSite)
	f.reviewer = f.member("fixture-reviewer", "seo_approver", wpFixtureSite)
	f.requester = f.member("fixture-requester", "seo_requester", wpFixtureSite)
	f.member("other-owner", "site_owner", "second-site")
	return f
}

func (f *wpFixture) member(login, role, site string) string {
	f.t.Helper()
	id := uuid.NewString()
	key := strings.ReplaceAll(uuid.NewString(), "-", "")
	raw, _ := hex.DecodeString(key + key)
	token := base64.RawURLEncoding.EncodeToString(raw)
	f.session[id] = token
	f.exec(`INSERT INTO seo.accounts(id,login,password_hash,created_at)
VALUES($1,$2,'$argon2id$v=19$fixture',now())`, id, login)
	f.exec(`INSERT INTO seo.site_memberships(site_id,account_id,role,created_at,updated_at)
VALUES($1,$2,$3,now(),now())`, site, id, role)
	f.exec(`INSERT INTO seo.account_sessions(token_hash,account_id,auth_version,created_at,expires_at)
VALUES($1,$2,1,now(),now()+interval '1 hour')`, wordpress.Hash(raw), id)
	return id
}

func (f *wpFixture) exec(query string, args ...any) {
	f.t.Helper()
	if _, err := f.pg.Exec(query, args...); err != nil {
		f.t.Fatalf("fixture SQL: %v: %s", err, query)
	}
}

func (f *wpFixture) request(method, path, member string, body any, key string, want int, out any) {
	f.t.Helper()
	r := f.requestFor(method, path, member, body, key)
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, r)
	if w.Code != want || strings.Contains(w.Body.String(), f.credential.Password) || strings.Contains(w.Body.String(), f.credential.Signing) {
		f.t.Fatalf("%s %s got %d want %d: %s", method, path, w.Code, want, w.Body.String())
	}
	if out != nil {
		if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
			f.t.Fatal(err)
		}
	}
}

func (f *wpFixture) requestFor(method, path, member string, body any, key string) *http.Request {
	raw, _ := json.Marshal(body)
	r := httptest.NewRequest(method, "https://workspace.r4.test"+path, bytes.NewReader(raw)).WithContext(f.t.Context())
	r.Header.Set("Origin", "https://workspace.r4.test")
	r.Header.Set("Content-Type", "application/json")
	if key != "" {
		r.Header.Set("Idempotency-Key", key)
	}
	if member == "admin" {
		r.Header.Set("Authorization", "Bearer "+f.admin)
	} else if key, ok := f.session[member]; ok {
		r.AddCookie(&http.Cookie{Name: seoMemberCookie, Value: key})
		r = r.WithContext(context.WithValue(r.Context(), seoMemberKey{}, db.SEOMember{ID: member}))
	}
	return r
}

func (f *wpFixture) connect(cred wordpress.Credential, remote string, revision, want int) db.SEOBridgeConnection {
	f.t.Helper()
	payload := struct {
		wordpress.Credential
		Remote   string `json:"remote_site_identity"`
		Revision int    `json:"expected_revision"`
	}{cred, remote, revision}
	var c db.SEOBridgeConnection
	var out any
	if want == 200 {
		out = &c
	}
	f.request("PUT", wpFixtureRoute, "admin", payload, "", want, out)
	return c
}

func (f *wpFixture) arm(c db.SEOBridgeConnection) {
	f.t.Helper()
	path := filepath.Join(f.t.TempDir(), "pilot.json")
	policy := db.SEOBridgePilot{Site: c.Site, Remote: c.Remote, Connection: c.ID, ProfileHash: c.ProfileHash,
		Actions:  []string{"create_body_draft", "update_title", "update_body_blocks", "update_image_alt", "add_internal_links"},
		Statuses: []string{"draft"}, MaxActions: 6, MaxDaily: 30}
	body, _ := json.Marshal(policy)
	if err := os.WriteFile(path, body, 0600); err != nil {
		f.t.Fatal(err)
	}
	f.t.Setenv("ARTEX_SEO_WORDPRESS_PILOT_FILE", path)
	f.t.Setenv("ARTEX_SEO_WORDPRESS_WRITE_PILOT", "1")
}

type wpFixtureApprovalSubject struct {
	kind, proposal, task, stage, content, inputs string
	revision                                     int
}

func (f *wpFixture) insertApproval(subject wpFixtureApprovalSubject, scope db.SEOBridgeScope, parent string) string {
	f.t.Helper()
	id := uuid.NewString()
	tx, err := f.pg.BeginTx(f.t.Context(), nil)
	if err != nil {
		f.t.Fatal(err)
	}
	defer tx.Rollback()
	e := func(q string, args ...any) {
		f.t.Helper()
		if _, err := tx.Exec(q, args...); err != nil {
			f.t.Fatalf("fixture approval SQL: %s: %v", q, err)
		}
	}
	e(`INSERT INTO seo.approvals(id,site_id,proposal_type,proposal_id,proposal_revision,proposal_content_hash,proposal_inputs_hash,
qa_task_id,qa_stage_id,action_count,dependency_count,created_at,expires_at,record)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,1,1,now(),now()+interval '2 hours',
jsonb_build_object('contract_version','Approval@1','site_id',$2::text,'approval_id',$1::uuid::text,
'subject',jsonb_build_object('proposal_type',$3::text,'proposal_id',$4::text,'proposal_revision',$5::integer,
'proposal_content_hash',$6::text,'proposal_inputs_hash',$7::text),
'qa_binding',jsonb_build_object('qa_task_id',$8::text,'qa_stage_id',$9::text,'qa_status','passed',
'qa_inputs_hash',$7::text,'qa_native_inputs_hash',$7::text,'qa_content_hash',$6::text,'qa_revision',$5::integer,'qa_mode','live',
'qa_created_at',(SELECT updated_at FROM seo.tasks WHERE site_id=$2 AND id=$8)),
'requester',jsonb_build_object('kind','account','id',$10::text),
'policy_snapshot',jsonb_build_object('requester_approver_separation',true)))`,
		id, wpFixtureSite, subject.kind, subject.proposal, subject.revision, subject.content, subject.inputs, subject.task, subject.stage, f.requester)
	raw, _ := json.Marshal(map[string]any{"action_id": scope.ID, "action_type": scope.Type, "locator": scope.Locator,
		"target_page_id": wpNil(scope.PageID), "target_page_version_id": wpNil(scope.PageVersion), "planned_path": wpNil(scope.PlannedPath),
		"link_destination_page_id": wpNil(scope.DestinationID), "link_destination_page_version_id": wpNil(scope.DestinationVersion),
		"expected_before_hash": scope.BeforeHash, "approved_after_hash": scope.AfterHash, "operation_payload_hash": scope.PayloadHash})
	e(`INSERT INTO seo.approval_actions(id,site_id,approval_id,ordinal,action_type,page_id,page_version_id,planned_path,destination_page_id,destination_version_id,record)
VALUES($1,$2,$3,1,$4,NULLIF($5,''),NULLIF($6,''),NULLIF($7,''),NULLIF($8,''),NULLIF($9,''),$10)`,
		scope.ID, wpFixtureSite, id, scope.Type, scope.PageID, scope.PageVersion, scope.PlannedPath, scope.DestinationID, scope.DestinationVersion, string(raw))
	e(`INSERT INTO seo.approval_dependencies(site_id,approval_id,ordinal,kind,object_id,version_id,revision,content_hash)
VALUES($1,$2,1,'qa',$3,'',$4,$5)`, wpFixtureSite, id, subject.task, subject.revision, subject.content)
	e(`INSERT INTO seo.approval_events(id,site_id,approval_id,version,event_type,status,actor_kind,actor_id,reason_code,created_at)
VALUES($1,$2,$3,1,'requested','pending','account',$4,'requested',now())`, uuid.NewString(), wpFixtureSite, id, f.requester)
	if parent != "" {
		result, err := tx.Exec(`INSERT INTO seo.approval_reapprovals
(site_id,approval_id,supersedes_approval_id,parent_status,parent_version,parent_content_hash,reason_code,review_note)
SELECT site_id,$1,id,status,version,proposal_content_hash,'proposal_updated','Reviewed by an independent QA stage'
FROM seo.approvals WHERE site_id=$2 AND id=$3`, id, wpFixtureSite, parent)
		if err != nil {
			f.t.Fatal(err)
		}
		if count, err := result.RowsAffected(); err != nil || count != 1 {
			f.t.Fatalf("reapproval must record one parent: %d %v", count, err)
		}
	}
	if err := tx.Commit(); err != nil {
		f.t.Fatal(err)
	}
	return id
}

func wpNil(s string) any {
	if s == "" {
		return nil
	}
	return s
}

const wpFixtureQAStage = "qa-stage"

func (f *wpFixture) seedTask(id, kind, stage string) {
	f.t.Helper()
	f.exec(`INSERT INTO seo.tasks(id,site_id,kind,state,revision,created_at,updated_at,record)
VALUES($1,$2,$3,'completed',1,now(),now(),jsonb_build_object('stages',
 jsonb_build_array(jsonb_build_object('id',$4::text,'role','seo_qa','task_id',$1::text,'state','completed'))))`, id, wpFixtureSite, kind, stage)
}

func (f *wpFixture) seedReport() {
	f.t.Helper()
	f.seedTask("report-task", "analysis", wpFixtureQAStage)
	// The report's current revision reference is deferred during creation.
	tx, err := f.pg.Begin()
	if err != nil {
		f.t.Fatal(err)
	}
	defer tx.Rollback()
	_, err = tx.Exec(`INSERT INTO seo.reports(id,site_id,latest_version,created_at,record) VALUES('report',$1,1,now(),'{}')`, wpFixtureSite)
	if err == nil {
		_, err = tx.Exec(`INSERT INTO seo.report_versions(id,site_id,report_id,task_id,version,profile_version,created_at,record)
VALUES('report-v1',$1,'report','report-task',1,1,now(),'{}')`, wpFixtureSite)
	}
	if err != nil {
		f.t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		f.t.Fatal(err)
	}
}

func (f *wpFixture) seedTitle(c db.SEOBridgeConnection, o wordpress.Object, next string, typ string) string {
	f.t.Helper()
	subject, scope := f.seedTitleProposal(c, o, next, typ)
	return f.insertApproval(subject, scope, "")
}

func (f *wpFixture) seedTitleProposal(c db.SEOBridgeConnection, o wordpress.Object, next, action string) (wpFixtureApprovalSubject, db.SEOBridgeScope) {
	f.t.Helper()
	base := uuid.NewString()
	page, version, task, proposal := base+"-page", base+"-page-version", base+"-task", base+"-proposal"
	f.seedTask(task, "page_proposal", wpFixtureQAStage)
	content, inputs := wordpress.Hash([]byte(proposal)), wordpress.Hash([]byte("inputs"))
	signals := map[string]string{"wp_connection": c.ID, "wp_id": strconv.FormatInt(o.ID, 10), "wp_version": o.Version(), "wp_fields_hash": wordpress.Digest(o.Values())}
	raw, _ := json.Marshal(map[string]any{"source_type": "wordpress_edit_draft", "signals": signals})
	f.exec(`INSERT INTO seo.pages(id,site_id,url_key,created_at,captured_at,record) VALUES($1,$2,'/draft',now(),now(),'{}')
ON CONFLICT(site_id,url_key) DO NOTHING`, page, wpFixtureSite)
	if err := f.pg.QueryRow(`SELECT id FROM seo.pages WHERE site_id=$1 AND url_key='/draft'`, wpFixtureSite).Scan(&page); err != nil {
		f.t.Fatal(err)
	}
	f.exec(`INSERT INTO seo.page_versions(id,site_id,page_id,created_at,record) VALUES($1,$2,$3,now(),$4)`, version, wpFixtureSite, page, string(raw))
	f.exec(`UPDATE seo.pages SET latest_version_id=$2 WHERE id=$1`, page, version)
	f.exec(`INSERT INTO seo.change_proposals(id,site_id,created_task_id,latest_task_id,source_task_id,report_id,report_version,page_id,base_version_id,latest_revision,created_at,record)
VALUES($1,$2,$3,$3,'report-task','report',1,$4,$5,1,now(),'{}')`, proposal, wpFixtureSite, task, page, version)
	subject := wpFixtureApprovalSubject{
		kind: "page_proposal", proposal: proposal, task: task, stage: wpFixtureQAStage, content: content, inputs: inputs, revision: 1,
	}
	f.seedTitleRevision(subject, *o.Title.Raw, next)
	return subject, db.SEOBridgeScope{Type: action, ID: uuid.NewString(), Locator: "head/title",
		PageID: page, PageVersion: version, BeforeHash: wordpress.Digest(o.Title.Raw), AfterHash: wordpress.Digest(next), PayloadHash: content}
}

func (f *wpFixture) seedTitleRevision(subject wpFixtureApprovalSubject, before, after string) {
	f.t.Helper()
	f.exec(`INSERT INTO seo.change_proposal_revisions(site_id,proposal_id,revision,content_hash,task_id,created_at,record)
VALUES($1,$2,$3,$4,$5,now(),jsonb_build_object('before',jsonb_build_object('title',$6::text),'after',jsonb_build_object('title',$7::text)))`,
		wpFixtureSite, subject.proposal, subject.revision, subject.content, subject.task, before, after)
	f.exec(`INSERT INTO seo.change_proposal_qa(site_id,proposal_id,revision,content_hash,task_id,record)
VALUES($1,$2,$3,$4,$5,jsonb_build_object('site_id',$1::text,'content_hash',$4::text,'stage_id',$6::text,
'status','passed','mode','live','role','seo_qa','revision',$3::integer))`,
		wpFixtureSite, subject.proposal, subject.revision, subject.content, subject.task, subject.stage)
}

func (f *wpFixture) seedDraft() string {
	f.t.Helper()
	const proposal, task, set = "fresh-proposal", "fresh-body-task", "fixture-material"
	f.seedTask(set, "material_analysis", wpFixtureQAStage)
	f.seedTask(task, "body_proposal", wpFixtureQAStage)
	contents := wordpress.Hash([]byte("body-revision"))
	refs := wordpress.Hash([]byte("body-context"))
	f.exec(`INSERT INTO seo.material_sets(site_id,id,source_task_id,report_id,report_version,idempotency_key,request_hash,created_at,record,manifest)
VALUES($1,$2,'report-task','report',1,'material-key',$3,now(),'{}','{}')`, wpFixtureSite, set, contents)
	f.exec(`INSERT INTO seo.body_proposals(id,site_id,material_set_id,report_id,report_version,created_task_id,latest_task_id,mode,latest_revision,created_at,record)
VALUES($1,$2,$3,'report',1,$4,$4,'create',1,now(),'{"inputs":{"path":"/new-draft"}}')`, proposal, wpFixtureSite, set, task)
	blocks := []wpDraftBlock{{ID: "heading", Kind: "heading", Level: 1, Text: "Approved draft"}, {ID: "p", Kind: "paragraph", Text: "An isolated WordPress draft."}}
	raw, _ := json.Marshal(map[string]any{"after": blocks})
	f.exec(`INSERT INTO seo.body_proposal_revisions(site_id,proposal_id,revision,content_hash,context_hash,task_id,created_at,record)
VALUES($1,$2,1,$3,$4,$5,now(),$6)`, wpFixtureSite, proposal, contents, refs, task, string(raw))
	f.exec(`INSERT INTO seo.body_proposal_qa(site_id,proposal_id,revision,content_hash,context_hash,task_id,record)
VALUES($1,$2,1,$3,$4,$5,jsonb_build_object('site_id',$1::text,'content_hash',$3::text,'read',jsonb_build_object('stage_id','qa-stage'),
'status','passed','mode','live','role','seo_qa','revision',1))`, wpFixtureSite, proposal, contents, refs, task)
	subject := wpFixtureApprovalSubject{
		kind: "body_proposal", proposal: proposal, task: task, stage: wpFixtureQAStage, content: contents, inputs: refs, revision: 1,
	}
	return f.insertApproval(subject, db.SEOBridgeScope{ID: uuid.NewString(), Type: "create_body_draft",
		Locator: "body", PlannedPath: "/new-draft", BeforeHash: wordpress.Digest(nil), AfterHash: wordpress.Digest(blocks),
		PayloadHash: wordpress.Digest([]any{"/new-draft", blocks})}, "")
}

func (f *wpFixture) approve(id string) {
	f.t.Helper()
	f.request("POST", wpFixtureRoute+"/approvals/"+id+"/decision", f.reviewer,
		db.SEOBridgeDecision{Status: "approved", Version: 1}, uuid.NewString(), 200, nil)
}

type wpFixturePreflight struct {
	Hash       string `json:"plan_hash"`
	CanExecute bool   `json:"can_execute"`
}

func (f *wpFixture) preflight(id string, want int) wpFixturePreflight {
	f.t.Helper()
	var p wpFixturePreflight
	f.request("POST", wpFixtureRoute+"/approvals/"+id+"/preflight", f.owner, wpExecuteRequest{Version: 2}, "", want, &p)
	return p
}

func (f *wpFixture) run(id, key string, p wpFixturePreflight, want int) db.SEOBridgeExecution {
	f.t.Helper()
	var x db.SEOBridgeExecution
	f.request("POST", wpFixtureRoute+"/approvals/"+id+"/execute", f.owner, wpExecuteRequest{Version: 2, Hash: p.Hash}, key, want, &x)
	return x
}

func (f *wpFixture) proof(id string) db.SEOBridgeResult {
	f.t.Helper()
	var detail db.SEOBridgeExecutionDetail
	var proof db.SEOBridgeResult
	f.request("GET", wpFixtureRoute+"/executions/"+id, f.viewer, nil, "", 200, &detail)
	if len(detail.Receipts) == 0 || json.Unmarshal(detail.Receipts[len(detail.Receipts)-1], &proof) != nil {
		f.t.Fatal("missing execution receipt")
	}
	return proof
}

func TestWordPressR401(t *testing.T) {
	f := newWPFixture(t)
	remote := os.Getenv("ARTEX_WP_FIXTURE_ID")
	bad := f.credential
	bad.Password = strings.Repeat("x", 24)
	f.connect(bad, remote, 0, 403)
	f.connect(f.credential, uuid.NewString(), 0, 409)
	c := f.connect(f.credential, remote, 0, 200)
	if !c.Profile.Capabilities["draft_creation"] || !c.Profile.Capabilities["revisions"] ||
		!c.Profile.Capabilities["conditional_update"] || !c.Profile.Capabilities["media_alt"] {
		t.Fatalf("required fixture capabilities: %+v", c.Profile.Capabilities)
	}
	t.Log("WRT-01, WRT-02, WRT-29: TLS, dedicated application password, site identity and actual capability probes")
	f.request("GET", "/api/seo/v1/sites/not-registered/wordpress", "admin", nil, "", 404, nil)
	f.request("GET", "/api/seo/v1/sites/second-site/wordpress", f.owner, nil, "", 404, nil)
	f.request("GET", "/api/llm/profiles", f.owner, nil, "", 403, nil)
	f.request("POST", wpFixtureRoute+"/approvals/"+uuid.NewString()+"/preflight", f.viewer, wpExecuteRequest{Version: 2}, "", 403, nil)
	t.Log("WRT-05, WRT-06, WRT-22: registration, personal permission and site isolation")
	var stored string
	if err := f.pg.QueryRow(`SELECT convert_from(credential,'UTF8') FROM seo.cms_connections WHERE site_id=$1`, wpFixtureSite).Scan(&stored); err != nil ||
		!strings.HasPrefix(stored, "enc:v1:") || strings.Contains(stored, f.credential.Password) {
		t.Fatal("credential was not sealed with ARTEX storage")
	}
	rotated := f.credential
	rotated.Password = strings.TrimSpace(string(wpFixtureFile(t, "ARTEX_WP_FIXTURE_ROTATION")))
	c = f.connect(rotated, remote, c.Revision, 200)
	if c.Revision != 2 {
		t.Fatal("credential rotation did not bump the capability revision")
	}
	f.credential = rotated
	client, err := wordpress.New(c.Origin, c.Site, rotated, f.transport)
	if err != nil {
		t.Fatal(err)
	}
	draft, _ := strconv.ParseInt(os.Getenv("ARTEX_WP_FIXTURE_DRAFT"), 10, 64)
	f.request("POST", wpFixtureRoute+"/objects/bind", f.owner, db.SEOBridgeObject{Kind: "post", ID: draft, Path: "/draft"}, "", 200, nil)
	f.seedReport()
	approval := f.seedDraft()
	f.approve(approval)
	preview := f.preflight(approval, 200)
	if preview.CanExecute || preview.Hash == "" {
		t.Fatal("default write pilot is open or preflight unavailable")
	}
	f.run(approval, uuid.NewString(), preview, 403)
	t.Log("WRT-24: write pilot is closed by default")
	f.arm(c)
	preview = f.preflight(approval, 200)
	key := uuid.NewString()
	f.transport.drop.Store(true)
	f.transport.hide.Store(true)
	run := f.run(approval, key, preview, 202)
	if run.Status != "unknown" {
		t.Fatalf("ambiguous dispatch status = %q", run.Status)
	}
	replay := f.run(approval, key, preview, 200)
	if replay.ID != run.ID || f.transport.sends.Load() != 1 {
		t.Fatal("idempotent replay initiated another write")
	}
	f.transport.hide.Store(false)
	f.request("POST", wpFixtureRoute+"/executions/"+run.ID+"/reconcile", f.owner, wpExecuteRequest{Version: run.Version}, "", 200, &run)
	result := f.proof(run.ID)
	if run.Status != "verified" || result.Remote == nil || f.transport.sends.Load() != 1 {
		t.Fatalf("reconciliation failed: %s %+v", run.Status, result)
	}
	object, err := client.ReadPost(t.Context(), result.Remote.ObjectID)
	if err != nil || object.Status != "draft" || object.Title.Raw == nil || *object.Title.Raw != "Approved draft" {
		t.Fatalf("draft independent readback: %+v %v", object, err)
	}
	t.Log("WRT-08, WRT-09, WRT-10, WRT-20: real draft, idempotent run and lost response reconciled with a single dispatch")
	if _, err := f.pg.Exec(`UPDATE seo.cms_execution_receipts SET record='{}' WHERE site_id=$1 AND execution_id=$2`, wpFixtureSite, run.ID); err == nil {
		t.Fatal("execution receipt was mutable")
	}
	t.Log("WRT-27: PostgreSQL receipt immutability")
	post, err := client.ReadPost(t.Context(), draft)
	if err != nil {
		t.Fatal(err)
	}
	// Commit an older approval and confirm it cannot dispatch after revocation.
	badApproval := f.seedTitle(c, post, "Revoked title", "update_title")
	f.approve(badApproval)
	p := f.preflight(badApproval, 200)
	f.request("POST", wpFixtureRoute+"/approvals/"+badApproval+"/decision", f.reviewer, db.SEOBridgeDecision{Status: "revoked", Version: 2}, uuid.NewString(), 200, nil)
	f.run(badApproval, uuid.NewString(), p, 409)
	t.Log("WRT-18: revoked approval blocks execution")
	unsupported := f.seedTitle(c, post, "Unsupported metadata", "update_description")
	f.approve(unsupported)
	f.preflight(unsupported, 409)
	t.Log("WRT-07, WRT-14: unregistered fields refused")
	title := f.seedTitle(c, post, "Approved replacement", "update_title")
	f.approve(title)
	beforeTitleSends := f.transport.sends.Load()
	run = f.run(title, uuid.NewString(), f.preflight(title, 200), 202)
	result = f.proof(run.ID)
	if run.Status != "verified" || result.Remote == nil || result.Remote.Revision <= 0 || f.transport.sends.Load() != beforeTitleSends+1 {
		t.Fatalf("title update: %s %+v", run.Status, result)
	}
	update := run
	f.request("POST", wpFixtureRoute+"/executions/"+update.ID+"/restore", f.owner, wpExecuteRequest{Version: update.Version}, uuid.NewString(), 202, &run)
	if run.Status != "verified" || run.Operation != "restore" || run.Parent != update.ID {
		t.Fatalf("restore: %+v", run)
	}
	fresh, err := client.ReadPost(t.Context(), draft)
	if err != nil || *fresh.Title.Raw != *post.Title.Raw || *fresh.Content.Raw != *post.Content.Raw {
		t.Fatal("restore failed to preserve the original WordPress fields")
	}
	t.Log("WRT-12, WRT-21: title revision and conditional restoration")
	f.browser(c, client, draft, os.Getenv("ARTEX_WP_FIXTURE_WEB"))
	f.verifyExecutionFences(c, client, draft)
	f.verifyRestoreConflict(c, client, draft)
	f.verifyPilotSite(c)
	f.verifyBridgeFields(c, client, draft)
	t.Run("ApprovalVersion", func(t *testing.T) {
		fixture := *f
		fixture.t = t
		fixture.verifyApprovalVersion(c, client, draft)
	})
	t.Run("ApprovalMembership", func(t *testing.T) {
		fixture := *f
		fixture.t = t
		fixture.verifyApprovalMembership(c, client, draft)
	})
	t.Run("DailyActionBudget", func(t *testing.T) {
		fixture := *f
		fixture.t = t
		fixture.verifyDailyActionBudget()
	})
	t.Run("ConcurrentEdits", func(t *testing.T) {
		fixture := *f
		fixture.t = t
		fixture.verifyConcurrentEdits(c, client, draft)
	})
	if output := os.Getenv("ARTEX_WP_FIXTURE_COMMAND"); output != "" {
		tx, err := f.pg.BeginSEOBridge(t.Context(), wpFixtureSite, "")
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Close()
		job, err := tx.Execution(update.ID)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(job.Plan.Command)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(output, raw, 0600); err != nil {
			t.Fatal(err)
		}
	}

}

func TestWordPressExecutionReadbackKeepsOriginalBytes(t *testing.T) {
	approved := []wpSegment{{Text: "中"}, {Text: "文", Href: "https://wp.r4.test/link-target"}, {Text: " test"}}
	raw := "<!-- wp:paragraph -->\n<p>中文 test</p>\n<!-- /wp:paragraph -->\n\n<!-- other block -->"
	change, err := wpInsertLink("中文 test", "文", "https://wp.r4.test/link-target", 1, 2, []wpSegment{{Text: "中文 test"}}, approved, raw)
	if err != nil || change.Before["content"] != raw || !strings.HasSuffix(change.After["content"], "<!-- other block -->") ||
		!strings.Contains(change.After["content"], `中<a href="https://wp.r4.test/link-target">文</a> test`) {
		t.Fatalf("link rendering: %+v %v", change, err)
	}
}

func (f *wpFixture) browser(c db.SEOBridgeConnection, client wordpress.Connector, draft int64, web string) {
	f.t.Helper()
	files := http.FileServer(http.Dir(web))
	testServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			f.router.ServeHTTP(w, r)
			return
		}
		files.ServeHTTP(w, r)
	}))
	defer testServer.Close()
	for _, width := range []string{"1440", "412"} {
		f.t.Run("Chromium_"+width, func(t *testing.T) {
			if web == "" {
				if os.Getenv("ARTEX_WP_FIXTURE_REQUIRE_BROWSER") == "1" {
					t.Fatal("required ARTEX_WP_FIXTURE_WEB is missing")
				}
				t.Skip("build the web export and set ARTEX_WP_FIXTURE_WEB to run Chromium")
			}
			fixture := *f
			fixture.t = t

			post, err := client.ReadPost(fixture.t.Context(), draft)
			if err != nil {
				fixture.t.Fatal(err)
			}
			id := fixture.seedTitle(c, post, "Chromium approved "+width, "update_title")
			fixture.approve(id)
			var proposal string
			if err := f.pg.QueryRow("SELECT proposal_id FROM seo.approvals WHERE id=$1", id).Scan(&proposal); err != nil {
				fixture.t.Fatal(err)
			}
			command := exec.CommandContext(fixture.t.Context(), "node", "../integrations/wordpress/test/browser.cjs", width)
			command.Env = append(os.Environ(), "ARTEX_WP_UI_BASE="+testServer.URL,
				"ARTEX_WP_UI_SESSION="+f.session[f.owner], "ARTEX_WP_UI_PROPOSAL="+proposal)
			output, err := command.CombinedOutput()
			if err != nil {
				fixture.t.Fatalf("Chromium acceptance: %s: %v", output, err)
			}
			fixture.t.Log(strings.TrimSpace(string(output)))
		})
	}

}

// Test only. Individual protocol assertions use the real fixture's REST
// contract independently of an ARTEX approval so Bridge refusals are observable.
func (f *wpFixture) postBridge(client wordpress.Connector, cmd wordpress.Command, want int) wordpress.Receipt {
	f.t.Helper()
	now := time.Now()
	code, err := client.Send(f.t.Context(), cmd, 1, now, now.Add(7*time.Second))
	if code != want || want < 300 && err != nil {
		f.t.Fatalf("bridge response %d want %d: %v", code, want, err)
	}
	if code >= 300 {
		return wordpress.Receipt{}
	}
	receipt, err := client.Lookup(f.t.Context(), cmd.Actions[0].ExecutionID)
	if err != nil || !receipt.Matches(cmd, 1) {
		f.t.Fatalf("bridge receipt mismatch: %v", err)
	}
	return receipt
}

func wpTestCommand(c db.SEOBridgeConnection, o wordpress.Object, kind, op string, change wordpress.Change) wordpress.Command {
	a := wordpress.Action{ExecutionID: uuid.NewString(), ApprovalID: uuid.NewString(), ApprovalVersion: 2, ActionID: uuid.NewString(),
		Site: c.Site, Remote: c.Remote, Kind: kind, ObjectID: o.ID, Version: o.Version(), Type: op, Key: wordpress.Digest(uuid.NewString())}
	a.SetChange(change)
	return wordpress.Command{Contract: wordpress.Contract, Actions: []wordpress.Action{a}}
}

func (f *wpFixture) verifyBridgeFields(c db.SEOBridgeConnection, client wordpress.Connector, draft int64) {
	f.t.Helper()
	ctx := f.t.Context()
	post, err := client.ReadPost(ctx, draft)
	if err != nil {
		f.t.Fatal(err)
	}
	original := *post.Content.Raw
	after := original + "\n\n<!-- wp:paragraph -->\n<p>Additional fixture paragraph.</p>\n<!-- /wp:paragraph -->"
	body := wpTestCommand(c, post, "post", "update_body_blocks", wpFieldChange("content", original, after))
	f.transport.tamper.Store(true)
	f.postBridge(client, body, 403)
	proof := f.postBridge(client, body, 201)
	again := f.postBridge(client, body, 200)
	if !reflect.DeepEqual(proof, again) {
		f.t.Fatal("same execution did not return its original receipt")
	}
	mutated := body
	mutated.Actions = append([]wordpress.Action(nil), body.Actions...)
	mutated.Actions[0].SetChange(wpFieldChange("content", original, after+" different payload"))
	f.postBridge(client, mutated, 409)
	post, err = client.ReadPost(ctx, draft)
	if err != nil || *post.Content.Raw != after || proof.Revision == 0 || post.Version() != proof.AfterVersion {
		f.t.Fatal("exact approved Gutenberg bytes or revision not independently confirmed")
	}
	f.t.Log("WRT-11, WRT-13: tampered payload and execution ID reuse rejected and exact Gutenberg bytes preserved")
	mediaID, _ := strconv.ParseInt(os.Getenv("ARTEX_WP_FIXTURE_MEDIA"), 10, 64)
	media, err := client.ReadMedia(ctx, mediaID)
	if err != nil || media.Alt == nil {
		f.t.Fatalf("media fixture: %v", err)
	}
	alt := wpTestCommand(c, media, "media", "update_image_alt", wpFieldChange("alt", *media.Alt, "Reviewed alt text"))
	alt.ParentID, alt.ParentVersion = post.ID, post.Version()
	f.postBridge(client, alt, 201)
	afterMedia, err := client.ReadMedia(ctx, mediaID)
	if err != nil || afterMedia.Alt == nil || *afterMedia.Alt != "Reviewed alt text" {
		f.t.Fatal("independent media Alt verification failed")
	}
	f.t.Log("WRT-15: approved Alt written and independently read from the real media object")
	targetID, _ := strconv.ParseInt(os.Getenv("ARTEX_WP_FIXTURE_TARGET"), 10, 64)
	target, err := client.PublishedTarget(ctx, "page", targetID, "/link-target")
	if err != nil {
		f.t.Fatal(err)
	}
	link := wpFieldChange("content", after, strings.Replace(after, "Additional fixture paragraph.",
		`Additional <a href="https://wp.r4.test/link-target">fixture</a> paragraph.`, 1))
	link.Targets = []wordpress.LinkTarget{target}
	cmd := wpTestCommand(c, post, "post", "add_internal_links", link)
	link.Targets[0].Version = strings.Repeat("a", 64)
	conflict := wpTestCommand(c, post, "post", "add_internal_links", link)
	f.postBridge(client, conflict, 409)
	f.postBridge(client, cmd, 201)
	postAfter, err := client.ReadPost(ctx, draft)
	if err != nil || *postAfter.Content.Raw != link.After["content"] {
		f.t.Fatal("independent internal link verification failed")
	}
	stale := wpTestCommand(c, post, "post", "update_title", wpFieldChange("title", *post.Title.Raw, "Stale title"))
	f.postBridge(client, stale, 409)
	f.t.Log("WRT-16, WRT-17: real internal link, destination version conflict and stale object version")
	other, _ := strconv.ParseInt(os.Getenv("ARTEX_WP_FIXTURE_OTHER"), 10, 64)
	notOwned := wpTestCommand(c, wordpress.Object{ID: other}, "post", "update_title", wpFieldChange("title", "Other editor draft", "Unauthorised title"))
	notOwned.Actions[0].Version = strings.Repeat("a", 64)
	f.postBridge(client, notOwned, 409)
	f.t.Log("WRT-23: dedicated user cannot edit a separate WordPress user's draft")
}

func (f *wpFixture) leaseJob(c db.SEOBridgeConnection, approval string, length time.Duration) (*http.Request, db.SEOBridgeExecution) {
	f.t.Helper()
	r := f.requestFor("POST", wpFixtureRoute+"/approvals/"+approval+"/execute", f.owner, nil, "")
	r.SetPathValue("site", wpFixtureSite)
	tx, err := f.pg.BeginSEOBridge(f.t.Context(), wpFixtureSite, f.owner)
	if err != nil {
		f.t.Fatal(err)
	}
	defer tx.Close()
	operator, err := wpOperator(r, tx)
	if err != nil {
		f.t.Fatal(err)
	}
	_, plan, err := f.s.prepareWP(f.t.Context(), tx, operator, approval, 2)
	if err != nil {
		f.t.Fatal(err)
	}
	e := wpNewExecution(approval, 2, c, operator, plan, "")
	if err := tx.ClaimExecution(&e, uuid.NewString(), wordpress.Digest(e.ID)); err != nil {
		f.t.Fatal(err)
	}
	if length > 0 {
		now, err := tx.Clock()
		if err != nil {
			f.t.Fatal(err)
		}
		until := now.Add(length)
		if err := tx.AdvanceExecution(&e, "dispatching", "lease_claimed", 1, &until); err != nil {
			f.t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		f.t.Fatal(err)
	}
	return r, e
}

func (f *wpFixture) verifyExecutionFences(c db.SEOBridgeConnection, client wordpress.Connector, draft int64) {
	f.t.Helper()
	post, err := client.ReadPost(f.t.Context(), draft)
	if err != nil {
		f.t.Fatal(err)
	}
	initial := f.transport.sends.Load()
	cancelled := f.seedTitle(c, post, "Cancelled title", "update_title")
	f.approve(cancelled)
	r, job := f.leaseJob(c, cancelled, 0)
	f.request("POST", wpFixtureRoute+"/executions/"+job.ID+"/cancel", f.owner, wpExecuteRequest{Version: job.Version}, "", 200, nil)
	afterCancel, err := f.s.wpRun(r, job.ID)
	if err != nil || afterCancel.Status != "blocked" || f.transport.sends.Load() != initial {
		f.t.Fatalf("cancelled request could dispatch: %s %v", afterCancel.Status, err)
	}
	revoked := f.seedTitle(c, post, "Revoked during lease", "update_title")
	f.approve(revoked)
	r, job = f.leaseJob(c, revoked, 5*time.Second)
	f.request("POST", wpFixtureRoute+"/approvals/"+revoked+"/decision", f.reviewer,
		db.SEOBridgeDecision{Status: "revoked", Version: 2}, uuid.NewString(), 200, nil)
	blocked, err := f.s.wpDispatch(r, job)
	if err != nil || blocked.Status != "blocked" || f.transport.sends.Load() != initial {
		f.t.Fatalf("post-claim revocation: %s %v", blocked.Status, err)
	}
	expire := f.seedTitle(c, post, "Expired lease title", "update_title")
	f.approve(expire)
	r, job = f.leaseJob(c, expire, 150*time.Millisecond)
	time.Sleep(200 * time.Millisecond)
	if _, err := f.s.wpDispatch(r, job); !errors.Is(err, db.ErrSEOBridgeState) || f.transport.sends.Load() != initial {
		f.t.Fatalf("expired worker sent or committed: %v", err)
	}
	stale := job
	f.request("POST", wpFixtureRoute+"/executions/"+job.ID+"/reconcile", f.owner, wpExecuteRequest{Version: job.Version}, "", 200, &job)
	if job.Status != "failed" {
		f.t.Fatalf("expired write did not reconcile against its original object: %s", job.Status)
	}
	if _, err := f.s.wpDispatch(r, stale); !errors.Is(err, db.ErrSEOBridgeState) {
		f.t.Fatal("stale worker updated the reconciled row", err)
	}
	f.t.Log("WRT-18, WRT-19: cancellation, revocation after claim, lease expiry and stale worker")
}

func (f *wpFixture) verifyRestoreConflict(c db.SEOBridgeConnection, client wordpress.Connector, draft int64) {
	f.t.Helper()
	ctx := f.t.Context()
	before, err := client.ReadPost(ctx, draft)
	if err != nil {
		f.t.Fatal(err)
	}
	id := f.seedTitle(c, before, "Before an editor changed it", "update_title")
	f.approve(id)
	job := f.run(id, uuid.NewString(), f.preflight(id, 200), 202)
	if job.Status != "verified" {
		f.t.Fatal("conflict fixture: original approved update failed", job.Status)
	}
	// A separate WordPress Core request represents an editor changing their draft.
	const editorTitle = "WordPress editor title"
	raw, _ := json.Marshal(map[string]string{"title": editorTitle})
	request, err := http.NewRequestWithContext(ctx, "POST", wpFixtureOrigin+"/wp-json/wp/v2/posts/"+strconv.FormatInt(draft, 10), bytes.NewReader(raw))
	if err != nil {
		f.t.Fatal(err)
	}
	request.SetBasicAuth(f.credential.Login, f.credential.Password)
	request.Header.Set("Content-Type", "application/json")
	response, err := (&http.Client{Transport: f.transport}).Do(request)
	if err != nil {
		f.t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != 200 {
		f.t.Fatal("separate WordPress editor request", response.StatusCode)
	}
	count := f.transport.sends.Load()
	f.request("POST", wpFixtureRoute+"/executions/"+job.ID+"/restore", f.owner, wpExecuteRequest{Version: job.Version}, uuid.NewString(), 409, nil)
	after, err := client.ReadPost(ctx, draft)
	if err != nil || after.Title.Raw == nil || *after.Title.Raw != editorTitle || f.transport.sends.Load() != count {
		f.t.Fatal("WordPress editor's newer change was overwritten")
	}
	f.t.Log("WRT-21: a real WordPress editor change prevented conditional restoration")
}

func (f *wpFixture) verifyPilotSite(c db.SEOBridgeConnection) {
	f.t.Helper()
	tx, err := f.pg.BeginSEOBridge(f.t.Context(), "second-site", "")
	if err != nil {
		f.t.Fatal(err)
	}
	defer tx.Close()
	profile := c.Profile
	profile.Identity.Site, profile.Identity.Origin, profile.Identity.RemoteID = "second-site", "https://other.r4.test", uuid.NewString()
	second, err := tx.SaveConnection(profile, wordpress.Credential{Login: "second-install", Password: "second isolated credential"})
	if err != nil {
		f.t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		f.t.Fatal(err)
	}
	config := f.s.wpPilot()
	if !config.matches(c) || config.matches(second) || second.ID == c.ID {
		f.t.Fatal("a second registered installation inherited the selected write pilot")
	}
	wc, err := wordpress.New(wpFixtureOrigin, second.Site, f.credential, f.transport)
	if err != nil {
		f.t.Fatal(err)
	}
	if _, err := wc.GetSiteIdentity(f.t.Context()); !errors.Is(err, wordpress.ErrIdentity) {
		f.t.Fatal("first installation was accepted as the second site", err)
	}
	f.t.Log("WRT-25: write policy and credential identity do not cross registered sites")
}
