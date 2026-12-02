package server

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/db"
)

type workflowSpecialistFixture struct {
	role, tool, rows, details, fact string
}

var workflowSpecialistFixtures = []workflowSpecialistFixture{
	{db.SEOResearchRole, seoReadSERP, `[{"pages":["https://alpha.example/"],"version_id":"serp-1","query":"fixture query","result_types":{"organic":5}}]`,
		`{"focus":"serp","finding":"Observed format mix","next_check":"Compare another date"}`, "result_types"},
	{db.SEOKeywordRole, seoReadGSC, `[{"page":"https://alpha.example/","version_id":"gsc-1","query":"fixture query","clicks":0,"impressions":40}]`,
		`{"query":"fixture query","intent":"informational","assessment":"Relevant to the guide"}`, "impressions"},
	{db.SEOTechnicalRole, seoReadPages, `[{"path":"/","version_id":"page-1","http_status":200,"canonical_state":"self","jsonld_count":0}]`,
		`{"check":"http_status","severity":"info","finding":"The capture returned HTTP 200","next_check":"Check another capture"}`, "http_status"},
	{db.SEOContentRole, seoReadEditorial, `[{"path":"/","version_id":"page-1","title":"Old title","h1":"Old heading"}]`,
		`{"working_title":"Fixture editorial brief","audience":"New readers","objective":"Answer the question","outline":["Overview","Next steps"]}`, "h1"},
	{db.SEOOnPageRole, seoReadEditorial, `[{"path":"/","version_id":"page-1","title":"Old title"}]`,
		`{"field":"title","suggestion":"Clearer fixture title","reason":"Name the central topic"}`, "title"},
	{db.SEOInternalLinkRole, seoReadLinks, `[{"path":"/","version_id":"page-1","outgoing_paths":[]},{"path":"/guide","version_id":"page-2","outgoing_paths":[]}]`,
		`{"target_path":"/guide","anchor":"read the fixture guide","placement":"Overview","reason":"Provide a relevant follow-up"}`, "version_id"},
	{db.SEOImageRole, seoReadEditorial, `[{"path":"/","version_id":"page-1","image_count":0,"image_capture_status":"complete"}]`,
		`{"purpose":"Explain the steps visually","placement":"After the introduction","usage":"informative","aspect_ratio":"16:9","alt_text":"Three steps in sequence","rights_requirements":"Verify the illustration license"}`, "image_count"},
	{db.SEOWordPressRole, seoReadWordPress, `[{"path":"/","connection_revision":2,"profile_hash":"profile-2","mapping_status":"recorded_version","remote_version":"remote-1"}]`,
		`{"review_focus":"recorded_version","review_note":"Recheck the latest approved object version before review"}`, "remote_version"},
}

func specialistFixtureOutput(details string, evidence ...string) string {
	ids, _ := json.Marshal(evidence)
	return fmt.Sprintf(`{"summary":"Scoped specialist result","observations":[],"recommendations":[],"gaps":[],
"artifacts":[{"path":"/","evidence_ids":%s,"details":%s}]}`, ids, details)
}

