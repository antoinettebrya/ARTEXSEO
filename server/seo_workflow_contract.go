package server

import (
	_ "embed"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/Autumn-27/artex/db"
	actool "github.com/Autumn-27/norma/tool"
)

//go:embed seo_workflow_plan.schema.json
var seoWorkflowPlanSchema string

var workflowPlanSchema = mustWorkflowSchema(seoWorkflowPlanSchema)

var workflowMasterSchema = mustWorkflowSchema(`{
  "type":"object","additionalProperties":false,
  "required":["summary","objectives","roles","gaps"],
  "properties":{"summary":{"type":"string"},"objectives":{"type":"array","items":{"type":"string"}},
    "roles":{"type":"array","items":{"type":"string"}},"gaps":{"type":"array","items":{"type":"string"}}}
}`)

var workflowFindingSchema = mustWorkflowSchema(`{
  "type":"object","additionalProperties":false,
  "required":["summary","observations","recommendations","gaps"],
  "properties":{"summary":{"type":"string"},
    "observations":{"type":"array","items":{"type":"object","additionalProperties":false,"required":["path","text","evidence_ids"],
    "properties":{"path":{"type":"string"},"text":{"type":"string"},"evidence_ids":{"type":"array","items":{"type":"string"}}}}},
    "recommendations":{"type":"array","items":{"type":"string"}},"gaps":{"type":"array","items":{"type":"string"}},
    "needs_replan":{"type":"boolean"}}
}`)

func mustWorkflowSchema(raw string) map[string]any {
	var schema map[string]any
	if err := json.Unmarshal([]byte(raw), &schema); err != nil {
		panic(err)
	}
	return schema
}

// Norma validates required fields and types. The workflow contract also
// rejects unknown and duplicate keys before mapping model output to Go fields.
func decodeWorkflowContract(raw string, schema map[string]any, dst any) error {
	if len(raw) > 16384 || !utf8.ValidString(raw) {
		return db.ErrSEOWorkflowPlan
	}
	if err := actool.ValidateInput(schema, json.RawMessage(raw)); err != nil {
		return db.ErrSEOWorkflowPlan
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	if err := exactWorkflowKeys(dec, schema); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return db.ErrSEOWorkflowPlan
	}
	return json.Unmarshal([]byte(raw), dst)
}

func exactWorkflowKeys(dec *json.Decoder, schema map[string]any) error {
	next, err := dec.Token()
	if err != nil {
		return err
	}
	switch next {
	case json.Delim('{'):
		properties, _ := schema["properties"].(map[string]any)
		seen := map[string]bool{}
		for dec.More() {
			token, err := dec.Token()
			key, ok := token.(string)
			rule, known := properties[key].(map[string]any)
			if err != nil || !ok || !known || seen[key] {
				return db.ErrSEOWorkflowPlan
			}
			seen[key] = true
			if err := exactWorkflowKeys(dec, rule); err != nil {
				return err
			}
		}
	case json.Delim('['):
		rule, _ := schema["items"].(map[string]any)
		for dec.More() {
			if err := exactWorkflowKeys(dec, rule); err != nil {
				return err
			}
		}
	default:
		return nil
	}
	_, err = dec.Token()
	return err
}

type workflowMasterResult struct {
	Summary    string   `json:"summary"`
	Objectives []string `json:"objectives"`
	Roles      []string `json:"roles"`
	Gaps       []string `json:"gaps"`
}

type workflowObservation struct {
	Path     string   `json:"path"`
	Text     string   `json:"text"`
	Evidence []string `json:"evidence_ids"`
}

type workflowFindings struct {
	Summary         string                `json:"summary"`
	Observations    []workflowObservation `json:"observations"`
	Recommendations []string              `json:"recommendations"`
	Gaps            []string              `json:"gaps"`
	NeedsReplan     *bool                 `json:"needs_replan,omitempty"`
}

type workflowPrior struct {
	Key          string                `json:"key"`
	Role         string                `json:"role"`
	Paths        []string              `json:"paths,omitempty"`
	Summary      string                `json:"summary,omitempty"`
	Objectives   []string              `json:"objectives,omitempty"`
	Roles        []string              `json:"suggested_roles,omitempty"`
	Observations []workflowObservation `json:"observations,omitempty"`
	Gaps         []string              `json:"gaps,omitempty"`
	Artifact     *workflowObservation  `json:"specialist_result,omitempty"`
}

