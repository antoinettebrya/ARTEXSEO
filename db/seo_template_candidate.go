package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/Autumn-27/artex/internal/wordpress"
	"github.com/Autumn-27/artex/internal/wordpress/themeartifact"
)

const (
	SEOTemplateImplementationStage = "template_implementation"
	SEOTemplateCodeReviewStage     = "template_code_review"
	SEOTemplateCandidateContract   = 8
)

var seoClassicThemeSlug = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`)

type SEOTemplateImplementationSettings struct {
	Theme                string   `json:"stylesheet"`
	Routes               []string `json:"routes"`
	Files                []string `json:"files"`
	MaxRepairs           int      `json:"max_repairs"`
	AutoPublish          bool     `json:"auto_publish,omitempty"`
	MaxImpactRoutes      int      `json:"max_impact_routes,omitempty"`
	BatchWindowMinutes   int      `json:"batch_window_minutes,omitempty"`
	BlockID              string   `json:"block_id,omitempty"`
	ElementorID          int64    `json:"elementor_object_id,omitempty"`
	ElementorAttachments []int64  `json:"elementor_attachment_ids,omitempty"`
}

type SEOTemplateSourceFile struct {
	Path string `json:"path"`
	Hash string `json:"sha256"`
	Text string `json:"text"`
}

// This is the trusted source worker's snapshot. The DB rechecks its file
// hashes against the latest signed WordPress source ledger before admission.
type SEOTemplateImplementationRequest struct {
	Preview            bool                           `json:"isolated_preview_enabled,omitempty"`
	Workers            []themeartifact.RemoteScope    `json:"remote_workers,omitempty"`
	Site               string                         `json:"site_id"`
	Goal               string                         `json:"goal"`
	Connection         string                         `json:"connection_id"`
	ConnectionRevision int                            `json:"connection_revision"`
	PolicyRevision     int                            `json:"policy_revision"`
	SourceManifest     []themeartifact.File           `json:"source_manifest"`
	Files              []SEOTemplateSourceFile        `json:"files"`
	Evidence           map[string]string              `json:"evidence_versions"`
	Block              *wordpress.BlockTemplateSource `json:"native_block,omitempty"`
	Elementor          *wordpress.ElementorDocument   `json:"native_elementor,omitempty"`
	Impact             *SEOTemplateImpactManifest     `json:"impact,omitempty"`
	DirectoryBasis     string                         `json:"directory_basis_hash,omitempty"`
	BatchContract      string                         `json:"batch_contract,omitempty"`
}

type SEOTemplateImplementationRun struct {
	SEOTemplateImplementationRequest
	Policy     SEOTemplateImplementationSettings `json:"implementation_policy"`
	SourceHash string                            `json:"source_manifest_sha256"`
	Native     []SEOTemplateResolvedRoute        `json:"resolved_routes"`
}

type SEOTemplateResolvedRoute struct {
	Route        string `json:"route"`
	Context      string `json:"context"`
	Evidence     string `json:"evidence_version"`
	Source       string `json:"template_file"`
	TemplateHash string `json:"template_sha256"`
}

type SEOTemplateProposedChange struct {
	Path   string `json:"path"`
	Before string `json:"source_sha256"`
	Text   string `json:"text"`
}

type SEOTemplateCandidate struct {
	Revision       int                    `json:"revision"`
	Hash           string                 `json:"candidate_sha256"`
	TargetHash     string                 `json:"target_manifest_sha256"`
	Changes        []themeartifact.Change `json:"changes,omitempty"`
	Writer         SEOProfileRef          `json:"writer_profile"`
	ImpactManifest string                 `json:"impact_manifest_sha256,omitempty"`
}

type SEOTemplateCodeReview struct {
	Candidate string   `json:"candidate_sha256"`
	Verdict   string   `json:"verdict"`
	Findings  []string `json:"findings"`
}

type SEOTemplateCandidateInput struct {
	Run            SEOTemplateImplementationRun `json:"run"`
	Candidate      *SEOTemplateCandidate        `json:"prior_candidate,omitempty"`
	CandidateFiles []SEOTemplateProposedChange  `json:"candidate_files,omitempty"`
	Review         *SEOTemplateCodeReview       `json:"prior_review,omitempty"`
	ImpactSummary  *SEOTemplateModelImpact      `json:"impact_summary,omitempty"`
}

func IsSEOTemplateCandidateStage(kind string) bool {
	return kind == SEOTemplateImplementationStage || kind == SEOTemplateCodeReviewStage
}

func (s SEOTemplateImplementationSettings) valid(discoveryRoutes []string) bool {
	return s.MaxImpactRoutes == 0 && s.BatchWindowMinutes == 0 && s.validWithLimit(discoveryRoutes, seoMaxTaskPaths)
}

func (s SEOTemplateImplementationSettings) validWithLimit(discoveryRoutes []string, routeLimit int) bool {
	if !seoClassicThemeSlug.MatchString(s.Theme) ||
		len(s.Files) == 0 || len(s.Files) > 4 || !validSEOPathList(s.Routes, routeLimit) || len(s.Routes) == 0 ||
		s.MaxRepairs < 0 || s.MaxRepairs > 2 {
		return false
	}
	if s.ElementorID < 0 || s.ElementorID > 0 && (s.BlockID != "" || len(s.Routes) != 1 ||
		!slices.Equal(s.Files, []string{"document.json"}) || len(s.ElementorAttachments) > 24) {
		return false
	}
	for i, id := range s.ElementorAttachments {
		if id < 1 || slices.Contains(s.ElementorAttachments[:i], id) {
			return false
		}
	}
	if s.BlockID != "" && (len(s.BlockID) > 160 || !strings.HasPrefix(s.BlockID, s.Theme+"//") ||
		!slices.Equal(s.Files, []string{"template.html"})) {
		return false
	}
	for _, route := range s.Routes {
		if !slices.Contains(discoveryRoutes, route) {
			return false
		}
	}
	proof := make([]themeartifact.File, 0, len(s.Files))
	for _, path := range s.Files {
		if !strings.HasSuffix(path, ".php") && !strings.HasSuffix(path, ".css") && (s.BlockID == "" || path != "template.html") && (s.ElementorID == 0 || path != "document.json") {
			return false
		}
		proof = append(proof, themeartifact.File{Path: path, Hash: themeartifact.Digest(nil)})
	}
	_, err := themeartifact.Manifest(proof)
	return err == nil
}

func (d *DB) CreateSEOTemplateImplementation(ctx context.Context, request SEOTemplateImplementationRequest, key string) (string, *Task, error) {
	paths := make([]string, 0, len(request.Evidence))
	for path := range request.Evidence {
		paths = append(paths, path)
	}
	slices.Sort(paths)
	if request.BatchContract != "" && len(paths) > seoMaxTaskPaths {
		// Generic workflow paths are the model projection. The immutable
		// implementation run holds all routes for preview and authorization.
		paths = paths[:seoMaxTaskPaths]
	}
	task := SEOTaskRequest{SiteID: request.Site, Kind: SEOWorkflowKind, Goal: request.Goal, Paths: paths}
	return d.createSEOSharedTask(ctx, task, key, "", "", nil, nil, nil, nil, nil, nil, &request)
}

func prepareSEOTemplateImplementation(ctx context.Context, tx *sql.Tx, req SEOTemplateImplementationRequest) (*SEOTemplateImplementationRun, error) {
	p, err := readSEOTemplatePolicy(ctx, tx, req.Site)
	if err != nil {
		return nil, err
	}
	if p == nil || p.Revision != req.PolicyRevision || !wordpress.ValidID(req.Connection) {
		return nil, ErrSEOReleaseAuthority
	}
	if err := requireSEOTemplatePolicyOwner(ctx, tx, p); err != nil {
		return nil, err
	}
	if req.BatchContract != req.expectedBatchContract() {
		return nil, ErrSEOReleaseAuthority
	}
	if err := requireSEOTemplateWorkerScope(ctx, tx, req); err != nil {
		return nil, err
	}
	implementation := p.Settings.Implementation
	if p.Settings.Directory != nil {
		projected, err := scopedSEOTemplateDirectoryImplementation(ctx, tx, p, req)
		if err != nil {
			return nil, err
		}
		implementation = &projected
	} else if implementation == nil || !implementation.valid(p.Settings.Paths) || req.Impact != nil || req.DirectoryBasis != "" {
		return nil, ErrSEOReleaseAuthority
	}
	if len(req.Evidence) != len(implementation.Routes) || len(req.Files) != len(implementation.Files) {
		return nil, ErrSEOReleaseAuthority
	}
	sourceHash, err := themeartifact.Manifest(req.SourceManifest)
	if err != nil {
		return nil, ErrSEOTaskInput
	}
	native := implementation.BlockID != ""
	if native != (req.Block != nil) || native && (req.Block.Contract != wordpress.BlockTemplateSourceContract || req.Block.BlockID != implementation.BlockID ||
		req.Block.Theme != implementation.Theme || !wordpress.ValidHash(req.Block.Version) ||
		!wordpress.ValidHash(req.Block.EffectiveHash) || wordpress.Hash([]byte(req.Block.Value)) != req.Block.RawHash) {
		return nil, ErrSEOReleaseAuthority
	}
	elementor := implementation.ElementorID > 0
	if elementor != (req.Elementor != nil) || elementor && req.Elementor.ObjectID != implementation.ElementorID {
		return nil, ErrSEOReleaseAuthority
	}
	available := map[string]bool{}
	var impacts []string
	var resolved []SEOTemplateResolvedRoute
	var nativeKind string
	if req.Impact != nil {
		nativeKind = req.Impact.Kind
	}
	evidenceIDs := make([]string, 0, len(implementation.Routes))
	for _, path := range implementation.Routes {
		id := req.Evidence[path]
		if !wordpress.ValidID(id) {
			return nil, ErrSEOTaskInput
		}
		evidenceIDs = append(evidenceIDs, id)
	}
	// Resolve the exact frozen route/evidence pairs in one bounded query.
	// Directory revalidation runs at each leased batch.
	rows, err := tx.QueryContext(ctx, `SELECT frozen.route,frozen.id,v.record
