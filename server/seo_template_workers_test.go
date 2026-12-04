package server

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/wordpress"
	"github.com/Autumn-27/artex/internal/wordpress/themeartifact"
	"github.com/google/uuid"
)

type isolatedClusterPeer struct {
	seoThemeClusterPeer
	config        seoRemoteThemeWorker
	pauseApply    atomic.Bool
	failNextApply atomic.Bool
	dropResponse  atomic.Bool
	dropRestore   atomic.Bool
	sends         atomic.Int32
	restores      atomic.Int32
	legacy        atomic.Bool
	afterStatus   atomic.Pointer[func()]
}

func startIsolatedClusterPeer(t *testing.T, policy themeartifact.Policy, scope themeartifact.RemoteScope, source string, key []byte) *isolatedClusterPeer {
	t.Helper()
	store := themeartifact.Store{Root: t.TempDir(), Policy: policy, Key: key}
	if err := store.Initialize(source); err != nil {
		t.Fatal(err)
	}
	return serveIsolatedClusterPeer(t, store, scope)
}

func serveIsolatedClusterPeer(t *testing.T, store themeartifact.Store, scope themeartifact.RemoteScope) *isolatedClusterPeer {
	t.Helper()
	handler, err := store.RemoteHandler(scope)
	if err != nil {
		t.Fatal(err)
	}
	node := &isolatedClusterPeer{seoThemeClusterPeer: seoThemeClusterPeer{scope: scope, key: store.Key}}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(io.LimitReader(r.Body, 2<<20))
		if err != nil {
			t.Error(err)
			http.Error(w, "fixture read failed", http.StatusBadRequest)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(raw))
		var packet struct {
			Control themeartifact.ControlRequest `json:"control"`
		}
		if err := json.Unmarshal(raw, &packet); err != nil {
			t.Error(err)
			http.Error(w, "fixture packet invalid", http.StatusBadRequest)
			return
		}
		switch packet.Control.Action {
		case "observe":
			if node.legacy.Load() {
				w.WriteHeader(http.StatusForbidden)
				_, _ = io.WriteString(w, `{"reason":"invalid_authorization"}`)
				return
			}
		case "status":
			if after := node.afterStatus.Swap(nil); after != nil {
				old := httptest.NewRecorder()
				handler.ServeHTTP(old, r)
				(*after)()
				w.WriteHeader(old.Code)
				_, _ = w.Write(old.Body.Bytes())
				return
			}
		case "apply":
			node.sends.Add(1)
			if node.pauseApply.Load() || node.failNextApply.CompareAndSwap(true, false) {
				http.Error(w, "fixture worker temporarily unavailable", http.StatusServiceUnavailable)
				return
			}
		case "restore":
			node.restores.Add(1)
		}
		if packet.Control.Action == "apply" && node.dropResponse.CompareAndSwap(true, false) ||
			packet.Control.Action == "restore" && node.dropRestore.CompareAndSwap(true, false) {
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, r)
			if recorder.Code != http.StatusOK {
				t.Errorf("fixture lost a response before successful %s: %d", packet.Control.Action, recorder.Code)
			}
			http.Error(w, "fixture deliberately lost the committed response", http.StatusServiceUnavailable)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	template := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}
	der, err := x509.CreateCertificate(rand.Reader, template, template, public, private)
	if err != nil {
		t.Fatal(err)
	}
	certificate, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	clientRoots := x509.NewCertPool()
	clientRoots.AddCert(certificate)
	srv.TLS = &tls.Config{MinVersion: tls.VersionTLS13, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: clientRoots}
	srv.StartTLS()
	keyDER, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}
	credentials := t.TempDir()
	writeCredential := func(name string, data []byte) string {
		t.Helper()
		path := filepath.Join(credentials, name)
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	node.config = seoRemoteThemeWorker{Scope: scope, Endpoint: srv.URL,
		KeyFile: writeCredential("signing-key", []byte(hex.EncodeToString(store.Key))),
		TLS: themeartifact.TLSFiles{
			Certificate: writeCredential("client.pem", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
			Key:         writeCredential("client-key.pem", pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})),
			CA:          writeCredential("server-ca.pem", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})),
			PeerSHA256:  []string{themeartifact.Digest(srv.Certificate().Raw)},
		}}
	node.client, _, err = newSEOThemeWorker(seoMountedTheme{RemoteWorkers: []seoRemoteThemeWorker{node.config}}, store.Policy, scope)
	if err != nil {
		t.Fatal(err)
	}
	return node
}

