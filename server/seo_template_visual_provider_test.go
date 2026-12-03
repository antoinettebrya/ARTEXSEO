package server

import (
	"testing"

	"github.com/Autumn-27/artex/agent"
)

func TestSEOTemplateVisualSeparatesKnownOutageFromUnknown(t *testing.T) {
	for _, tc := range []struct {
		name string
		call agent.ImageCallError
		want string
	}{
		{"rate limit", agent.ImageCallError{Retry: true}, "template_visual_provider_unavailable"},
		{"unknown", agent.ImageCallError{Retry: true, Unknown: true}, "template_visual_unknown"},
		{"unsupported", agent.ImageCallError{Retry: true, AlternateOnly: true}, "template_visual_failed"},
		{"invalid request", agent.ImageCallError{}, "template_visual_failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := classifySEOTemplateVisual(agent.ImageReviewResult{}, &tc.call, "candidate", 500)
			out, err := seoTemplateVisualOutput(result)
			if err != nil || out.Error != tc.want {
				t.Fatalf("got %q %v, want %q", out.Error, err, tc.want)
			}
		})
	}
}