FROM unnest($2::text[],$3::text[]) WITH ORDINALITY frozen(route,id,position)
JOIN seo.template_source_versions v ON (v.site_id,v.id,v.route,v.connection_id,v.connection_revision,v.policy_revision)=
 ($1,frozen.id::uuid,frozen.route,$4,$5,$6)
JOIN seo.template_route_states r ON (r.site_id,r.latest_confirmed_version,r.latest_version)=(v.site_id,v.id,v.id)
JOIN seo.cms_connections c ON (c.site_id,c.id,c.revision)=(v.site_id,v.connection_id,v.connection_revision)
WHERE c.is_current AND c.status='verified' AND c.bridge_v2
AND v.observed_at>=statement_timestamp()-make_interval(hours=>$7)
ORDER BY frozen.position`, req.Site, implementation.Routes, evidenceIDs, req.Connection, req.ConnectionRevision, req.PolicyRevision, p.Settings.IntervalHours)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var path, id string
		var raw []byte
		if err := rows.Scan(&path, &id, &raw); err != nil {
			return nil, err
		}
		var observation SEOTemplateObservation
		if json.Unmarshal(raw, &observation) != nil || observation.Evidence == nil || observation.Evidence.Theme != implementation.Theme ||
			!elementor && observation.Evidence.Builder != nil {
			return nil, ErrSEOReleaseAuthority
		}
		if elementor {
			builder := observation.Evidence.Builder
			file := req.Files[0]
			origin := strings.TrimSuffix(observation.Evidence.URL, (&url.URL{Path: path}).EscapedPath())
			if builder == nil || builder.Type != "elementor" || builder.Version != req.Elementor.Engine ||
				observation.Evidence.ObjectID != req.Elementor.ObjectID || observation.Evidence.ObjectType != req.Elementor.ObjectType ||
				observation.Evidence.URL != req.Elementor.URL || file.Path != "document.json" || len(file.Text) > 18000 ||
				!req.Elementor.MatchesSourceSnapshot(origin, []byte(file.Text)) {
				return nil, ErrSEOReleaseAuthority
			}
			available["document.json\n"+wordpress.Hash([]byte(file.Text))] = true
			resolved = append(resolved, SEOTemplateResolvedRoute{Route: path, Context: observation.Evidence.Context, Evidence: id,
				Source: fmt.Sprintf("elementor:%d", req.Elementor.ObjectID), TemplateHash: req.Elementor.SourceHash})
			continue
		}
		if native {
			source, ok := FindSEOTemplateBlock(*observation.Evidence, implementation.BlockID, nativeKind)
			if !ok || source.Revision != req.Block.Version || source.Hash != req.Block.RawHash ||
				source.EffectiveHash != req.Block.EffectiveHash || source.PostID != req.Block.PostID || source.Kind != req.Block.Kind ||
				source.Origin != req.Block.Origin || observation.Evidence.ThemeVersion != req.Block.ThemeVersion {
				return nil, ErrSEOReleaseAuthority
			}
			available["template.html\n"+source.Hash] = true
			resolved = append(resolved, SEOTemplateResolvedRoute{Route: path, Context: observation.Evidence.Context, Evidence: id,
				Source: source.BlockID, TemplateHash: source.Hash})
			impacts = append(impacts, source.ID)
			continue
		}
		if observation.Evidence.Source.Adapter != "classic_theme" || observation.Evidence.ParentTheme != observation.Evidence.Theme {
			return nil, ErrSEOReleaseAuthority
		}
		resolved = append(resolved, SEOTemplateResolvedRoute{Route: path, Context: observation.Evidence.Context, Evidence: id,
			Source: observation.Evidence.Source.RelativePath, TemplateHash: observation.Evidence.Source.Hash})
		for _, source := range append([]wordpress.TemplateSource{observation.Evidence.Source}, observation.Evidence.Parts...) {
			if source.Adapter == "classic_theme" && slices.Contains(implementation.Files, source.RelativePath) && source.Theme == implementation.Theme {
				available[source.RelativePath+"\n"+source.Hash] = true
				impacts = append(impacts, source.ID)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(resolved) != len(implementation.Routes) {
		return nil, ErrSEOReleaseAuthority
	}
	if req.Impact == nil {
		var outside bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM seo.template_source_impacts i
JOIN seo.template_route_states r ON (r.site_id,r.latest_version)=(i.site_id,i.version_id)
WHERE i.site_id=$1 AND r.connection_id=$2 AND r.connection_revision=$3
AND i.source_id=ANY($4::text[]) AND NOT(i.route=ANY($5::text[])))`,
			req.Site, req.Connection, req.ConnectionRevision, impacts, implementation.Routes).Scan(&outside)
		if err != nil {
			return nil, err
		}
		if outside {
			return nil, ErrSEOReleaseAuthority
		}
	}
	size := 0
	for i, file := range req.Files {
		size += len(file.Text)
		if size > 18000 || file.Text == "" || !utf8.ValidString(file.Text) || strings.ContainsRune(file.Text, 0) ||
			i > 0 && file.Path <= req.Files[i-1].Path || !available[file.Path+"\n"+file.Hash] ||
			file.Hash != themeartifact.Digest([]byte(file.Text)) ||
			!slices.Contains(req.SourceManifest, themeartifact.File{Path: file.Path, Hash: file.Hash}) {
			return nil, ErrSEOTaskInput
		}
	}
	return &SEOTemplateImplementationRun{SEOTemplateImplementationRequest: req, Policy: *implementation,
		SourceHash: sourceHash, Native: resolved}, nil
}