func TestSEOWorkflowSpecialistsBindRoleSpecificEvidence(t *testing.T) {
	for _, fixture := range workflowSpecialistFixtures {
		t.Run(fixture.role, func(t *testing.T) {
			input := db.SEOWorkflowInput{SEOTaskDetails: db.SEOTaskDetails{
				Scope: db.SEOTaskScope{Origin: "https://alpha.example", Paths: []string{"/", "/guide"}},
			}, Tools: []db.SEOWorkflowTool{{Name: fixture.tool, Status: "observed", ID: "captured", Paths: []string{"/", "/guide"}, Data: json.RawMessage(fixture.rows)}}}
			stage := db.SEOClaimedWorkflowStage{SEOWorkflowStage: db.SEOWorkflowStage{
				Type: "specialist", Role: fixture.role, Definition: db.SEOWorkflowStageSpec{ContractVersion: db.SEOSpecialistContractVersion},
			}}
			raw := specialistFixtureOutput(fixture.details, "captured")
			output, _, err := parseWorkflowOutput(raw, stage, input)
			if err != nil {
				t.Fatal(err)
			}
			var result workflowSpecialistResult
			if err := json.Unmarshal(output, &result); err != nil || result.ContractVersion != 2 ||
				len(result.Artifacts) != 1 || len(result.Artifacts[0].Basis) == 0 {
				t.Fatalf("expected a versioned specialist artifact: %s (%v)", output, err)
			}
			if ref := result.Artifacts[0].Basis[0]; ref.Tool != fixture.tool || ref.Evidence != "captured" || len(ref.Facts[fixture.fact]) == 0 {
				t.Fatalf("artifact lost its stored source or observed fields: %+v", ref)
			}
			if fixture.role == db.SEOInternalLinkRole && (len(result.Artifacts[0].Basis) != 2 || result.Artifacts[0].Basis[1].Path != "/guide") {
				t.Fatal("inner link does not bind both page versions")
			}
			for _, bad := range []string{
				strings.Replace(raw, `"captured"`, `"forged-id"`, 1),
				strings.Replace(raw, `"path":"/"`, `"path":"/outside"`, 1),
				strings.Replace(raw, `"details":{`, `"details":{"write":true,`, 1),
				strings.Replace(raw, `"details":{`, `"basis":[],"details":{`, 1),
				specialistFixtureOutput(fixture.details, "captured", "captured"),
			} {
				if _, _, err := parseWorkflowOutput(bad, stage, input); err == nil {
					t.Fatalf("accepted unauthorized artifact: %s", bad)
				}
			}
			input.Tools[0].Name = seoReadProfile
			if _, _, err := parseWorkflowOutput(raw, stage, input); err == nil {
				t.Fatal("accepted a citation to an incompatible source type")
			}
		})
	}
}

func TestSEOSpecialistRejectsUnsupportedAdvisoryClaims(t *testing.T) {
	for _, fixture := range workflowSpecialistFixtures {
		t.Run(fixture.role, func(t *testing.T) {
			input := db.SEOWorkflowInput{SEOTaskDetails: db.SEOTaskDetails{
				Scope: db.SEOTaskScope{Origin: "https://alpha.example", Paths: []string{"/", "/guide"}},
			}, Tools: []db.SEOWorkflowTool{{Name: fixture.tool, Status: "observed", ID: "captured", Paths: []string{"/", "/guide"}, Data: json.RawMessage(fixture.rows)}}}
			details := fixture.details
			switch fixture.role {
			case db.SEOResearchRole:
				details = strings.Replace(details, `"serp"`, `"visibility"`, 1)
			case db.SEOKeywordRole:
				details = strings.Replace(details, "fixture query", "unobserved query", 1)
			case db.SEOTechnicalRole:
				details = strings.Replace(details, `"http_status"`, `"robots"`, 1)
			case db.SEOContentRole:
				details = strings.Replace(details, `["Overview","Next steps"]`, "[]", 1)
			case db.SEOOnPageRole:
				details = strings.Replace(details, "Clearer fixture title", "Old title", 1)
			case db.SEOInternalLinkRole:
				input.Tools[0].Data = json.RawMessage(strings.Replace(fixture.rows, `"outgoing_paths":[]`, `"outgoing_paths":["/guide"]`, 1))
			case db.SEOImageRole:
				details = strings.Replace(details, `"informative"`, `"decorative"`, 1)
			case db.SEOWordPressRole:
				input.Tools[0].Data = json.RawMessage(strings.Replace(fixture.rows, `"remote_version":"remote-1"`, `"remote_version":null`, 1))
			}
			if _, _, err := parseWorkflowSpecialist(specialistFixtureOutput(details, "captured"), fixture.role, input); err == nil {
				t.Fatal("accepted a role-specific claim without supporting evidence")
			}
		})
	}
}

