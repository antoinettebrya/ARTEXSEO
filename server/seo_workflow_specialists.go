package server

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Autumn-27/artex/db"
)

type workflowSpecialistContract struct {
	Instructions string
	PromptSchema string
	Schema       map[string]any
	Details      map[string]any
}

var workflowSpecialists = map[string]workflowSpecialistContract{
	db.SEOResearchRole: specialistContract(
		"Identify a scoped research finding and the next evidence to collect. Match focus to observed page, Search Console, or archived SERP evidence.",
		map[string]any{"focus": specialistChoice("page", "visibility", "serp"), "finding": specialistText(200), "next_check": specialistText(160)}),
	db.SEOKeywordRole: specialistContract(
		"Assess a query actually present in a cited Search Console or keyword-metrics row for the path. Classify inferred intent and explain its relevance. Metrics are attached by the server.",
		map[string]any{"query": specialistText(120), "intent": specialistChoice("informational", "navigational", "commercial", "transactional", "mixed", "unknown"),
			"assessment": specialistText(180)}),
	db.SEOTechnicalRole: specialistContract(
		"Diagnose a captured HTTP status, canonical, robots directive or structured data signal. Cite the observed check and describe a follow-up verification.",
		map[string]any{"check": specialistChoice("http_status", "canonical", "robots", "structured_data"), "severity": specialistChoice("info", "warning", "critical"),
			"finding": specialistText(200), "next_check": specialistText(160)}),
	db.SEOContentRole: specialistContract(
		"Prepare an editorial brief for a captured page, with audience, purpose and outline. Supply research requirements for editorial review. Keep the result at the brief stage.",
		map[string]any{"working_title": specialistText(120), "audience": specialistText(120), "objective": specialistText(180),
			"outline": map[string]any{"type": "array", "minItems": 1, "maxItems": 5, "items": specialistText(100)}}),
	db.SEOOnPageRole: specialistContract(
		"Recommend a plain-text replacement for one captured title, description or H1. Choose a field present in the editorial observation. The recommendation is advisory.",
		map[string]any{"field": specialistChoice("title", "description", "h1"), "suggestion": specialistText(200), "reason": specialistText(160)}),
	db.SEOInternalLinkRole: specialistContract(
		"Recommend a link only between two distinct paths with cited captured link evidence. Omit already-observed outgoing paths. Supply proposed anchor text and placement for review.",
		map[string]any{"target_path": specialistText(1024), "anchor": specialistText(100), "placement": specialistText(120), "reason": specialistText(160)}),
	db.SEOImageRole: specialistContract(
		"Prepare an image requirement for a captured page. Describe its purpose, placement, aspect ratio and rights to verify. Provide alt text for informative images and leave it empty for decorative images.",
		map[string]any{"purpose": specialistText(180), "placement": specialistText(100), "usage": specialistChoice("informative", "decorative"),
			"aspect_ratio": specialistChoice("1:1", "4:3", "3:2", "16:9", "9:16", "flexible"),
			"alt_text":     map[string]any{"type": "string", "maxLength": 125}, "rights_requirements": specialistText(160)}),
	db.SEOWordPressRole: specialistContract(
		"Assess the recorded Bridge connection, mapping or saved object version for the approved path. Explain what an operator needs to verify before a future change can be reviewed.",
		map[string]any{"review_focus": specialistChoice("connection", "page_mapping", "recorded_version"), "review_note": specialistText(220)}),
}

func specialistText(limit int) map[string]any {
	return map[string]any{"type": "string", "minLength": 1, "maxLength": limit}
}

func specialistChoice(values ...string) map[string]any {
	return map[string]any{"type": "string", "enum": values}
}

func specialistObject(fields map[string]any) map[string]any {
	keys := slices.Sorted(maps.Keys(fields))
	required := make([]any, len(keys)) // Norma's schema validator reads JSON-shaped required lists.
	for i, key := range keys {
		required[i] = key
	}
	return map[string]any{"type": "object", "additionalProperties": false, "required": required, "properties": fields}
}

func specialistContract(instructions string, details map[string]any) workflowSpecialistContract {
	detailSchema := specialistObject(details)
	item := specialistObject(map[string]any{
		"path": specialistText(1024), "details": detailSchema,
		"evidence_ids": map[string]any{"type": "array", "minItems": 1, "maxItems": 3, "items": specialistText(64), "uniqueItems": true},
	})
	fields := maps.Clone(workflowFindingSchema["properties"].(map[string]any))
	delete(fields, "needs_replan")
	fields["artifacts"] = map[string]any{"type": "array", "maxItems": 4, "items": item}
	prompt, err := json.Marshal(detailSchema)
	if err != nil {
		panic(err)
	}
	return workflowSpecialistContract{Instructions: instructions, PromptSchema: string(prompt), Schema: specialistObject(fields), Details: details}
}

