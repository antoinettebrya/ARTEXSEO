package db

import (
	"testing"

	"github.com/Autumn-27/artex/internal/wordpress"
)

func TestSEOReleasePolicyAndQuota(t *testing.T) {
	settings := SEOReleaseSettings{Enabled: true, Types: []string{"post"}, Statuses: []string{"publish"}, Paths: []string{"/pilot/"},
		Actions: []string{wordpress.PublishDraft, wordpress.UpdateReleased}, FinalQA: true, IndependentModels: true, Readback: true,
		DailyPublishes: 1, DailyUpdates: 1, DailyOperations: 3, TaskTokens: 20000, DailyTokens: 30000, DailyCost: 1000000}
	paths := []string{"/", "/pilot/"}
	if !validSEOReleaseSettings(settings, paths) || validSEOReleaseSettings(settings, []string{"/other/"}) {
		t.Fatal("release policy did not enforce the site path scope")
	}
	p := SEOReleasePolicy{SEOReleaseSettings: settings}
	if !p.allows("/pilot/", wordpress.StageDraft) || p.allows("/other/", wordpress.UpdateReleased) || p.allows("/pilot/", wordpress.RestoreRelease) {
		t.Fatal("release policy granted an unapproved operation")
	}
	nested := settings
	nested.Paths = []string{"/guides/how-to/pilot/"}
	if !validSEOReleaseSettings(nested, append(paths, nested.Paths[0])) || validSEOReleaseSettings(nested, paths) {
		t.Fatal("directory syntax changed the exact site-path authorization")
	}
	tests := []struct {
		action                   string
		operations, parts, edits int
		want                     bool
	}{
		{wordpress.StageDraft, 1, 0, 1, true},
		{wordpress.StageDraft, 2, 0, 0, false},
		{wordpress.StageDraft, 0, 1, 0, false},
		{wordpress.PublishDraft, 2, 0, 0, true},
		{wordpress.PublishDraft, 3, 0, 0, false},
		{wordpress.UpdateReleased, 1, 0, 1, false},
		{wordpress.RestoreRelease, 2, 0, 1, false},
	}
	for _, tc := range tests {
		if got := hasSEOReleaseQuota(p, tc.action, tc.operations, tc.parts, tc.edits); got != tc.want {
			t.Errorf("%+v produced quota decision %v", tc, got)
		}
	}
	settings.IndependentModels = false
	if validSEOReleaseSettings(settings, paths) {
		t.Fatal("independent models can be disabled in an active release policy")
	}
}