func TestSEOWorkflowRetainsLegacyResultsAndHandlesMissingEvidence(t *testing.T) {
	details := `{"summary":"Await evidence","observations":[],"recommendations":[],"gaps":["No matching capture"]}`
	stage := db.SEOClaimedWorkflowStage{SEOWorkflowStage: db.SEOWorkflowStage{Role: db.SEOResearchRole, Type: "specialist"}}
	if _, _, err := parseWorkflowOutput(details, stage, db.SEOWorkflowInput{}); err != nil {
		t.Fatalf("legacy contract no longer readable after upgrade: %v", err)
	}
	stage.Definition.ContractVersion = db.SEOSpecialistContractVersion
	if _, _, err := parseWorkflowOutput(details, stage, db.SEOWorkflowInput{}); err == nil {
		t.Fatal("new stage accepted a legacy response without the required artifacts field")
	}
	details = strings.TrimSuffix(details, "}") + `,"artifacts":[]}`
	if output, _, err := parseWorkflowOutput(details, stage, db.SEOWorkflowInput{}); err != nil || !strings.Contains(string(output), `"artifacts":[]`) {
		t.Fatalf("missing evidence did not produce an explicit gap: %s (%v)", output, err)
	}
}

func TestSEOEvidenceExcerptKeepsWholeRowsWithinBudget(t *testing.T) {
	const raw = `[{"path":"/","title":"a large title that does not fit"},{"path":"/guide"},{"path":"/next"}]`
	data, partial := boundedWorkflowEvidence(json.RawMessage(raw), 21)
	if !partial || string(data) != `[{"path":"/guide"}]` {
		t.Fatalf("invalid evidence coverage: %s", data)
	}
}