type workflowArtifact struct {
	Path     string                `json:"path"`
	Evidence []string              `json:"evidence_ids"`
	Details  map[string]any        `json:"details"`
	Basis    []workflowArtifactRef `json:"basis,omitempty"`
}

func (a workflowArtifact) text(key string) string {
	value, _ := a.Details[key].(string)
	return value
}

type workflowArtifactRef struct {
	Tool     string                     `json:"tool"`
	Evidence string                     `json:"evidence_id"`
	Path     string                     `json:"path"`
	Facts    map[string]json.RawMessage `json:"facts"`
}

type workflowSpecialistResult struct {
	workflowFindings
	ContractVersion int                `json:"contract_version"`
	Artifacts       []workflowArtifact `json:"artifacts"`
}

func parseWorkflowSpecialist(raw, role string, input db.SEOWorkflowInput) (json.RawMessage, bool, error) {
	contract, ok := workflowSpecialists[role]
	if !ok {
		return nil, false, db.ErrSEOWorkflowPlan
	}
	var result workflowSpecialistResult
	if err := decodeWorkflowContract(raw, contract.Schema, &result); err != nil {
		return nil, false, err
	}
	if len(result.Artifacts) > 4 || len(result.Artifacts) == 0 && len(result.Gaps) == 0 {
		return nil, false, db.ErrSEOWorkflowPlan
	}
	if err := validateWorkflowFindings(result.workflowFindings, false, input); err != nil {
		return nil, false, err
	}
	result.ContractVersion = db.SEOSpecialistContractVersion
	direct := workflowArtifactRecords(input)
	seen := map[string]bool{}
	for i := range result.Artifacts {
		artifact := &result.Artifacts[i]
		if !slices.Contains(input.Scope.Paths, artifact.Path) || !validSpecialistDetails(artifact.Details, contract.Details) ||
			len(artifact.Evidence) < 1 || len(artifact.Evidence) > 3 {
			return nil, false, db.ErrSEOWorkflowPlan
		}
		var references []workflowArtifactRecord
		ids := map[string]bool{}
		for _, id := range artifact.Evidence {
			source := direct[id]
			if ids[id] || !slices.Contains(source.paths, artifact.Path) {
				return nil, false, db.ErrSEOWorkflowPlan
			}
			ids[id] = true
			references = append(references, source.records...)
		}
		artifact.Basis = specialistArtifactBasis(role, *artifact, references, input.Scope.Paths)
		key := specialistArtifactKey(*artifact)
		if len(artifact.Basis) == 0 || seen[key] {
			return nil, false, db.ErrSEOWorkflowPlan
		}
		seen[key] = true
	}
	body, err := json.Marshal(result)
	return body, false, err
}

func specialistArtifactKey(artifact workflowArtifact) string {
	for _, key := range []string{"query", "field", "target_path", "check", "focus", "review_focus"} {
		if value := artifact.text(key); value != "" {
			return artifact.Path + "\n" + strings.ToLower(strings.TrimSpace(value))
		}
	}
	return artifact.Path
}

func validSpecialistDetails(details, rules map[string]any) bool {
	for key, definition := range rules {
		rule := definition.(map[string]any)
		if rule["type"] == "array" {
			items, ok := details[key].([]any)
			if !ok || len(items) < rule["minItems"].(int) || len(items) > rule["maxItems"].(int) {
				return false
			}
			for _, item := range items {
				if !validSpecialistText(item, rule["items"].(map[string]any)) {
					return false
				}
			}
		} else if !validSpecialistText(details[key], rule) {
			return false
		}
	}
	return true
}

func validSpecialistText(value any, rule map[string]any) bool {
	text, ok := value.(string)
	if !ok || strings.ContainsFunc(text, unicode.IsControl) {
		return false
	}
	if choices, ok := rule["enum"].([]string); ok {
		return slices.Contains(choices, text)
	}
	maximum, _ := rule["maxLength"].(int)
	minimum, _ := rule["minLength"].(int)
	return utf8.RuneCountInString(text) <= maximum && (minimum == 0 || strings.TrimSpace(text) != "")
}
