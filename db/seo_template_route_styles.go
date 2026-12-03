package db

import (
	"errors"
	"slices"

	"github.com/Autumn-27/artex/internal/wordpress"
)

var ErrSEOTemplateStyleRelationship = errors.New("template_style_relationship_unresolved")

const (
	templateStylePresent       = "required_present"
	templateStyleAbsent        = "required_absent"
	templateStyleNotApplicable = "not_applicable"
)

type SEOTemplateStyleRequirement struct {
	Selector string                          `json:"selector"`
	Property string                          `json:"property"`
	Status   string                          `json:"status"`
	Before   wordpress.TemplateComputedStyle `json:"before"`
}

type seoTemplateStyleSlot struct {
	route string
	width int
}

func (preview *SEOTemplateRenderedPreview) ResolveRouteStyles(probes []wordpress.TemplateComputedStyle) error {
	resolved, err := resolveSEOTemplateStyleRequirements(probes, preview.Captures, preview.StyleBaseline, preview.BatchNumber > 0)
	if err != nil {
		return err
	}
	for i := range preview.Captures {
		capture := &preview.Captures[i]
		capture.StyleRequirements = resolved[seoTemplateStyleSlot{capture.Route, capture.Width}]
	}
	return nil
}

// A batch can consist entirely of routes to which an explicitly mapped
// selector does not apply. The joined preview must still prove that the
// candidate actually changed or removed each targeted selector somewhere.
func (proof SEOTemplatePreviewProof) hasApplicableBatchStyles() bool {
	for i, probe := range proof.StyleProbes {
		required := templateStylePresent
		if probe.Missing {
			required = templateStyleAbsent
		}
		if !slices.ContainsFunc(proof.Frames, func(frame SEOTemplateFrameDigest) bool {
			return i < len(frame.StyleRequirements) && frame.StyleRequirements[i].Status == required && proof.RequiredFrameStylesObserved(frame)
		}) {
			return false
		}
	}
	return true
}

func (proof SEOTemplatePreviewProof) RequiredFrameStylesObserved(frame SEOTemplateFrameDigest) bool {
	if proof.ImpactManifest == "" {
		return proof.RequiredStylesObserved(frame.ComputedStyles)
	}
	if len(frame.StyleRequirements) != len(proof.StyleProbes) {
		return false
	}
	if len(proof.StyleProbes) == 0 {
		return true
	}
	if len(frame.ComputedStyles) != len(proof.StyleProbes) {
		return false
	}
	for i, probe := range proof.StyleProbes {
		requirement, actual := frame.StyleRequirements[i], frame.ComputedStyles[i]
		if requirement.Selector != probe.Selector || requirement.Property != probe.Property ||
			!sameSEOStyleObservation(probe, actual) {
			return false
		}
		switch requirement.Status {
		case templateStylePresent:
			if probe.Missing || actual.Missing || (probe.Value != "" && actual.Value != probe.Value) {
				return false
			}
		case templateStyleAbsent:
			if !probe.Missing || !actual.Missing {
				return false
			}
		case templateStyleNotApplicable:
			if !requirement.Before.Missing || !actual.Missing {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// A missing selector in the proposed render alone is inconclusive. Where the
// original selector is known, an independently captured public baseline
// distinguishes a route where it does not apply from one broken by the change.
func resolveSEOTemplateStyleRequirements(probes []wordpress.TemplateComputedStyle, captures []SEOTemplateRenderCapture,
	baseline []SEOTemplateFrameDigest, batched bool) (map[seoTemplateStyleSlot][]SEOTemplateStyleRequirement, error) {
	if len(probes) == 0 {
		return nil, nil
	}
	if len(captures) != len(baseline) {
		return nil, ErrSEOTemplateStyleRelationship
	}
	beforeBySlot := make(map[seoTemplateStyleSlot][]wordpress.TemplateComputedStyle, len(baseline))
	for _, frame := range baseline {
		key := seoTemplateStyleSlot{frame.Route, frame.Width}
		if len(frame.ComputedStyles) != len(probes) || beforeBySlot[key] != nil {
			return nil, ErrSEOTemplateStyleRelationship
		}
		beforeBySlot[key] = frame.ComputedStyles
	}
	seenBefore, seenAfter := make([]bool, len(probes)), make([]bool, len(probes))
	for _, capture := range captures {
		key := seoTemplateStyleSlot{capture.Route, capture.Width}
		before := beforeBySlot[key]
		if len(before) != len(probes) || len(capture.ComputedStyles) != len(probes) {
			return nil, ErrSEOTemplateStyleRelationship
		}
		for i, probe := range probes {
			old := probe
			if probe.OriginalSelector != "" {
				old.Selector = probe.OriginalSelector
			}
			if !sameSEOStyleObservation(old, before[i]) || !sameSEOStyleObservation(probe, capture.ComputedStyles[i]) {
				return nil, ErrSEOTemplateStyleRelationship
			}
			seenBefore[i] = seenBefore[i] || !before[i].Missing
			seenAfter[i] = seenAfter[i] || !capture.ComputedStyles[i].Missing
		}
	}
	resolved := make(map[seoTemplateStyleSlot][]SEOTemplateStyleRequirement, len(captures))
	for _, capture := range captures {
		key := seoTemplateStyleSlot{capture.Route, capture.Width}
		before := beforeBySlot[key]
		for i, probe := range probes {
			actual := capture.ComputedStyles[i]
			var status string
			switch {
			case probe.Missing && actual.Missing && !before[i].Missing:
				status = templateStyleAbsent
			case !probe.Missing && !actual.Missing && (probe.Value == "" || actual.Value == probe.Value):
				status = templateStylePresent
			case actual.Missing && before[i].Missing && probe.OriginalSelector != "" &&
				(batched || probe.Missing && seenBefore[i] || !probe.Missing && seenAfter[i]):
				status = templateStyleNotApplicable
			default:
				return nil, ErrSEOTemplateStyleRelationship
			}
			resolved[key] = append(resolved[key], SEOTemplateStyleRequirement{
				Selector: probe.Selector, Property: probe.Property, Status: status, Before: before[i],
			})
		}
	}
	return resolved, nil
}

func sameSEOStyleObservation(probe, actual wordpress.TemplateComputedStyle) bool {
	return actual.Selector == probe.Selector && actual.Property == probe.Property && actual.Valid()
}