func FindSEOTemplateBlock(evidence wordpress.TemplateEvidence, blockID string, kind ...string) (wordpress.TemplateSource, bool) {
	for _, source := range append([]wordpress.TemplateSource{evidence.Source}, evidence.Parts...) {
		if source.BlockID == blockID && source.Adapter == "block_theme" &&
			(source.Kind == "wp_template" || source.Kind == "wp_template_part") &&
			(len(kind) == 0 || kind[0] == "" || source.Kind == kind[0]) {
			return source, true
		}
	}
	return wordpress.TemplateSource{}, false
}

func freezeSEOTemplateModels(ctx context.Context, tx *sql.Tx, retry LLMRetryPolicy, visual bool, batches int) (map[string]SEOModelSnapshot, error) {
	models, used := map[string]SEOModelSnapshot{}, map[string]string{}
	budget := SEOModelBudget{TaskTokens: 180000, StageTokens: 30000, MaxOutputTokens: 7000, TimeoutSeconds: 120}
	// Reserve at most the existing per-call allowance per admitted browser
	// batch, plus the historic writer/code-review allowance.
	if visual && batches > 9 {
		budget.TaskTokens = 60000 + int32(batches)*budget.StageTokens
	}
	roles := []string{SEOContentRole, SEOReviewerRole}
	if visual {
		roles = append(roles, SEOVisualQARole)
	}
	for _, role := range roles {
		if err := lockSEOWorkflowRole(ctx, tx, role); err != nil {
			return nil, err
		}
		model, err := freezeSEOModelBinding(ctx, tx, role, budget, retry)
		if err != nil {
			return nil, err
		}
		if role == SEOVisualQARole {
			model.Candidates = slices.DeleteFunc(model.Candidates, func(ref SEOModelCandidate) bool { return !ref.VisionInput })
			if len(model.Candidates) == 0 {
				return nil, ErrSEOModelUnavailable
			}
		}
		for _, ref := range model.Candidates {
			name := strings.ToLower(strings.TrimSpace(ref.Model))
			if idx := strings.LastIndexByte(name, '/'); idx >= 0 {
				name = name[idx+1:]
			}
			for _, key := range []string{name, fmt.Sprintf("profile:%d", ref.ProfileID)} {
				if key == "" || used[key] != "" && used[key] != role {
					return nil, ErrSEOModelIndependence
				}
				used[key] = role
			}
		}
		models[role] = model
	}
	return models, nil
}