func isolatedWorkerArtifact(t *testing.T, p themeartifact.Policy, task, id, from, to string) themeartifact.Artifact {
	t.Helper()
	base, after := themeartifact.Digest([]byte(from)), themeartifact.Digest([]byte(to))
	generation := func(hash string) string {
		result, err := themeartifact.Manifest([]themeartifact.File{{Path: "index.php", Hash: hash}})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	review, visual := themeartifact.Digest([]byte("independent reviewer")), themeartifact.Digest([]byte("independent visual reviewer"))
	now := time.Now().UTC()
	return themeartifact.Artifact{Version: themeartifact.Contract, ID: id, Site: p.Site, Theme: p.Theme, Task: task,
		Adapter: themeartifact.ClassicAdapter, PolicyRevision: p.Revision, Source: generation(base), Target: generation(after),
		TemplateEvidence: themeartifact.Digest([]byte("fixture route scope")), Issued: now, Expires: now.Add(10 * time.Minute),
		Changes: []themeartifact.Change{{Path: "index.php", Before: base, After: after, Data: []byte(to)}},
		Evidence: themeartifact.Evidence{CodeRole: base, ReviewRole: review, VisualRole: visual, CodeReview: review, VisualReview: visual,
			StaticCheck: after, NativeVersion: "fixture", Checks: []themeartifact.Check{{Route: "/", Source: after, At1440: after, At412: after}}}}
}

func prepareIsolatedClusterLedger(t *testing.T, source string) (*seoImageWorkflowTest, *seoThemeWorkerCluster, *isolatedClusterPeer, *isolatedClusterPeer) {
	t.Helper()
	f := newSEOImageWorkflowTest(t, seoImageWorkflowCase{})
	ctx := t.Context()
	site, shared, err := f.pg.CreateSEOSharedTask(ctx, db.SEOTaskRequest{SiteID: f.site.ID, Goal: "隔离节点部署恢复", Kind: db.SEOWorkflowKind}, "cluster-workers")
	if err != nil {
		t.Fatal(err)
	}
	tx, err := f.pg.BeginSEOBridge(ctx, f.site.ID, f.owner)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Close()
	installation := uuid.NewString()
	connection, err := tx.SaveConnection(wordpress.Profile{Identity: wordpress.Identity{
		Site: f.site.ID, Origin: f.site.Origin, RemoteID: installation, UserID: 1, Protocol: wordpress.Protocol,
	}}, wordpress.Credential{Login: "fixture", Password: "isolated-fixture"})
	if err != nil {
		t.Fatal(err)
	}
	implementation := db.SEOTemplateImplementationSettings{Theme: "fixture-theme", Routes: []string{"/"}, Files: []string{"index.php"}, AutoPublish: true}
	config, err := tx.SaveSEOTemplatePolicy(db.SEOBridgeMember{ID: f.owner, Role: "site_owner", Revision: 1},
		db.SEOTemplateDiscoveryChange{Settings: db.SEOTemplateDiscoverySettings{Enabled: true, Paths: implementation.Routes,
			Batch: 1, IntervalHours: 24, Implementation: &implementation}})
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "index.php"), []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	policy := themeartifact.Policy{Site: f.site.ID, Theme: implementation.Theme, Routes: implementation.Routes,
		Files: implementation.Files, Revision: config.Revision}
	workerA := startIsolatedClusterPeer(t, policy, themeartifact.RemoteScope{Installation: installation, Worker: "worker-a"}, root, bytes.Repeat([]byte{1}, 32))
	workerB := startIsolatedClusterPeer(t, policy, themeartifact.RemoteScope{Installation: installation, Worker: "worker-b"}, root, bytes.Repeat([]byte{2}, 32))
	operation, evidence := uuid.NewString(), uuid.NewString()
	artifact := isolatedWorkerArtifact(t, policy, site, operation, source, "<?php echo 'reviewed public theme';")
	op := &db.SEOTemplateFileRelease{Artifact: artifact, Payload: wordpress.Digest(artifact), Connection: connection.ID,
		ConnectionRevision: connection.Revision, Workers: []themeartifact.RemoteScope{workerA.scope, workerB.scope}}
	before := artifact.Changes[0].Before
	run := db.SEOTemplateImplementationRun{SEOTemplateImplementationRequest: db.SEOTemplateImplementationRequest{
		Site: f.site.ID, Connection: connection.ID, ConnectionRevision: connection.Revision, PolicyRevision: policy.Revision,
		Evidence: map[string]string{"/": evidence}, Workers: op.Workers, SourceManifest: []themeartifact.File{{Path: "index.php", Hash: before}},
		Files: []db.SEOTemplateSourceFile{{Path: "index.php", Hash: before, Text: source}},
	}, Policy: implementation, SourceHash: artifact.Source}
	observation := db.SEOTemplateObservation{Route: "/", Status: "resolved", Evidence: &wordpress.TemplateEvidence{
		Theme: policy.Theme, ParentTheme: policy.Theme, Context: "page",
		Source: wordpress.TemplateSource{ID: "fixture-template", Adapter: "classic_theme", Theme: policy.Theme, RelativePath: "index.php", Hash: before},
	}}
	f.exec(`INSERT INTO seo.template_source_versions(site_id,id,task_id,connection_id,connection_revision,policy_revision,route,status,reason,record)
VALUES($1,$2,$3,$4,$5,$6,'/','resolved','',$7)`, f.site.ID, evidence, site, connection.ID, connection.Revision, policy.Revision, mustJSON(observation))
	f.exec(`INSERT INTO seo.template_route_states(site_id,connection_id,connection_revision,policy_revision,route,latest_version,latest_confirmed_version,next_at)
VALUES($1,$2,$3,$4,'/',$5,$5,clock_timestamp()+interval '1 hour')`, f.site.ID, connection.ID, connection.Revision, policy.Revision, evidence)
	f.exec(`INSERT INTO seo.template_implementation_runs(site_id,task_id,policy_revision,record) VALUES($1,$2,$3,$4)`,
		f.site.ID, site, policy.Revision, mustJSON(run))
	candidate, vision := wordpress.Digest("verified source candidate"), uuid.NewString()
	f.exec(`INSERT INTO seo.template_candidates(site_id,task_id,revision,candidate_sha256,record)
VALUES($1,$2,1,$3,jsonb_build_object('writer_profile',jsonb_build_object('profile_id',$4::bigint)))`,
		f.site.ID, site, candidate, f.profiles[db.SEOContentRole])
	f.exec(`INSERT INTO seo.template_code_reviews(site_id,task_id,revision,verdict,record)
VALUES($1,$2,1,'passed',jsonb_build_object('reviewer_profile',jsonb_build_object('profile_id',$3::bigint)))`,
		f.site.ID, site, f.profiles[db.SEOReviewerRole])
	f.exec(`INSERT INTO seo.template_visual_attempts(site_id,id,task_id,candidate_sha256,profile)
VALUES($1,$2,$3,$4,jsonb_build_object('profile_id',$5::bigint))`, f.site.ID, vision, site, candidate, f.profiles[db.SEOFinalQARole])
	f.exec(`INSERT INTO seo.template_visual_results(site_id,attempt_id,record)
VALUES($1,$2,'{"status":"passed"}')`, f.site.ID, vision)
	f.exec(`INSERT INTO seo.template_file_releases(site_id,task_id,revision,operation_id,record) VALUES($1,$2,1,$3,$4)`,
		f.site.ID, site, operation, mustJSON(op))
	// Start from a signed and already authorized parent operation. The
	// coordinator still uses real task claims and all per-node send fences.
	f.exec(`INSERT INTO seo.template_dispatches(site_id,task_id,operation_id,transport,action,state) VALUES($1,$2,$3,'file','apply','reserved')`,
		f.site.ID, site, operation)
	for _, worker := range op.Workers {
		f.exec(`INSERT INTO seo.template_deployment_workers(site_id,task_id,operation_id,worker_id,installation_id,state)
VALUES($1,$2,$3,$4,$5,'reserved')`, f.site.ID, site, operation, worker.Worker, worker.Installation)
	}
	f.exec(`UPDATE seo.task_stages SET current_attempt=false WHERE shared_task_id=$1`, shared.ID)
	var intent int64
	if err := f.pg.QueryRowContext(ctx, `INSERT INTO public.exploration_nodes(exploration_id,kind,payload,priority,state,origin)
VALUES($1,'intent','{}',10,'open','system') RETURNING id`, shared.ExplorationID).Scan(&intent); err != nil {
		t.Fatal(err)
	}
	definition := db.SEOWorkflowStageSpec{Key: "template_publish-1", Role: db.SEOWordPressRole, Purpose: "续接两个隔离部署节点",
		Paths: []string{"/"}, ContractVersion: 4, DependsOn: []string{}}
	f.exec(`INSERT INTO seo.task_stages(id,site_id,seo_task_id,shared_task_id,shared_intent_id,stage_key,graph_revision,revision,role_key,stage_type,
priority,depends_on,definition,model_snapshot,budget_snapshot)
VALUES($1,$2,$3,$4,$5,$6,1,1,$7,'template_publish',10,'{}',$8,'null','{}')`,
		uuid.NewString(), f.site.ID, site, shared.ID, intent, definition.Key, definition.Role, mustJSON(definition))
	if err := f.pg.Dequeue(shared.ID, false); err != nil {
		t.Fatal(err)
	}
	var claim seoThemeWorkerCluster
	claim.ledger = f.pg
	claim.claimForTest(t, shared.ID, intent)
	cluster, err := newSEOThemeWorkerCluster(f.s, claim.stage, claim.token,
		seoMountedTheme{RemoteWorkers: []seoRemoteThemeWorker{workerA.config, workerB.config}}, policy, op)
	if err != nil {
		t.Fatal(err)
	}
	if started, err := f.pg.BeginSEOTemplateDispatch(ctx, shared.ID, intent, cluster.token, operation, "apply", true); err != nil || !started {
		t.Fatalf("reserve original deployment send: %t %v", started, err)
	}
	return f, cluster, workerA, workerB
}