func workflowPriorResults(stages []db.SEOWorkflowStage, paths []string) (json.RawMessage, error) {
	var prior []workflowPrior
	for _, stage := range stages {
		if stage.Type == "plan" || stage.Type == db.SEOSearchStage || stage.Output == nil {
			continue
		}
		visible := slices.DeleteFunc(slices.Clone(stage.Definition.Paths), func(path string) bool {
			return !slices.Contains(paths, path)
		})
		if len(visible) == 0 {
			continue
		}
		row := workflowPrior{Key: stage.Key, Role: stage.Role, Paths: visible}
		if stage.Type == "master" {
			var result workflowMasterResult
			if err := json.Unmarshal(stage.Output.Result, &result); err != nil {
				return nil, err
			}
			row.Roles = result.Roles
			if len(visible) == len(stage.Definition.Paths) {
				row.Summary, row.Objectives, row.Gaps = result.Summary, result.Objectives, result.Gaps
			}
		} else {
			var result workflowSpecialistResult
			if err := json.Unmarshal(stage.Output.Result, &result); err != nil {
				return nil, err
			}
			if len(visible) == len(stage.Definition.Paths) {
				row.Summary = workflowSnippet(result.Summary, 140)
				for _, gap := range result.Gaps[:min(len(result.Gaps), 2)] {
					row.Gaps = append(row.Gaps, workflowSnippet(gap, 100))
				}
			}
			for _, observation := range result.Observations {
				if !slices.Contains(visible, observation.Path) {
					continue
				}
				observation.Text = workflowSnippet(observation.Text, 120)
				row.Observations = append(row.Observations, observation)
				if len(row.Observations) == 2 {
					break
				}
			}
			for _, artifact := range result.Artifacts {
				target := artifact.text("target_path")
				if slices.Contains(visible, artifact.Path) && (target == "" || slices.Contains(paths, target)) {
					row.Artifact = workflowArtifactExcerpt(artifact)
					break
				}
			}
		}
		prior = append(prior, row)
	}
	if len(prior) == 0 {
		return nil, nil
	}
	full, err := json.Marshal(prior)
	if err != nil || len(full) <= 4200 {
		return full, err
	}
	// Keep a short record for each dependency when the full excerpts are large.
	for i := range prior {
		row := &prior[i]
		row.Summary = workflowSnippet(row.Summary, 72)
		row.Gaps = nil
		row.Observations = row.Observations[:min(1, len(row.Observations))]
		if row.Artifact != nil {
			row.Observations = nil
		}
	}
	return json.Marshal(prior)
}

func workflowArtifactExcerpt(artifact workflowArtifact) *workflowObservation {
	for _, key := range []string{"query", "finding", "working_title", "suggestion", "anchor", "purpose", "review_note"} {
		if value := artifact.text(key); value != "" {
			if intent := artifact.text("intent"); intent != "" {
				value += " (" + intent + ")"
			}
			if target := artifact.text("target_path"); target != "" {
				value += " → " + target
			}
			return &workflowObservation{Path: artifact.Path, Text: workflowSnippet(value, 120), Evidence: artifact.Evidence[:min(2, len(artifact.Evidence))]}
		}
	}
	return nil
}

func workflowSnippet(value string, length int) string {
	runes := []rune(value)
	return string(runes[:min(length, len(runes))])
}

func validWorkflowText(text string, maxBytes int) bool {
	return strings.TrimSpace(text) != "" && len(text) <= maxBytes
}

func validWorkflowList(items []string, minItems, maxItems, maxBytes int) bool {
	if len(items) < minItems || len(items) > maxItems {
		return false
	}
	for _, item := range items {
		if !validWorkflowText(item, maxBytes) {
			return false
		}
	}
	return true
}

