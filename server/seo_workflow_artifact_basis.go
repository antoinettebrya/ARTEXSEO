package server

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/Autumn-27/artex/db"
)

type workflowEvidenceRow map[string]json.RawMessage

func (row workflowEvidenceRow) text(key string) string {
	var value string
	_ = json.Unmarshal(row[key], &value)
	return value
}

func (row workflowEvidenceRow) has(key string) bool {
	return len(row[key]) > 0 && string(row[key]) != "null"
}

func (row workflowEvidenceRow) matches(origin, path string) bool {
	if row.text("path") == path || row.text("page") == origin+path {
		return true
	}
	var pages []string
	return json.Unmarshal(row["pages"], &pages) == nil && slices.Contains(pages, origin+path)
}

func workflowEvidenceRows(tool string, raw json.RawMessage) []workflowEvidenceRow {
	var rows []workflowEvidenceRow
	if tool == seoReadMCP {
		var summary struct {
			Pages []workflowEvidenceRow `json:"pages"`
		}
		if json.Unmarshal(raw, &summary) == nil {
			return summary.Pages
		}
	} else if json.Unmarshal(raw, &rows) == nil {
		return rows
	}
	return nil
}

type workflowArtifactRecord struct {
	id, tool, origin string
	row              workflowEvidenceRow
}

func (r workflowArtifactRecord) ref(path string, fields ...string) workflowArtifactRef {
	facts := make(map[string]json.RawMessage, len(fields)+3)
	for _, field := range append(fields, "version_id", "captured_at", "observed_at") {
		if r.row.has(field) {
			facts[field] = r.row[field]
		}
	}
	return workflowArtifactRef{Tool: r.tool, Evidence: r.id, Path: path, Facts: facts}
}

type workflowArtifactSource struct {
	paths   []string
	records []workflowArtifactRecord
}

func workflowArtifactRecords(input db.SEOWorkflowInput) map[string]workflowArtifactSource {
	sources := map[string]workflowArtifactSource{}
	for _, tool := range input.Tools {
		if tool.Status != "observed" || tool.ID == "" || len(tool.Paths) == 0 {
			continue
		}
		source := workflowArtifactSource{paths: tool.Paths}
		for _, row := range workflowEvidenceRows(tool.Name, tool.Data) {
			source.records = append(source.records, workflowArtifactRecord{id: tool.ID, tool: tool.Name, origin: input.Scope.Origin, row: row})
		}
		sources[tool.ID] = source
	}
	return sources
}

func specialistArtifactBasis(role string, artifact workflowArtifact, records []workflowArtifactRecord, paths []string) []workflowArtifactRef {
	switch role {
	case db.SEOKeywordRole:
		return keywordArtifactBasis(artifact, records)
	case db.SEOInternalLinkRole:
		return linkArtifactBasis(artifact, records, paths)
	}
	for _, record := range records {
		if !record.row.matches(record.origin, artifact.Path) {
			continue
		}
		var fields []string
		switch role {
		case db.SEOResearchRole:
			fields = researchArtifactFields(artifact.text("focus"), record)
		case db.SEOTechnicalRole:
			fields = technicalArtifactFields(artifact.text("check"), record)
		case db.SEOContentRole:
			if record.tool == seoReadEditorial && record.row.text("version_id") != "" {
				fields = []string{"content_status", "title", "h1"}
			}
		case db.SEOOnPageRole:
			field, suggestion := artifact.text("field"), artifact.text("suggestion")
			if record.tool == seoReadEditorial && record.row.text("version_id") != "" && record.row.has(field) &&
				!strings.ContainsAny(suggestion, "<>") && strings.TrimSpace(suggestion) != strings.TrimSpace(record.row.text(field)) {
				fields = []string{field}
			}
		case db.SEOImageRole:
			alt := artifact.text("alt_text")
			if record.tool == seoReadEditorial && record.row.text("version_id") != "" && !strings.ContainsAny(alt, "<>") &&
				(artifact.text("usage") == "decorative" && alt == "" || artifact.text("usage") == "informative" && strings.TrimSpace(alt) != "") {
				fields = []string{"image_count", "image_capture_status"}
			}
		case db.SEOWordPressRole:
			if record.tool == seoReadWordPress && record.row.has("connection_revision") && record.row.text("profile_hash") != "" &&
				(artifact.text("review_focus") != "recorded_version" || record.row.text("remote_version") != "") {
				fields = []string{"connection_revision", "profile_hash", "verified_at", "revisions",
					"mapping_status", "object_type", "object_id", "remote_version", "remote_revision_id"}
			}
		}
		if len(fields) != 0 {
			return []workflowArtifactRef{record.ref(artifact.Path, fields...)}
		}
	}
	return nil
}