func insertSEOTemplateCandidateStage(ctx context.Context, tx *sql.Tx, w lockedSEOWorkflow, kind string, revision int,
	paths, deps []string, intent int64, model SEOModelSnapshot) error {
	if deps == nil {
		deps = []string{}
	}
	purpose := "为已核验主题源提出限定文件改动"
	if kind == SEOTemplateCodeReviewStage {
		purpose = "独立检查限定主题文件候选及其影响"
	}
	spec := SEOWorkflowStageSpec{Key: fmt.Sprintf("%s-%d", kind, revision), Role: model.Role,
		Purpose: purpose, Paths: paths, DependsOn: deps, Priority: 10, TokenBudget: int(model.Budget.StageTokens),
		ContractVersion: SEOTemplateCandidateContract, ProposalRevision: revision}
	return insertSEOWorkflowStage(ctx, tx, w.site, w.task, w.shared, w.exploration, intent, kind, w.generation, 1, spec, model)
}

func readSEOTemplateImplementationRun(ctx context.Context, q seoReadRow, site, task string) (*SEOTemplateImplementationRun, error) {
	var raw []byte
	if err := q.QueryRowContext(ctx, `SELECT record FROM seo.template_implementation_runs WHERE (site_id,task_id)=($1,$2)`, site, task).Scan(&raw); err != nil {
		return nil, err
	}
	var run SEOTemplateImplementationRun
	return &run, json.Unmarshal(raw, &run)
}