func parseWorkflowOutput(raw string, stage db.SEOClaimedWorkflowStage, input db.SEOWorkflowInput) (json.RawMessage, bool, error) {
	if db.IsSEOTemplateCandidateStage(stage.Type) {
		return parseTemplateCandidateOutput(raw, stage, input)
	}
	if db.IsSEOTopicStage(stage.Type) {
		return parseSEOTopicOutput(raw, stage, input)
	}
	if db.IsSEOEditorialContract(stage.Definition.ContractVersion) {
		return parseEditorialOutput(raw, stage, input)
	}
	switch stage.Type {
	case "master":
		var result workflowMasterResult
		if err := decodeWorkflowContract(raw, workflowMasterSchema, &result); err != nil ||
			!validWorkflowText(result.Summary, 960) || !validWorkflowList(result.Objectives, 1, 4, 200) ||
			!validWorkflowList(result.Gaps, 0, 4, 200) || len(result.Roles) < 1 || len(result.Roles) > len(input.Roles) {
			return nil, false, db.ErrSEOWorkflowPlan
		}
		seen := map[string]bool{}
		for _, role := range result.Roles {
			if seen[role] || !slices.Contains(input.Roles, role) {
				return nil, false, db.ErrSEOWorkflowPlan
			}
			seen[role] = true
		}
		body, err := json.Marshal(result)
		return body, false, err
	case "plan":
		var plan db.SEOWorkflowPlan
		var completed []db.SEOWorkflowStageSpec
		if err := decodeWorkflowContract(raw, workflowPlanSchema, &plan); err != nil {
			return nil, false, err
		}
		for _, spec := range plan.Stages {
			if !slices.Contains(input.Roles, spec.Role) {
				return nil, false, db.ErrSEOWorkflowPlan
			}
		}
		for _, previous := range stage.Previous {
			if previous.Type == "specialist" {
				completed = append(completed, previous.Definition)
			}
		}
		if err := db.ValidateSEOWorkflowPlan(plan, input.Scope, stage.Models, completed); err != nil {
			return nil, false, err
		}
		body, err := json.Marshal(plan)
		return body, false, err
	case "specialist":
		if stage.Definition.ContractVersion == db.SEOSpecialistContractVersion {
			return parseWorkflowSpecialist(raw, stage.Role, input)
		}
		return parseWorkflowFindings(raw, false, input)
	case "summary":
		return parseWorkflowFindings(raw, true, input)
	default:
		return nil, false, db.ErrSEOWorkflowPlan
	}
}

func parseWorkflowFindings(raw string, summary bool, input db.SEOWorkflowInput) (json.RawMessage, bool, error) {
	var result workflowFindings
	if err := decodeWorkflowContract(raw, workflowFindingSchema, &result); err != nil {
		return nil, false, err
	}
	if err := validateWorkflowFindings(result, summary, input); err != nil {
		return nil, false, err
	}
	if len(result.Observations) == 0 && len(result.Gaps) == 0 {
		return nil, false, errors.New("report must identify missing evidence when there are no observations")
	}
	body, err := json.Marshal(result)
	return body, summary && *result.NeedsReplan, err
}

func validateWorkflowFindings(result workflowFindings, summary bool, input db.SEOWorkflowInput) error {
	if !validWorkflowText(result.Summary, 1800) || !validWorkflowList(result.Recommendations, 0, 6, 280) ||
		!validWorkflowList(result.Gaps, 0, 6, 280) || len(result.Observations) > 6 || summary != (result.NeedsReplan != nil) {
		return db.ErrSEOWorkflowPlan
	}
	var prior []workflowPrior
	if len(input.Context) > 0 {
		if err := json.Unmarshal(input.Context, &prior); err != nil {
			return err
		}
	}
	approved := map[string]map[string]bool{}
	for _, tool := range input.Tools {
		if tool.ID == "" || tool.Status != "observed" {
			continue
		}
		approved[tool.ID] = map[string]bool{}
		for _, path := range tool.Paths {
			approved[tool.ID][path] = true
		}
	}
	for _, stage := range prior {
		observations := stage.Observations
		if stage.Artifact != nil {
			observations = append(observations, *stage.Artifact)
		}
		for _, item := range observations {
			for _, id := range item.Evidence {
				if approved[id] == nil {
					approved[id] = map[string]bool{}
				}
				approved[id][item.Path] = true
			}
		}
	}
	for _, observation := range result.Observations {
		if !slices.Contains(input.Scope.Paths, observation.Path) || !validWorkflowText(observation.Text, 320) ||
			len(observation.Evidence) < 1 || len(observation.Evidence) > 3 {
			return db.ErrSEOWorkflowPlan
		}
		for _, id := range observation.Evidence {
			if !approved[id][observation.Path] {
				return db.ErrSEOWorkflowPlan
			}
		}
	}
	return nil
}
