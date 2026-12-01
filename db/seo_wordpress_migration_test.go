package db

import (
	"database/sql"
	"errors"
	"io/fs"
	"testing"
	"time"

	"github.com/Autumn-27/artex/internal/wordpress"
	"github.com/google/uuid"
)

func TestWordPressLedgerUpgradeRetainsConnectionAndHistory(t *testing.T) {
	d, err := Open(scratchDSN(t, "seo_wordpress_r401"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	ctx := t.Context()
	files, err := fs.Sub(embeddedSEOMigrations, "seo_migrations")
	if err != nil {
		t.Fatal(err)
	}
	all, err := loadMigrations(files)
	if err != nil {
		t.Fatal(err)
	}
	run := func(q string, args ...any) {
		t.Helper()
		if _, err := d.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	run(`CREATE TABLE seo.schema_migrations(version TEXT PRIMARY KEY,checksum TEXT NOT NULL,applied_at TIMESTAMPTZ DEFAULT now())`)
	for _, m := range all {
		if m.version >= 30 {
			break
		}
		run(m.sql)
		run(`INSERT INTO seo.schema_migrations(version,checksum) VALUES($1,$2)`, "migrations/"+m.name, m.checksum)
	}
	_, err = d.RegisterSEOSite(ctx, SEOSite{ID: "legacy-wp", Name: "Old WordPress", Origin: "https://legacy.example"})
	if err != nil {
		t.Fatal(err)
	}
	run(legacyWordPressSimulation)
	const receiptQuery = `SELECT record::text FROM seo.approval_execution_receipts WHERE status='simulated'`
	var simulationBefore string
	if err := d.QueryRowContext(ctx, receiptQuery).Scan(&simulationBefore); err != nil {
		t.Fatal(err)
	}
	const site = "legacy-wp"
	id, remote := uuid.NewString(), uuid.NewString()
	hash := wordpress.Hash([]byte("legacy"))
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `INSERT INTO seo.cms_connections(site_id,id,canonical_origin,remote_identity,revision,status,credential)
VALUES($1,$2,'https://legacy.example',$3,1,'verified',decode(repeat('ab',32),'hex'))`, site, id, remote)
	if err == nil {
		_, err = tx.ExecContext(ctx, `INSERT INTO seo.cms_capabilities(site_id,connection_id,remote_identity,revision,profile_hash,verified_at,profile)
VALUES($1,$2,$3,1,$4,'2025-01-02','{"identity":{"user_id":2},"protocol":"artexseo-bridge/1"}')`, site, id, remote, hash)
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	run(`INSERT INTO seo.cms_objects(site_id,connection_id,remote_identity,object_type,remote_object_id,source_path,created_at)
VALUES($1,$2,$3,'post',41,'/legacy',now())`, site, id, remote)
	run(`INSERT INTO seo.cms_object_versions(site_id,connection_id,object_type,remote_object_id,remote_version,remote_modified_gmt,observed_at,record)
VALUES($1,$2,'post',41,$3,'2025-01-02',now(),'{"legacy":true}')`, site, id, hash)
	// A sentinel installed only in the test forces the pending migration to
	// abort at the backfill. Its transaction must roll back all DDL and ledger writes.
	run(`CREATE FUNCTION seo.fixture_reject_wp_upgrade() RETURNS trigger LANGUAGE plpgsql AS
$$ BEGIN RAISE EXCEPTION 'injected migration failure'; END; $$;
CREATE TRIGGER fixture_reject_wp_upgrade BEFORE UPDATE ON seo.cms_connections
FOR EACH STATEMENT EXECUTE FUNCTION seo.fixture_reject_wp_upgrade();`)
	if err := d.MigrateSEOSharedTasks(ctx); err == nil {
		t.Fatal("injected upgrade failure succeeded")
	}
	var rolledBack bool
	if err := d.QueryRowContext(ctx, `SELECT NOT EXISTS (SELECT 1 FROM information_schema.columns
WHERE table_schema='seo' AND table_name='cms_connections' AND column_name='is_current')
AND NOT EXISTS (SELECT 1 FROM seo.schema_migrations WHERE version LIKE 'migrations/0030%')`).Scan(&rolledBack); err != nil || !rolledBack {
		t.Fatalf("partial migration after abort: %v", err)
	}
	run(`DROP TRIGGER fixture_reject_wp_upgrade ON seo.cms_connections;
DROP FUNCTION seo.fixture_reject_wp_upgrade();`)
	for range 2 {
		if err := d.MigrateSEOSharedTasks(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.InitSecrets(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	current, err := d.BeginSEOBridge(ctx, site, "")
	if err != nil {
		t.Fatal(err)
	}
	old, err := current.Connection("")
	if err != nil || old.ID != id || old.Remote != remote || old.Version2 || old.Enrolled.Year() != 2025 {
		current.Close()
		t.Fatalf("historical connection: %+v %v", old, err)
	}
	if _, err := old.Credential(); !errors.Is(err, ErrSEOBridgeState) {
		t.Fatal("historical ciphertext somehow became a live credential")
	}
	if err := current.DisableConnection(); err != nil {
		t.Fatal(err)
	}
	p := wordpress.Profile{Identity: wordpress.Identity{Site: site, Origin: "https://legacy.example",
		RemoteID: uuid.NewString(), UserID: 2, Protocol: wordpress.Protocol}, Capabilities: map[string]bool{}}
	c, err := current.SaveConnection(p, wordpress.Credential{Login: "fixture", Password: "test-only-application-password"})
	if err != nil {
		t.Fatal(err)
	}
	if err := current.Commit(); err != nil {
		t.Fatal(err)
	}
	current.Close()
	if c.ID == id || c.Revision != 1 || c.Enrolled.Before(time.Now().Add(-time.Minute)) {
		t.Fatal("replacement inherited legacy authority")
	}
	var profileCount int
	var record string
	err = d.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM seo.cms_capabilities WHERE site_id=$1),
(SELECT record::text FROM seo.cms_object_versions WHERE connection_id=$2)`, site, id).Scan(&profileCount, &record)
	if err != nil || profileCount != 2 || record != "{\"legacy\": true}" {
		t.Fatalf("historical profile/object changes: %d %q %v", profileCount, record, err)
	}
	err = d.QueryRowContext(ctx, `SELECT 1 FROM seo.cms_connections WHERE site_id=$1 AND id=$2 AND is_current`, site, id).Scan(new(int))
	if !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("previous connection is still current", err)
	}
	var simulationAfter string
	if err := d.QueryRowContext(ctx, receiptQuery).Scan(&simulationAfter); err != nil || simulationBefore != simulationAfter {
		t.Fatalf("P2 simulation evidence changed during R4 upgrade: %v", err)
	}
	t.Log("WRT-28: P2 simulation receipt, WordPress object history, rollback and idempotent upgrade")
}

// Seed an ExecutionReceipt@1 through the same relational constraints used by
// P2. This fixture lives before the R4 migration is attempted.
const legacyWordPressSimulation = `
DO $$
DECLARE
    site text := 'legacy-wp';
    sha text := repeat('a',64);
    requestor uuid := gen_random_uuid();
    reviewer uuid := gen_random_uuid();
    approval uuid := gen_random_uuid();
    decision uuid := gen_random_uuid();
    execution uuid := gen_random_uuid();
    receipt uuid := gen_random_uuid();
BEGIN
    INSERT INTO seo.accounts(id,login,password_hash,created_at)
    VALUES(requestor,'p2-requestor','$argon2id$v=19$fixture',now()),(reviewer,'p2-reviewer','$argon2id$v=19$fixture',now());
    INSERT INTO seo.site_memberships(site_id,account_id,role,created_at,updated_at)
    VALUES(site,requestor,'seo_requester',now(),now()),(site,reviewer,'site_owner',now(),now());
    INSERT INTO seo.tasks(id,site_id,state,kind,revision,created_at,updated_at,record)
    VALUES('p2-report-task',site,'completed','analysis',1,now(),now(),'{}'),
          ('p2-qa-task',site,'completed','page_proposal',1,now(),now(),'{}');
    INSERT INTO seo.reports(id,site_id,latest_version,created_at,record) VALUES('p2-report',site,1,now(),'{}');
    INSERT INTO seo.report_versions(id,site_id,report_id,task_id,version,profile_version,created_at,record)
    VALUES('p2-report-v1',site,'p2-report','p2-report-task',1,1,now(),'{}');
    INSERT INTO seo.pages(id,site_id,url_key,created_at,captured_at,record) VALUES('p2-page',site,'/',now(),now(),'{}');
    INSERT INTO seo.page_versions(id,site_id,page_id,created_at,record) VALUES('p2-page-v1',site,'p2-page',now(),'{}');
    INSERT INTO seo.change_proposals(id,site_id,created_task_id,latest_task_id,source_task_id,report_id,report_version,page_id,
        base_version_id,latest_revision,created_at,record)
    VALUES('p2-proposal',site,'p2-qa-task','p2-qa-task','p2-report-task','p2-report',1,'p2-page','p2-page-v1',1,now(),'{}');
    INSERT INTO seo.change_proposal_revisions(site_id,proposal_id,revision,content_hash,task_id,created_at,record)
    VALUES(site,'p2-proposal',1,sha,'p2-qa-task',now(),'{}');
    INSERT INTO seo.change_proposal_qa(site_id,proposal_id,revision,content_hash,task_id,record)
    VALUES(site,'p2-proposal',1,sha,'p2-qa-task','{}');
    INSERT INTO seo.approvals(id,site_id,proposal_type,proposal_id,proposal_revision,proposal_content_hash,proposal_inputs_hash,
        qa_task_id,qa_stage_id,action_count,dependency_count,created_at,expires_at,record)
    VALUES(approval,site,'page_proposal','p2-proposal',1,sha,sha,'p2-qa-task','qa',1,1,now(),now()+interval '1 day',
        jsonb_build_object('contract_version','Approval@1','site_id',site,'approval_id',approval,
        'subject',jsonb_build_object('proposal_type','page_proposal','proposal_id','p2-proposal','proposal_revision',1,
            'proposal_content_hash',sha,'proposal_inputs_hash',sha),
        'qa_binding',jsonb_build_object('qa_task_id','p2-qa-task','qa_stage_id','qa','qa_status','passed',
            'qa_inputs_hash',sha,'qa_native_inputs_hash',sha,'qa_content_hash',sha,'qa_revision',1),
        'requester',jsonb_build_object('id',requestor,'kind','account')));
    INSERT INTO seo.approval_actions(id,site_id,approval_id,ordinal,action_type,page_id,page_version_id,record)
    SELECT a,site,approval,1,'update_title','p2-page','p2-page-v1',
        jsonb_build_object('action_id',a,'action_type','update_title','target_page_id','p2-page','target_page_version_id','p2-page-v1',
        'locator','head/title','expected_before_hash',sha,'approved_after_hash',sha,'operation_payload_hash',sha)
    FROM gen_random_uuid() a;
    INSERT INTO seo.approval_dependencies(site_id,approval_id,ordinal,kind,object_id,version_id,revision,content_hash)
    VALUES(site,approval,1,'qa','p2-qa-task','qa',1,sha);
    INSERT INTO seo.approval_events(id,site_id,approval_id,version,event_type,status,actor_kind,actor_id,reason_code,created_at)
    VALUES(gen_random_uuid(),site,approval,1,'requested','pending','account',requestor::text,'requested',now());
    UPDATE seo.approvals SET status='approved',version=2 WHERE id=approval;
    INSERT INTO seo.approval_events(id,site_id,approval_id,version,event_type,status,actor_kind,actor_id,reason_code,created_at)
    VALUES(gen_random_uuid(),site,approval,2,'approved','approved','account',reviewer::text,'scope_confirmed',now());
    INSERT INTO seo.approval_decisions(id,site_id,approval_id,version,decision,actor_kind,actor_id,created_at)
    VALUES(decision,site,approval,2,'approved','account',reviewer::text,now());
    INSERT INTO seo.approval_decision_receipts(site_id,approval_id,approval_version,decision_id,actor_id,membership_role,membership_revision,
        permission_policy,idempotency_key,request_hash,review_note)
    VALUES(site,approval,2,decision,reviewer,'site_owner',1,'seo-site-roles-v1','p2-decision-key',sha,'');
    INSERT INTO seo.approval_executions(site_id,id,approval_id,approval_version,operator_id,created_at,record)
    VALUES(site,execution,approval,2,reviewer,now(),
        jsonb_build_object('contract_version','ExecutionReceipt@1','mode','simulation','execution_id',execution,
        'site_id',site,'approval_id',approval,'approval_version',2,'operator',jsonb_build_object('account_id',reviewer),'plan_hash',sha));
    INSERT INTO seo.approval_execution_events(site_id,execution_id,version,status,fencing_token,event_type,actor_id,reason_code,created_at)
    VALUES(site,execution,1,'claimed',0,'admitted',reviewer,'admitted',now());
    UPDATE seo.approval_executions SET status='simulated',version=2 WHERE id=execution;
    INSERT INTO seo.approval_execution_events(site_id,execution_id,version,status,fencing_token,event_type,reason_code,created_at)
    VALUES(site,execution,2,'simulated',0,'readback','effects_verified',now());
    INSERT INTO seo.approval_execution_receipts(site_id,execution_id,execution_version,status,id,record)
    VALUES(site,execution,2,'simulated',receipt,
        jsonb_build_object('contract_version','ExecutionReceipt@1','receipt_id',receipt,'execution_id',execution,
        'execution_version',2,'status','simulated','mode','simulation'));
END
$$`