func (d *DB) BuildSEOTemplateCandidateInput(ctx context.Context, stage SEOClaimedWorkflowStage) (*SEOTemplateCandidateInput, error) {
	run, err := readSEOTemplateImplementationRun(ctx, d, stage.SiteID, stage.TaskID)
	if err != nil {
		return nil, err
	}
	input := &SEOTemplateCandidateInput{Run: *run}
	input.Run.Workers = nil
	if run.Elementor != nil {
		header := *run.Elementor
		header.Slots = nil
		input.Run.Elementor = &header
	}
	if run.Block != nil {
		reference := *run.Block
		reference.Value = ""
		input.Run.Block = &reference
	}
	input.Run.SourceManifest = nil
	if run.UsesBatchedEvidence() {
		input.ImpactSummary = &SEOTemplateModelImpact{Digest: run.Impact.Digest,
			RouteCount: len(run.Impact.Routes), DirectoryVersion: run.Impact.DirectoryVersion}
		input.Run.Impact = nil
		input.Run.Policy.Routes = run.workflowPaths()
		input.Run.Native = run.Native[:min(len(run.Native), seoMaxTaskPaths)]
		input.Run.Evidence = make(map[string]string, seoMaxTaskPaths)
		for _, path := range input.Run.Policy.Routes {
			input.Run.Evidence[path] = run.Evidence[path]
		}
	}
	revision := stage.Definition.ProposalRevision
	if stage.Type == SEOTemplateCodeReviewStage || revision > 1 {
		var raw []byte
		if stage.Type == SEOTemplateImplementationStage {
			revision--
			err := d.QueryRowContext(ctx, `SELECT record->'review' FROM seo.template_code_reviews
WHERE (site_id,task_id,revision)=($1,$2,$3) AND verdict='repair'`, stage.SiteID, stage.TaskID, revision).Scan(&raw)
			if errors.Is(err, sql.ErrNoRows) {
				err = d.QueryRowContext(ctx, `SELECT jsonb_build_object('candidate_sha256',c.candidate_sha256,'verdict','repair',
 'findings',COALESCE((SELECT jsonb_agg(left(concat_ws(' ',failure->>'route',failure->>'check',failure->>'detail'),650))
 FROM jsonb_array_elements(COALESCE(s.output_snapshot#>'{result,failures}','[]')) failure),
 jsonb_build_array(s.output_snapshot->>'error')))
FROM seo.template_candidates c JOIN seo.task_stages s ON (s.site_id,s.seo_task_id)=(c.site_id,c.task_id)
WHERE (c.site_id,c.task_id,c.revision)=($1,$2,$3) AND s.stage_key IN ('template_preview-'||$3::integer::text,
'template_visual_qa-'||$3::integer::text) AND s.state='failed' ORDER BY s.completed_at DESC LIMIT 1`, stage.SiteID, stage.TaskID, revision).Scan(&raw)
			}
			if err != nil {
				return nil, err
			}
			if err := json.Unmarshal(raw, &input.Review); err != nil {
				return nil, err
			}
		}
		if err := d.QueryRowContext(ctx, `SELECT record FROM seo.template_candidates WHERE (site_id,task_id,revision)=($1,$2,$3)`,
			stage.SiteID, stage.TaskID, revision).Scan(&raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &input.Candidate); err != nil {
			return nil, err
		}
		for _, change := range input.Candidate.Changes {
			input.CandidateFiles = append(input.CandidateFiles, SEOTemplateProposedChange{
				Path: change.Path, Before: change.Before, Text: string(change.Data),
			})
		}
		input.Candidate.Changes = nil
	}
	return input, nil
}