func seedSpecialistWorkflowEvidence(t *testing.T, pg *db.DB) {
	t.Helper()
	ctx := t.Context()
	if _, err := pg.RegisterSEOSite(ctx, db.SEOSite{ID: "beta", Name: "Beta", Origin: "https://beta.example"}); err != nil {
		t.Fatal(err)
	}
	tx, err := pg.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for _, seed := range []string{`
INSERT INTO seo.pages(id,site_id,url_key,created_at,captured_at,record) VALUES
 ('workflow-page','alpha','https://alpha.example/',now()-interval '1 minute',now(),'{}'),
 ('workflow-guide','alpha','https://alpha.example/guide',now()-interval '1 minute',now(),'{}'),
 ('workflow-unselected','alpha','https://alpha.example/unselected',now()-interval '1 minute',now(),'{}'),
 ('other-site-page','beta','https://alpha.example/',now()-interval '1 minute',now(),'{}');
INSERT INTO seo.page_versions(id,site_id,page_id,created_at,record) VALUES
 ('workflow-version','alpha','workflow-page',now()-interval '1 minute',
  '{"final_url":"https://alpha.example/","response_status":200,"signals":{"title":"Old title","heading":"Old heading","canonical":"https://alpha.example/","jsonld_count":"0"},
    "content":{"status":"complete","truncated":false,"links":[],"elements":{"status":"complete","images":[]}}}'),
 ('workflow-guide-version','alpha','workflow-guide',now()-interval '1 minute',
  '{"final_url":"https://alpha.example/guide","response_status":200,"signals":{"title":"Fixture guide"},"content":{"status":"complete","truncated":false,"links":[]}}'),
 ('unselected-sentinel','alpha','workflow-unselected',now()-interval '1 minute',
  '{"final_url":"https://alpha.example/unselected","response_status":200,"signals":{"title":"unselected-sentinel"}}'),
 ('other-unselected-sentinel','beta','other-site-page',now()-interval '5 seconds',
  '{"final_url":"https://alpha.example/","response_status":200,"signals":{"title":"unselected-sentinel"}}');`, `
INSERT INTO seo.gsc_connections(site_id,revision,property,status,credential)
VALUES('alpha',1,'https://alpha.example/','connected',decode('00','hex'));
INSERT INTO seo.gsc_versions(id,site_id,query_key,property,start_date,end_date,created_at,record)
VALUES('gsc-fixture-version','alpha','fixture','https://alpha.example/','2026-01-01','2026-01-02',now()-interval '1 minute','{}');
INSERT INTO seo.gsc_rows(site_id,version_id,row_key,day,page,query,country,device,clicks,impressions,position) VALUES
 ('alpha','gsc-fixture-version','scoped','2026-01-02','https://alpha.example/','fixture query','USA','desktop',0,40,6),
 ('alpha','gsc-fixture-version','unselected','2026-01-02','https://alpha.example/unselected','unselected-sentinel','USA','desktop',2,60,3),
 ('alpha','gsc-fixture-version','foreign','2026-01-02','https://beta.example/','unselected-sentinel','USA','desktop',2,60,3);`, `
INSERT INTO seo.tasks(id,site_id,kind,state,revision,created_at,updated_at,record)
VALUES('market-fixture-task','alpha','market_sync','completed',1,now(),now(),'{}');
INSERT INTO seo.market_configs(site_id,revision,profile_revision,created_at,record)
VALUES('alpha',1,1,now()-interval '1 minute','{"origin":"https://alpha.example"}');
INSERT INTO seo.market_connections(account_scope,connection_revision,status,checked_at,catalogs)
VALUES('fixture-market','fixture-revision','verified',now()-interval '1 minute','{}');
INSERT INTO seo.market_runs(site_id,task_id,account_scope,connection_revision,config_revision,idempotency_key,request_hash,created_at,record)
VALUES('alpha','market-fixture-task','fixture-market','fixture-revision',1,'fixture','fixture',now(),'{}');
INSERT INTO seo.market_attempts(id,site_id,task_id,account_scope,connection_revision,fingerprint,kind,state,fee_state,reserved_micro_usd,budget_period,created_at,request,record) VALUES
 ('market-fixture-keyword','alpha','market-fixture-task','fixture-market','fixture-revision','keyword-fingerprint','keyword_metrics','prepared','reserved',1,'2026-01',now(),'{}','{}'),
 ('market-fixture-serp','alpha','market-fixture-task','fixture-market','fixture-revision','serp-fingerprint','serp','prepared','reserved',1,'2026-01',now(),'{}','{}');
INSERT INTO seo.market_versions(id,site_id,attempt_id,account_scope,fingerprint,kind,observed_at,record) VALUES
 ('market-fixture-keyword-v','alpha','market-fixture-keyword','fixture-market','keyword-fingerprint','keyword_metrics',now()-interval '1 minute',
  '{"data":[{"normalized_keyword":"fixture query","search_volume":250},{"normalized_keyword":"unselected-sentinel","search_volume":999}]}'),
 ('market-fixture-serp-v','alpha','market-fixture-serp','fixture-market','serp-fingerprint','serp',now()-interval '1 minute',
  '{"query":"fixture query","market":{"serp_language_code":"en","serp_device":"desktop"},"data":{"counts":{"organic":5}}}');
UPDATE seo.market_attempts SET state='succeeded',fee_state='confirmed',actual_micro_usd=1,sent_at=now(),
    version_id=id||'-v' WHERE site_id='alpha';`, `
INSERT INTO seo.cms_connections(site_id,id,canonical_origin,remote_identity,revision,status,credential,bridge_v2,enrolled_at)
VALUES('alpha','00000000-0000-4000-8000-000000000001','https://alpha.example','fixture-installation',1,'verified',
  decode(repeat('11',32),'hex'),true,now()-interval '2 minutes');
INSERT INTO seo.cms_capabilities(site_id,connection_id,remote_identity,revision,profile_hash,verified_at,profile)
VALUES('alpha','00000000-0000-4000-8000-000000000001','fixture-installation',1,repeat('a',64),now()-interval '2 minutes',
  '{"identity":{"revisions":true,"user_id":17},"private-marker":"fixture only"}');
INSERT INTO seo.cms_objects(site_id,connection_id,remote_identity,object_type,remote_object_id,source_path,created_at)
VALUES('alpha','00000000-0000-4000-8000-000000000001','fixture-installation','post',42,'/',now()-interval '1 minute');
INSERT INTO seo.cms_object_versions(site_id,connection_id,object_type,remote_object_id,remote_version,remote_modified_gmt,remote_revision_id,observed_at,record)
VALUES('alpha','00000000-0000-4000-8000-000000000001','post',42,repeat('b',64),'2026-01-02T10:00:00',8,now()-interval '1 minute','{}');`} {
		if _, err := tx.ExecContext(ctx, seed); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}
