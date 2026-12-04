package db

import (
	"testing"
	"time"

	"github.com/Autumn-27/artex/internal/wordpress/themeartifact"
)

func TestSEOTemplateWorkerTerminalEvidenceRequiresCurrentGeneration(t *testing.T) {
	artifact := themeartifact.Artifact{ID: "fixture-operation", Source: themeartifact.Digest([]byte("source")),
		Target: themeartifact.Digest([]byte("target"))}
	op := SEOTemplateFileRelease{Artifact: artifact, Payload: themeartifact.Digest([]byte("artifact"))}
	applied := themeartifact.Receipt{Operation: artifact.ID, Source: artifact.Source, Target: artifact.Target,
		Payload: op.Payload, State: "applied"}
	restored := applied
	restored.State = "restored"
	mismatched := restored
	mismatched.Payload = themeartifact.Digest([]byte("independent operation"))

	cases := []struct {
		name     string
		previous string
		state    SEOTemplateWorkerState
		allowed  bool
	}{
		{"apply proven", "applying", SEOTemplateWorkerState{State: "applied", CurrentVersion: artifact.Target, Receipt: &applied}, true},
		{"apply receipt with drift", "applying", SEOTemplateWorkerState{State: "applied", CurrentVersion: artifact.Source, Receipt: &applied}, false},
		{"restore proven", "restoring", SEOTemplateWorkerState{State: "restored", CurrentVersion: artifact.Source, Receipt: &restored}, true},
		{"restore receipt with drift", "restoring", SEOTemplateWorkerState{State: "restored", CurrentVersion: artifact.Target, Receipt: &restored}, false},
		{"explicit restore rejection keeps applied version", "restoring", SEOTemplateWorkerState{State: "restore_rejected", CurrentVersion: artifact.Target, Receipt: &applied}, true},
		{"restore rejection without original receipt", "restoring", SEOTemplateWorkerState{State: "restore_rejected", CurrentVersion: artifact.Target}, false},
		{"another package cannot restore", "restoring", SEOTemplateWorkerState{State: "restored", CurrentVersion: artifact.Source, Receipt: &mismatched}, false},
		{"lost receipt cannot undo applied fact", "applied", SEOTemplateWorkerState{State: "unapplied", CurrentVersion: artifact.Source}, false},
		{"transient observation preserves state", "applied", SEOTemplateWorkerState{State: "applied", Reason: "template_worker_version_unavailable"}, true},
		{"initial send unknown", "applying", SEOTemplateWorkerState{State: "apply_unknown", Reason: "template_worker_apply_response_unknown"}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := validSEOTemplateWorkerObservation(tc.previous, tc.state, op); got != tc.allowed {
				t.Fatalf("observation bound to parent and active generation = %t, want %t", got, tc.allowed)
			}
		})
	}
}

func TestSEOTemplateWorkerConflictCorrectionRequiresExactLockedEvidence(t *testing.T) {
	a := themeartifact.Artifact{ID: "exact-fixture-operation", Site: "fixture-site", Theme: "fixture-theme", PolicyRevision: 2,
		Source: themeartifact.Digest([]byte("before")), Target: themeartifact.Digest([]byte("after"))}
	op := SEOTemplateFileRelease{Artifact: a, Payload: themeartifact.Digest([]byte("payload"))}
	scope := themeartifact.RemoteScope{Installation: "323a8a7e-b088-4b6b-9bd9-474017a1128b", Worker: "fixture-peer"}
	r := themeartifact.Receipt{Operation: a.ID, Source: a.Source, Target: a.Target, Payload: op.Payload, State: "restored"}
	observation := SEOTemplateWorkerState{Scope: scope, State: "restored", CurrentVersion: a.Source, Receipt: &r,
		Reason: "template_worker_conflict_corrected"}
	if validSEOTemplateWorkerObservation("conflict", observation, op) {
		t.Fatal("legacy evidence repaired historical conflict")
	}
	proof := themeartifact.OperationObservation{Contract: themeartifact.OperationObservationContract,
		Worker: themeartifact.WorkerInfo{Contract: themeartifact.RemoteControlContract, Scope: scope, Site: a.Site, Theme: a.Theme,
			Revision: a.PolicyRevision, CurrentVersion: a.Source, ObservedAt: time.Now()}, Operation: a.ID, Payload: op.Payload, Receipt: &r}
	observation.ConflictCorrection = &proof
	if !validSEOTemplateWorkerObservation("conflict", observation, op) {
		t.Fatal("exact locked restore evidence was refused")
	}
	proof.Worker.Scope.Worker = "another-worker"
	if validSEOTemplateWorkerObservation("conflict", observation, op) {
		t.Fatal("another Worker's evidence repaired historical conflict")
	}
	proof.Worker.Scope = scope
	proof.Worker.CurrentVersion = a.Target
	if validSEOTemplateWorkerObservation("conflict", observation, op) {
		t.Fatal("a different active generation repaired historical conflict")
	}
}