func sealSEOTemplateCandidate(ctx context.Context, tx *sql.Tx, w lockedSEOWorkflow, stage SEOWorkflowStage, raw json.RawMessage) (json.RawMessage, error) {
	run, err := readSEOTemplateImplementationRun(ctx, tx, w.site, w.task)
	if err != nil {
		return nil, err
	}
	if _, err := prepareSEOTemplateImplementation(ctx, tx, run.SEOTemplateImplementationRequest); err != nil {
		return nil, err
	}
	revision := stage.Definition.ProposalRevision
	if stage.Type == SEOTemplateImplementationStage {
		var draft struct {
			Changes []SEOTemplateProposedChange `json:"changes"`
		}
		if json.Unmarshal(raw, &draft) != nil || draft.Changes == nil {
			return nil, ErrSEOTaskInput
		}
		if len(draft.Changes) == 0 {
			return json.RawMessage(`{"unchanged":true}`), nil
		}
		candidate, err := compileSEOTemplateCandidate(*run, draft.Changes, revision, stage.Dispatch.SEOProfileRef)
		if err != nil {
			return nil, err
		}
		record, err := json.Marshal(candidate)
		if err != nil {
			return nil, err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO seo.template_candidates(site_id,task_id,revision,candidate_sha256,record)
VALUES($1,$2,$3,$4,$5)`, w.site, w.task, revision, candidate.Hash, record)
		if err != nil {
			return nil, err
		}
		return json.Marshal(struct {
			SEOTemplateCandidate
			Diff []seoTemplateDiff `json:"template_diff"`
		}{candidate, seoTemplateDiffs(run.Files, candidate.Changes)})
	}

	var review SEOTemplateCodeReview
	if json.Unmarshal(raw, &review) != nil || !validSEOTemplateReview(review) {
		return nil, ErrSEOTaskInput
	}
	var candidateHash, author []byte
	err = tx.QueryRowContext(ctx, `SELECT candidate_sha256,record->'writer_profile' FROM seo.template_candidates
WHERE (site_id,task_id,revision)=($1,$2,$3)`, w.site, w.task, revision).Scan(&candidateHash, &author)
	if err != nil {
		return nil, err
	}
	var writer SEOProfileRef
	if review.Candidate != string(candidateHash) || json.Unmarshal(author, &writer) != nil || writer.ProfileID == stage.Dispatch.ProfileID {
		return nil, ErrSEOModelIndependence
	}
	record, err := json.Marshal(struct {
		Review   SEOTemplateCodeReview `json:"review"`
		Reviewer SEOProfileRef         `json:"reviewer_profile"`
	}{review, stage.Dispatch.SEOProfileRef})
	if err != nil {
		return nil, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO seo.template_code_reviews(site_id,task_id,revision,verdict,record)
VALUES($1,$2,$3,$4,$5)`, w.site, w.task, revision, review.Verdict, record)
	return record, err
}

type seoTemplateDiff struct {
	Path      string   `json:"path"`
	FirstLine int      `json:"first_line"`
	Before    []string `json:"before"`
	After     []string `json:"after"`
	Truncated bool     `json:"truncated,omitempty"`
}

func seoTemplateDiffs(original []SEOTemplateSourceFile, changes []themeartifact.Change) []seoTemplateDiff {
	var result []seoTemplateDiff
	for _, change := range changes {
		i := slices.IndexFunc(original, func(file SEOTemplateSourceFile) bool { return file.Path == change.Path })
		if i < 0 {
			continue
		}
		old, updated := strings.Split(original[i].Text, "\n"), strings.Split(string(change.Data), "\n")
		start := 0
		for start < min(len(old), len(updated)) && old[start] == updated[start] {
			start++
		}
		left, right := len(old), len(updated)
		for left > start && right > start && old[left-1] == updated[right-1] {
			left--
			right--
		}
		previous, beforeCut := boundedSEOTemplateDiffLines(old[start:left])
		next, afterCut := boundedSEOTemplateDiffLines(updated[start:right])
		result = append(result, seoTemplateDiff{change.Path, start + 1, previous, next, beforeCut || afterCut})
	}
	return result
}

func boundedSEOTemplateDiffLines(lines []string) ([]string, bool) {
	out := make([]string, 0, min(len(lines), 36))
	truncated := len(lines) > 36
	for _, line := range lines[:min(len(lines), 36)] {
		runes := []rune(line)
		truncated = truncated || len(runes) > 140
		out = append(out, string(runes[:min(len(runes), 140)]))
	}
	return out, truncated
}

func compileSEOTemplateCandidate(run SEOTemplateImplementationRun, changes []SEOTemplateProposedChange, revision int,
	writer SEOProfileRef) (SEOTemplateCandidate, error) {
	out := SEOTemplateCandidate{Revision: revision, Writer: writer}
	if run.Impact != nil {
		out.ImpactManifest = run.Impact.Digest
	}
	if len(changes) == 0 || len(changes) > len(run.Files) {
		return out, ErrSEOTaskInput
	}
	target := slices.Clone(run.SourceManifest)
	size := 0
	for i, change := range changes {
		size += len(change.Text)
		idx := slices.IndexFunc(run.Files, func(file SEOTemplateSourceFile) bool { return file.Path == change.Path })
		digest := themeartifact.Digest([]byte(change.Text))
		if size > 15000 || change.Text == "" || !utf8.ValidString(change.Text) || strings.ContainsRune(change.Text, 0) ||
			i > 0 && change.Path <= changes[i-1].Path || idx < 0 ||
			change.Before != run.Files[idx].Hash || change.Before == digest {
			return out, ErrSEOTaskInput
		}
		entry := slices.Index(target, themeartifact.File{Path: change.Path, Hash: change.Before})
		if entry < 0 {
			return out, ErrSEOTaskInput
		}
		target[entry].Hash = digest
		out.Changes = append(out.Changes, themeartifact.Change{Path: change.Path, Before: change.Before, After: digest, Data: []byte(change.Text)})
	}
	hash, err := themeartifact.Manifest(target)
	if err != nil {
		return out, err
	}
	out.TargetHash = hash
	wire, err := json.Marshal(struct {
		Source string               `json:"source_sha256"`
		Result SEOTemplateCandidate `json:"candidate"`
	}{run.SourceHash, out})
	out.Hash = seoDigest(wire)
	return out, err
}

func validSEOTemplateReview(review SEOTemplateCodeReview) bool {
	return wordpress.ValidHash(review.Candidate) && slices.Contains([]string{"passed", "repair", "blocked"}, review.Verdict) &&
		len(review.Findings) <= 8 && review.Findings != nil && (review.Verdict == "passed") == (len(review.Findings) == 0) &&
		!slices.ContainsFunc(review.Findings, func(finding string) bool {
			return strings.TrimSpace(finding) == "" || len(finding) > 650 || strings.ContainsRune(finding, 0)
		})
}

func advanceSEOTemplateCandidate(ctx context.Context, tx *sql.Tx, w lockedSEOWorkflow, stage SEOWorkflowStage, out SEOWorkflowOutput) (*SEOTerminalState, error) {
	if out.Error != "" {
		return closeSEOWorkflow(ctx, tx, w, "failed", out.Error)
	}
	run, err := readSEOTemplateImplementationRun(ctx, tx, w.site, w.task)
	if err != nil {
		return nil, err
	}
	next, role, revision := SEOTemplateCodeReviewStage, SEOReviewerRole, stage.Definition.ProposalRevision
	if stage.Type == SEOTemplateImplementationStage {
		var parsed struct {
			Unchanged bool `json:"unchanged"`
		}
		if json.Unmarshal(out.Result, &parsed) != nil {
			return nil, ErrSEOTaskInput
		}
		if parsed.Unchanged {
			return closeSEOWorkflow(ctx, tx, w, "done", "template_unchanged")
		}
	} else {
		var result struct {
			Review SEOTemplateCodeReview `json:"review"`
		}
		if json.Unmarshal(out.Result, &result) != nil {
			return nil, ErrSEOTaskInput
		}
		if result.Review.Verdict == "passed" {
			if !run.Preview {
				return closeSEOWorkflow(ctx, tx, w, "done", "template_code_review_passed")
			}
			spec := workflowSystemStage(SEOTemplatePreviewStage, SEOTechnicalRole, "在隔离 WordPress 中核验候选模板和实际渲染", run.workflowPaths(), revision, []string{stage.Key})
			spec.ContractVersion, spec.TokenBudget = seoHostStageContract, 0
			return nil, insertSEOWorkflowStage(ctx, tx, w.site, w.task, w.shared, w.exploration, 0,
				SEOTemplatePreviewStage, w.generation, 1, spec, SEOModelSnapshot{})
		}
		if result.Review.Verdict != "repair" || revision > run.Policy.MaxRepairs {
			return closeSEOWorkflow(ctx, tx, w, "failed", "template_code_review_blocked")
		}
		next, role, revision = SEOTemplateImplementationStage, SEOContentRole, revision+1
	}
	var raw []byte
	if err := tx.QueryRowContext(ctx, `SELECT workflow_models FROM seo.tasks WHERE (site_id,id)=($1,$2)`, w.site, w.task).Scan(&raw); err != nil {
		return nil, err
	}
	var models map[string]SEOModelSnapshot
	if err := json.Unmarshal(raw, &models); err != nil {
		return nil, err
	}
	return nil, insertSEOTemplateCandidateStage(ctx, tx, w, next, revision, run.workflowPaths(), []string{stage.Key}, 0, models[role])
}

type SEOReviewedTemplateCandidate struct {
	Run       *SEOTemplateImplementationRun `json:"run"`
	Candidate SEOTemplateCandidate          `json:"candidate"`
	Review    SEOTemplateCodeReview         `json:"review"`
	Reviewer  SEOProfileRef                 `json:"reviewer_profile"`
}

// ReviewedSEOTemplateCandidate supplies the exact code-QA-passed revision
// to the subsequent isolated validation and preview stage.
func (d *DB) ReviewedSEOTemplateCandidate(ctx context.Context, site, task string) (SEOReviewedTemplateCandidate, error) {
	var out SEOReviewedTemplateCandidate
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	run, err := readSEOTemplateImplementationRun(ctx, tx, site, task)
	if err != nil {
		return out, err
	}
	if _, err := prepareSEOTemplateImplementation(ctx, tx, run.SEOTemplateImplementationRequest); err != nil {
		return out, err
	}
	var raw, review []byte
	err = tx.QueryRowContext(ctx, `SELECT c.record,r.record FROM seo.template_candidates c
JOIN seo.template_code_reviews r USING(site_id,task_id,revision)
JOIN seo.tasks task ON (task.site_id,task.id)=(c.site_id,c.task_id)
JOIN public.tasks shared ON shared.id=task.shared_task_id
JOIN seo.sites site ON site.id=task.site_id AND site.status='active'
WHERE (c.site_id,c.task_id)=($1,$2) AND r.verdict='passed'
AND task.state IN ('running','completed') AND NOT shared.paused AND shared.deleted_at IS NULL AND shared.archived_at IS NULL
AND c.revision=(SELECT max(latest.revision) FROM seo.template_candidates latest
 WHERE (latest.site_id,latest.task_id)=(c.site_id,c.task_id))`, site, task).Scan(&raw, &review)
	if err != nil {
		return out, err
	}
	if err := json.Unmarshal(raw, &out.Candidate); err != nil {
		return out, err
	}
	if err := json.Unmarshal(review, &out); err != nil || out.Review.Candidate != out.Candidate.Hash {
		return out, ErrSEOTaskInput
	}
	var active int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM public.llm_profiles
WHERE id IN ($1,$2) AND seo_revoked_at IS NULL`, out.Reviewer.ProfileID, out.Candidate.Writer.ProfileID).Scan(&active); err != nil {
		return out, err
	}
	if active != 2 {
		return out, ErrSEOModelIndependence
	}
	out.Run = run
	return out, tx.Commit()
}

func continueSEOTemplateRenderRepair(ctx context.Context, tx *sql.Tx, w lockedSEOWorkflow, stage SEOWorkflowStage,
	problem string) (bool, error) {
	switch problem {
	case "template_preview_failed", "template_preview_frame_unverified", "template_preview_evidence_unverified", "template_visual_rejected":
	default:
		return false, nil
	}
	run, err := readSEOTemplateImplementationRun(ctx, tx, w.site, w.task)
	if err != nil {
		return false, err
	}
	revision, err := seoTemplateLatestCandidateRevision(ctx, tx, w.site, w.task)
	if err != nil || revision > run.Policy.MaxRepairs {
		return false, err
	}
	var profile []byte
	err = tx.QueryRowContext(ctx, `SELECT workflow_models->'seo_content' FROM seo.tasks WHERE (site_id,id)=($1,$2)`, w.site, w.task).Scan(&profile)
	if err != nil {
		return false, err
	}
	var model SEOModelSnapshot
	if err := json.Unmarshal(profile, &model); err != nil {
		return false, err
	}
	return true, insertSEOTemplateCandidateStage(ctx, tx, w, SEOTemplateImplementationStage, revision+1,
		run.workflowPaths(), nil, 0, model)
}

func seoTemplateLatestCandidateRevision(ctx context.Context, tx *sql.Tx, site, task string) (int, error) {
	var revision int
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(max(revision),0) FROM seo.template_candidates WHERE (site_id,task_id)=($1,$2)`,
		site, task).Scan(&revision)
	return revision, err
}