func researchArtifactFields(focus string, record workflowArtifactRecord) []string {
	switch {
	case focus == "page" && record.tool == seoReadPages && record.row.text("version_id") != "":
		return []string{"http_status", "title", "canonical_state"}
	case focus == "visibility" && record.tool == seoReadGSC && record.row.text("version_id") != "":
		return []string{"query", "start_date", "end_date", "clicks", "impressions", "position"}
	case focus == "serp" && record.tool == seoReadSERP && record.row.text("version_id") != "" && record.row.has("result_types"):
		return []string{"query", "language", "device", "result_types"}
	}
	return nil
}

func keywordArtifactBasis(artifact workflowArtifact, records []workflowArtifactRecord) []workflowArtifactRef {
	query := strings.TrimSpace(artifact.text("query"))
	var refs []workflowArtifactRef
	seen := map[string]bool{}
	for _, record := range records {
		if seen[record.tool] || record.row.text("version_id") == "" || !record.row.matches(record.origin, artifact.Path) {
			continue
		}
		switch {
		case record.tool == seoReadGSC && strings.EqualFold(query, strings.TrimSpace(record.row.text("query"))):
			refs = append(refs, record.ref(artifact.Path, "query", "clicks", "impressions", "position", "start_date", "end_date"))
		case record.tool == seoReadMarket && strings.EqualFold(query, strings.TrimSpace(record.row.text("keyword"))):
			refs = append(refs, record.ref(artifact.Path, "keyword", "search_volume"))
		default:
			continue
		}
		seen[record.tool] = true
	}
	return refs
}

func technicalArtifactFields(check string, record workflowArtifactRecord) []string {
	field := "http_status"
	if check == "http_status" && record.tool == seoReadMCP {
		field = "status_code"
	} else if record.tool != seoReadPages || record.row.text("version_id") == "" {
		return nil
	}
	switch check {
	case "http_status":
		var status int
		if json.Unmarshal(record.row[field], &status) == nil && status >= 100 && status <= 599 {
			return []string{field}
		}
	case "canonical":
		if record.row.has("canonical_state") {
			return []string{"canonical_state"}
		}
	case "robots":
		if record.row.has("robots") || record.row.has("robots_header") {
			return []string{"robots", "robots_header"}
		}
	case "structured_data":
		if record.row.has("jsonld_count") {
			return []string{"jsonld_count", "jsonld_invalid"}
		}
	}
	return nil
}

func linkArtifactBasis(artifact workflowArtifact, records []workflowArtifactRecord, paths []string) []workflowArtifactRef {
	target := artifact.text("target_path")
	if target == artifact.Path || !slices.Contains(paths, target) || strings.ContainsAny(artifact.text("anchor"), "<>") {
		return nil
	}
	var source, destination workflowArtifactRef
	for _, record := range records {
		if record.tool != seoReadLinks || record.row.text("version_id") == "" {
			continue
		}
		switch record.row.text("path") {
		case artifact.Path:
			var linked []string
			if json.Unmarshal(record.row["outgoing_paths"], &linked) != nil || linked == nil || slices.Contains(linked, target) {
				return nil
			}
			source = record.ref(artifact.Path)
		case target:
			destination = record.ref(target)
		}
	}
	if source.Evidence == "" || destination.Evidence == "" {
		return nil
	}
	return []workflowArtifactRef{source, destination}
}