func (c *seoThemeWorkerCluster) claimForTest(t *testing.T, shared, expected int64) {
	t.Helper()
	intent, token, err := c.ledger.ClaimSEOWorkflowIntent(t.Context(), shared, "isolated-centre")
	if err != nil || intent != expected {
		t.Fatalf("claim deployment intent %d: got %d, %v", expected, intent, err)
	}
	c.stage, err = c.ledger.LoadSEOWorkflowStage(t.Context(), shared, intent)
	if err != nil {
		t.Fatal(err)
	}
	c.token = token
}

func TestRemoteTemplateWorkerClusterResumesAndFencesRecovery(t *testing.T) {
	const source = "<?php echo 'original public theme';"
	f, cluster, a, b := prepareIsolatedClusterLedger(t, source)
	ctx := t.Context()
	op := cluster.op
	a.dropResponse.Store(true)
	b.pauseApply.Store(true)
	if receipt, err := cluster.Apply(ctx, op.Artifact, ""); err == nil || receipt.State == "applied" {
		t.Fatalf("partially distributed deployment was reported as applied: %+v %v", receipt, err)
	}
	if err := f.pg.RecordSEOTemplateDispatch(ctx, cluster.stage.SharedTaskID, cluster.stage.Intent, cluster.token, op.Artifact.ID, "apply",
		"verified", "template_release_verified"); !errors.Is(err, db.ErrSEOReleaseAuthority) {
		t.Fatalf("partially distributed deployment was verified: %v", err)
	}
	if info, err := a.client.Info(ctx); err != nil || info.CurrentVersion != op.Artifact.Target {
		t.Fatalf("lost response hid the committed generation: %+v %v", info, err)
	}
	if info, err := b.client.Info(ctx); err != nil || info.CurrentVersion != op.Artifact.Source {
		t.Fatalf("unavailable apply changed a remote generation: %+v %v", info, err)
	}
	old := *cluster
	f.exec(`UPDATE public.exploration_nodes SET last_heartbeat_at=clock_timestamp()-interval '1 hour' WHERE id=$1`, old.stage.Intent)
	if n, err := f.pg.Exploration(old.stage.Exploration).ResetRunningIntents(); err != nil || n != 1 {
		t.Fatalf("recover deployment intent: %d %v", n, err)
	}
	cluster.claimForTest(t, old.stage.SharedTaskID, old.stage.Intent)
	if old.token == cluster.token {
		t.Fatal("restart reused the old lease")
	}
	if _, err := old.Apply(ctx, op.Artifact, ""); !errors.Is(err, db.ErrIntentClaimLost) {
		t.Fatalf("stopped coordinator could send: %v", err)
	}
	b.pauseApply.Store(false)
	if receipt, err := cluster.Apply(ctx, op.Artifact, ""); err != nil || receipt.State != "applied" || receipt.Operation != op.Artifact.ID {
		t.Fatalf("original deployment did not resume: %+v %v", receipt, err)
	}
	if a.sends.Load() != 1 || b.sends.Load() != 2 {
		t.Fatalf("already applied node was sent the deployment again: A=%d B=%d", a.sends.Load(), b.sends.Load())
	}

	// An independent accepted release changes one node before rollback.
	drift := isolatedWorkerArtifact(t, cluster.policy, op.Artifact.Task, uuid.NewString(), string(op.Artifact.Changes[0].Data), "<?php echo 'independent node release';")
	signature, err := drift.Sign(cluster.policy, b.key, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if receipt, err := b.client.Apply(ctx, drift, signature); err != nil || receipt.State != "applied" {
		t.Fatalf("separate fixture operation did not install a new version: %+v %v", receipt, err)
	}
	partial, err := cluster.Status(ctx, op.Artifact.ID, op.Payload)
	if err != nil || partial.State != "partial" {
		t.Fatalf("independent versions were incorrectly treated as uniform: %+v %v", partial, err)
	}
	if err := f.pg.RestoreSEOTemplateFileRelease(ctx, cluster.stage.SharedTaskID, cluster.stage.Intent, cluster.token, op.Artifact.ID, partial); err != nil {
		t.Fatal(err)
	}
	if started, err := f.pg.BeginSEOTemplateDispatch(ctx, cluster.stage.SharedTaskID, cluster.stage.Intent, cluster.token, op.Artifact.ID, "restore", true); err != nil || !started {
		t.Fatalf("reserve original partial recovery send: %t %v", started, err)
	}
	if receipt, err := cluster.Restore(ctx, op.Artifact.ID, op.Payload); !errors.Is(err, themeartifact.ErrConflict) || receipt.State == "restored" {
		t.Fatalf("partial recovery was reported as restored: %+v %v", receipt, err)
	}
	if info, err := a.client.Info(ctx); err != nil || info.CurrentVersion != op.Artifact.Source {
		t.Fatalf("eligible node did not recover original bytes: %+v %v", info, err)
	}
	if info, err := b.client.Info(ctx); err != nil || info.CurrentVersion != drift.Target {
		t.Fatalf("conditional recovery overwrote independent deployment: %+v %v", info, err)
	}
	nodes, err := f.pg.SEOTemplateWorkerViews(ctx, cluster.stage.SiteID, cluster.stage.TaskID)
	if err != nil || len(nodes) != 2 || nodes[0].State != "restored" || nodes[1].State != "conflict" ||
		nodes[0].TargetVersion != op.Artifact.Target || nodes[1].TargetVersion != op.Artifact.Target ||
		nodes[0].RestoreAttempts != 1 || nodes[1].RestoreAttempts != 0 || a.restores.Load() != 1 || b.restores.Load() != 0 {
		t.Fatalf("partial recovery was not represented faithfully: %+v %v", nodes, err)
	}
	// Even an independently authorized revert to identical target bytes
	// must preserve the prior observation of a different generation.
	if receipt, err := b.client.Restore(ctx, drift.ID, wordpress.Digest(drift)); err != nil || receipt.State != "restored" {
		t.Fatalf("restore the independent fixture operation: %+v %v", receipt, err)
	}
	if receipt, err := cluster.Status(ctx, op.Artifact.ID, op.Payload); !errors.Is(err, themeartifact.ErrConflict) || receipt.State == "restored" {
		t.Fatalf("independent conflict was erased by bytes returning to the original target: %+v %v", receipt, err)
	}
	nodes, err = f.pg.SEOTemplateWorkerViews(ctx, cluster.stage.SiteID, cluster.stage.TaskID)
	if err != nil || len(nodes) != 2 || nodes[1].State != "conflict" || !nodes[1].IndependentConflict || nodes[1].RestoreAttempts != 0 {
		t.Fatalf("independent version evidence lost: %+v %v", nodes, err)
	}
}

func TestRemoteTemplateWorkerClusterRecoversLostRestoreResponse(t *testing.T) {
	f, cluster, a, b := prepareIsolatedClusterLedger(t, "<?php echo 'original public theme';")
	ctx := t.Context()
	op := cluster.op
	result, err := cluster.Apply(ctx, op.Artifact, "")
	if err != nil || result.State != "applied" || a.sends.Load() != 1 || b.sends.Load() != 1 {
		t.Fatalf("required nodes did not deploy once: %+v %v (A=%d B=%d)", result, err, a.sends.Load(), b.sends.Load())
	}
	if err := f.pg.RestoreSEOTemplateFileRelease(ctx, cluster.stage.SharedTaskID, cluster.stage.Intent, cluster.token, op.Artifact.ID, result); err != nil {
		t.Fatal(err)
	}
	started, err := f.pg.BeginSEOTemplateDispatch(ctx, cluster.stage.SharedTaskID, cluster.stage.Intent, cluster.token, op.Artifact.ID, "restore", true)
	if err != nil || !started {
		t.Fatalf("reserve original recovery send: %t %v", started, err)
	}
	a.dropRestore.Store(true)
	result, err = cluster.Restore(ctx, op.Artifact.ID, op.Payload)
	if err != nil || result.State != "restored" || result.Operation != op.Artifact.ID || a.dropRestore.Load() {
		t.Fatalf("reconcile committed restore on original operation: %+v %v", result, err)
	}
	if repeated, err := cluster.Restore(ctx, op.Artifact.ID, op.Payload); err != nil || repeated != result {
		t.Fatalf("repeat reconciliation changed the result: %+v %v", repeated, err)
	}
	if a.restores.Load() != 1 || b.restores.Load() != 1 {
		t.Fatalf("already recovered node was sent restoration again: A=%d B=%d", a.restores.Load(), b.restores.Load())
	}
	if err := f.pg.CompleteSEOTemplateFileRestore(ctx, cluster.stage.SharedTaskID, cluster.stage.Intent, cluster.token, result); err != nil {
		t.Fatalf("settle matching receipts and source versions: %v", err)
	}
	for _, action := range []string{"apply", "restore"} {
		dispatch, err := f.pg.SEOTemplateDispatch(ctx, cluster.stage.SharedTaskID, cluster.stage.Intent, cluster.token, op.Artifact.ID, action)
		if err != nil || dispatch.State != "restored" {
			t.Fatalf("%s did not settle: %+v %v", action, dispatch, err)
		}
	}
	// The coordinator can restart after the transaction commits but before
	// closing the host stage, when its last live checks have already aged out.
	f.exec(`UPDATE seo.template_deployment_workers SET observed_at=clock_timestamp()-interval '5 minutes' WHERE operation_id=$1`, op.Artifact.ID)
	f.exec(`UPDATE public.exploration_nodes SET last_heartbeat_at=clock_timestamp()-interval '1 hour' WHERE id=$1`, cluster.stage.Intent)
	if n, err := f.pg.Exploration(cluster.stage.Exploration).ResetRunningIntents(); err != nil || n != 1 {
		t.Fatalf("recover the settled deployment intent: %d %v", n, err)
	}
	cluster.claimForTest(t, cluster.stage.SharedTaskID, cluster.stage.Intent)
	if done, err := f.pg.ReconcileSEOTemplateFileRestore(ctx, cluster.stage.SharedTaskID, cluster.stage.Intent, cluster.token, op.Artifact.ID); err != nil || !done {
		t.Fatalf("durable restore became unprovable after restart: settled=%t err=%v", done, err)
	}
	if a.restores.Load() != 1 || b.restores.Load() != 1 {
		t.Fatalf("restarting after settlement replayed a restore: A=%d B=%d", a.restores.Load(), b.restores.Load())
	}
}

func TestRemoteTemplateWorkerAttemptExpiresOnlyAtWorker(t *testing.T) {
	expires := time.Unix(1800000000, 0)
	central := expires.Add(3 * time.Second)
	worker := expires.Add(-time.Second)
	if remoteWorkerApplyPermitExpired(1, expires, worker, central) {
		t.Fatal("the origin clock cannot settle a previously attempted mutation")
	}
	if remoteWorkerApplyPermitExpired(1, expires, time.Time{}, central) {
		t.Fatal("an older worker without a time observation cannot settle an attempted mutation")
	}
	if !remoteWorkerApplyPermitExpired(1, expires, expires, central) {
		t.Fatal("a locked observation after the worker's expiry must settle the absent attempt")
	}
	if !remoteWorkerApplyPermitExpired(0, expires, worker, central) {
		t.Fatal("an unsent, centrally expired permit cannot create a future mutation")
	}
}

func TestRemoteTemplateWorkerClusterReconcilesLegacyReadsAcrossLateMutations(t *testing.T) {
	const source = "<?php echo 'original public theme';"
	f, cluster, a, b := prepareIsolatedClusterLedger(t, source)
	ctx := t.Context()
	op := cluster.op
	nodes := func() []db.SEOTemplateWorkerState {
		t.Helper()
		result, err := f.pg.SEOTemplateWorkerViews(ctx, cluster.stage.SiteID, cluster.stage.TaskID)
		if err != nil || len(result) != 2 {
			t.Fatalf("load deployment peers: %+v %v", result, err)
		}
		return result
	}
	begin := func(action string, worker themeartifact.RemoteScope) {
		t.Helper()
		ok, err := f.pg.BeginSEOTemplateWorker(ctx, cluster.stage.SharedTaskID, cluster.stage.Intent, cluster.token, op.Artifact.ID, action, worker)
		if err != nil || !ok {
			t.Fatalf("durable %s fence on %s: %t %v", action, worker.Worker, ok, err)
		}
	}
	apply := func(peer *isolatedClusterPeer) {
		signed, err := op.Artifact.Sign(cluster.policy, peer.key, time.Now())
		if err != nil {
			t.Error(err)
			return
		}
		if r, err := peer.client.Apply(ctx, op.Artifact, signed); err != nil || r.State != "applied" {
			t.Errorf("late apply on %s did not commit: %+v %v", peer.scope.Worker, r, err)
		}
	}
	restore := func(peer *isolatedClusterPeer) {
		if r, err := peer.client.Restore(ctx, op.Artifact.ID, op.Payload); err != nil || r.State != "restored" {
			t.Errorf("late restore on %s did not commit: %+v %v", peer.scope.Worker, r, err)
		}
	}
	restart := func() {
		t.Helper()
		f.exec(`UPDATE public.exploration_nodes SET last_heartbeat_at=clock_timestamp()-interval '1 hour' WHERE id=$1`, cluster.stage.Intent)
		if n, err := f.pg.Exploration(cluster.stage.Exploration).ResetRunningIntents(); err != nil || n != 1 {
			t.Fatalf("restart coordinator for the original operation: %d %v", n, err)
		}
		cluster.claimForTest(t, cluster.stage.SharedTaskID, cluster.stage.Intent)
	}
	if _, err := cluster.Status(ctx, op.Artifact.ID, op.Payload); !errors.Is(err, themeartifact.ErrAbsent) {
		t.Fatalf("initial deployment is not available: %v", err)
	}
	begin("apply", a.scope)
	begin("apply", b.scope)
	apply(b)
	a.legacy.Store(true)
	lateApply := func() { apply(a) }
	a.afterStatus.Store(&lateApply)
	result, err := cluster.Status(ctx, op.Artifact.ID, op.Payload)
	if a.afterStatus.Load() != nil || !errors.Is(err, errThemeWorkersPending) || result.State != "" || nodes()[0].State != "applying" {
		t.Fatalf("legacy absent receipt and target generation must stay pending: %+v %v", result, err)
	}
	restart()
	result, err = cluster.Status(ctx, op.Artifact.ID, op.Payload)
	if err != nil || result.State != "applied" || result.Operation != op.Artifact.ID || a.sends.Load() != 1 || b.sends.Load() != 1 {
		t.Fatalf("coordinator failed to recover the original apply without duplicate writes: %+v %v", result, err)
	}

	// Simulate the historical false classification from the previous
	// coordinator. A split read alone cannot erase it. The exact locked
	// receipt and matching generation can append a correction.
	f.exec(`UPDATE seo.template_deployment_workers SET state='conflict',reason='template_worker_version_conflict'
WHERE (operation_id,worker_id)=($1,$2)`, op.Artifact.ID, a.scope.Worker)
	f.exec(`INSERT INTO seo.template_deployment_worker_events(site_id,operation_id,worker_id,state,apply_attempts,restore_attempts,current_version,reason,receipt)
SELECT site_id,operation_id,worker_id,state,apply_attempts,restore_attempts,current_version,reason,receipt FROM seo.template_deployment_workers
WHERE (operation_id,worker_id)=($1,$2)`, op.Artifact.ID, a.scope.Worker)
	if _, err := cluster.Status(ctx, op.Artifact.ID, op.Payload); !errors.Is(err, errThemeWorkersPending) || nodes()[0].State != "conflict" {
		t.Fatalf("compatibility reads corrected old conflict without locked evidence: %v", err)
	}
	a.legacy.Store(false)
	result, err = cluster.Status(ctx, op.Artifact.ID, op.Payload)
	if err != nil || result.State != "applied" || nodes()[0].Reason != "template_worker_conflict_corrected" {
		t.Fatalf("atomic exact receipt could not reconcile history: %+v %v", result, err)
	}
	var historical, corrections int
	err = f.pg.QueryRowContext(ctx, `SELECT count(*) FILTER(WHERE state='conflict'),count(*) FILTER(WHERE reason='template_worker_conflict_corrected')
FROM seo.template_deployment_worker_events WHERE (operation_id,worker_id)=($1,$2)`, op.Artifact.ID, a.scope.Worker).Scan(&historical, &corrections)
	if err != nil || historical < 1 || corrections != 1 {
		t.Fatalf("correction lost historical conflict or failed to append new evidence: %d %d %v", historical, corrections, err)
	}
	if err := f.pg.RestoreSEOTemplateFileRelease(ctx, cluster.stage.SharedTaskID, cluster.stage.Intent, cluster.token, op.Artifact.ID, result); err != nil {
		t.Fatal(err)
	}
	if ok, err := f.pg.BeginSEOTemplateDispatch(ctx, cluster.stage.SharedTaskID, cluster.stage.Intent, cluster.token, op.Artifact.ID, "restore", true); err != nil || !ok {
		t.Fatalf("durable parent restore: %t %v", ok, err)
	}
	begin("restore", a.scope)
	begin("restore", b.scope)
	restore(b)
	a.legacy.Store(true)
	lateRestore := func() { restore(a) }
	a.afterStatus.Store(&lateRestore)
	result, err = cluster.Status(ctx, op.Artifact.ID, op.Payload)
	if a.afterStatus.Load() != nil || err != nil || result.State != "restoring" || nodes()[0].State != "restoring" {
		t.Fatalf("legacy applied receipt and source generation must stay pending: %+v %v", result, err)
	}
	restart()
	result, err = cluster.Restore(ctx, op.Artifact.ID, op.Payload)
	if err != nil || result.State != "restored" || result.Operation != op.Artifact.ID || a.restores.Load() != 1 || b.restores.Load() != 1 {
		t.Fatalf("coordinator repeated or lost original restore after restart: %+v %v", result, err)
	}
}
