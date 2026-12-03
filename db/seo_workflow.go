package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
)

const (
	SEOWorkflowKind              = "workflow"
	SEOMasterRole                = "seo_master"
	SEOResearchRole              = "seo_researcher"
	SEOKeywordRole               = "seo_keyword_research"
	SEOTechnicalRole             = "seo_technical"
	SEOContentRole               = "seo_content"
	SEOOnPageRole                = "seo_on_page"
	SEOInternalLinkRole          = "seo_internal_link"
	SEOImageRole                 = "seo_image"
	SEOWordPressRole             = "seo_wordpress"
	SEOSpecialistContractVersion = 2
	SEOWorkflowStageCap          = 10000
	SEOWorkflowTaskCap           = 120000
	SEOWorkflowMaxOutput         = 1600
	SEOWorkflowTimeout           = 1200
)

var (
	ErrSEOWorkflowPlan   = errors.New("invalid SEO workflow plan")
	ErrSEOWorkflowBudget = errors.New("SEO workflow token budget exhausted")
	seoWorkflowUUID      = regexp.MustCompile("^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$")
	seoWorkflowStepKey   = regexp.MustCompile("^[a-z][a-z0-9_-]{0,23}$")
	seoSpecialistRoles   = []string{SEOResearchRole, SEOKeywordRole, SEOTechnicalRole, SEOContentRole,
		SEOOnPageRole, SEOInternalLinkRole, SEOImageRole, SEOWordPressRole}
)

func SEOSpecialistRole(role string) bool {
	return slices.Contains(seoSpecialistRoles, role)
}

type SEOWorkflowStageSpec struct {
	Key         string   `json:"key"`
	Role        string   `json:"role"`
	Purpose     string   `json:"purpose"`
	Acceptance  string   `json:"acceptance"`
	Paths       []string `json:"paths"`
	DependsOn   []string `json:"depends_on"`
	Priority    int      `json:"priority"`
	TokenBudget int      `json:"token_budget"`
	// Set by stage admission, never by a plan. Omitted on R5-01 stages.
	ContractVersion  int `json:"contract_version,omitempty"`
	ProposalRevision int `json:"proposal_revision,omitempty"`
}

type SEOWorkflowPlan struct {
	Stages []SEOWorkflowStageSpec `json:"stages"`
}

// ValidateSEOWorkflowPlan checks the site's frozen scope and the graph after
// the model response has been validated against the JSON contract.
func ValidateSEOWorkflowPlan(plan SEOWorkflowPlan, scope SEOTaskScope, models map[string]SEOModelSnapshot, completed []SEOWorkflowStageSpec) error {
	if len(plan.Stages) < 1 || len(plan.Stages) > len(seoSpecialistRoles) {
		return ErrSEOWorkflowPlan
	}
	type rolePath struct{ role, path string }
	covered := map[rolePath]bool{}
	for _, stage := range completed {
		for _, path := range stage.Paths {
			covered[rolePath{stage.Role, path}] = true
		}
	}
	specs := make(map[string]SEOWorkflowStageSpec, len(plan.Stages))
	for _, stage := range plan.Stages {
		snapshot, ok := models[stage.Role]
		if !ok || !SEOSpecialistRole(stage.Role) || !seoWorkflowStepKey.MatchString(stage.Key) ||
			!validSEOStageText(stage.Purpose) || !validSEOStageText(stage.Acceptance) ||
			stage.Priority < 0 || stage.Priority > 10 || stage.TokenBudget < 2048 ||
			stage.TokenBudget > min(SEOWorkflowStageCap, int(snapshot.Budget.StageTokens)) ||
			stage.ContractVersion != 0 || stage.ProposalRevision != 0 || stage.DependsOn == nil || len(stage.DependsOn) >= len(plan.Stages) ||
			stage.Role == SEOInternalLinkRole && len(stage.Paths) < 2 ||
			len(stage.Paths) == 0 || !validSEOPaths(stage.Paths) {
			return ErrSEOWorkflowPlan
		}
		if _, exists := specs[stage.Key]; exists {
			return ErrSEOWorkflowPlan
		}
		specs[stage.Key] = stage
		for _, path := range stage.Paths {
			key := rolePath{stage.Role, path}
			if !slices.Contains(scope.Paths, path) || covered[key] {
				return ErrSEOWorkflowPlan
			}
			covered[key] = true
		}
	}
	visited := map[string]uint8{}
	var visit func(string) bool
	visit = func(key string) bool {
		stage, ok := specs[key]
		if !ok || visited[key] == 1 {
			return false
		}
		if visited[key] == 2 {
			return true
		}
		visited[key] = 1
		seen := map[string]bool{}
		for _, dep := range stage.DependsOn {
			if seen[dep] || !visit(dep) {
				return false
			}
			seen[dep] = true
		}
		visited[key] = 2
		return true
	}
	for _, stage := range plan.Stages {
		if !visit(stage.Key) {
			return ErrSEOWorkflowPlan
		}
	}
	return nil
}

func validSEOStageText(text string) bool {
	return strings.TrimSpace(text) != "" && len(text) <= 360 && !strings.ContainsFunc(text, unicode.IsControl)
}

type SEOWorkflowUsage struct {
	InputTokens      int      `json:"input_tokens"`
	OutputTokens     int      `json:"output_tokens"`
	CacheReadTokens  int      `json:"cache_read_tokens"`
	CacheWriteTokens int      `json:"cache_write_tokens"`
	CostEUR          *float64 `json:"cost_eur,omitempty"`
}

func (u SEOWorkflowUsage) Total() int64 {
	return int64(u.InputTokens) + int64(u.OutputTokens)
}

type SEOWorkflowTool struct {
	Name    string          `json:"name"`
	Status  string          `json:"status"`
	ID      string          `json:"evidence_id,omitempty"`
	Paths   []string        `json:"paths,omitempty"`
	Partial bool            `json:"partial,omitempty"`
	Data    json.RawMessage `json:"data,omitempty"`
}

type SEOWorkflowInput struct {
	SEOTaskDetails
	Definition SEOWorkflowStageSpec       `json:"stage"`
	Roles      []string                   `json:"available_roles,omitempty"`
	Context    json.RawMessage            `json:"prior_results,omitempty"`
	Skills     map[string]string          `json:"skills,omitempty"`
	Tools      []SEOWorkflowTool          `json:"tools,omitempty"`
	Editorial  *SEOEditorialInput         `json:"editorial,omitempty"`
	Search     []SEOSearchSummary         `json:"search_evidence,omitempty"`
	Topic      *SEOTopicInput             `json:"topic_research,omitempty"`
	Template   *SEOTemplateCandidateInput `json:"template,omitempty"`
}

type SEOWorkflowOutput struct {
	Result      json.RawMessage  `json:"result,omitempty"`
	Error       string           `json:"error,omitempty"`
	Usage       SEOWorkflowUsage `json:"usage"`
	NeedsReplan bool             `json:"needs_replan,omitempty"`
	Retry       bool             `json:"retry,omitempty"`
}

type SEOWorkflowStage struct {
	ID              string               `json:"id"`
	Key             string               `json:"key"`
	Intent          int64                `json:"shared_intent_id,string"`
	Role            string               `json:"role"`
	Type            string               `json:"type"`
	State           string               `json:"state"`
	Generation      int                  `json:"graph_revision"`
	Revision        int                  `json:"revision"`
	Current         bool                 `json:"current_attempt"`
	Definition      SEOWorkflowStageSpec `json:"definition"`
	Dependencies    []string             `json:"depends_on"`
	Model           *SEOModelSnapshot    `json:"model_snapshot,omitempty"`
	Dispatch        *SEOModelCandidate   `json:"dispatched_model,omitempty"`
	Output          *SEOWorkflowOutput   `json:"output,omitempty"`
	InputHash       string               `json:"input_hash,omitempty"`
	OutputHash      string               `json:"output_hash,omitempty"`
	CreatedAt       time.Time            `json:"created_at"`
	StartedAt       *time.Time           `json:"started_at,omitempty"`
	CompletedAt     *time.Time           `json:"completed_at,omitempty"`
	Budget          SEOModelBudget       `json:"budget_snapshot"`
	NextAttemptAt   *time.Time           `json:"next_attempt_at,omitempty"`
	LastRetryReason string               `json:"last_retry_reason,omitempty"`
	retryCategory   string
	Tools           []SEOWorkflowTool `json:"tools,omitempty"`
	Skills          []string          `json:"skills,omitempty"`
}

type SEOWorkflowView struct {
	Revision         int                       `json:"revision"`
	Stages           []SEOWorkflowStage        `json:"stages"`
	Usage            SEOWorkflowUsage          `json:"usage"`
	Report           json.RawMessage           `json:"report,omitempty"`
	Recovery         string                    `json:"recovery,omitempty"`
	TemplateDispatch []SEOTemplateDispatchView `json:"template_dispatch,omitempty"`
	TemplateWorkers  []SEOTemplateWorkerState  `json:"template_workers,omitempty"`
	TemplateBatches  *SEOTemplateBatchView     `json:"template_batches,omitempty"`
}

type SEOClaimedWorkflowStage struct {
	SEOWorkflowStage
	SEOTaskStage
	TaskID       string
	SharedTaskID int64
	Exploration  int64
	Input        *SEOWorkflowInput
	Models       map[string]SEOModelSnapshot
	Previous     []SEOWorkflowStage
	Content      *SEOContentRun
}

func freezeSEOWorkflow(ctx context.Context, tx *sql.Tx, policy LLMRetryPolicy, paths []string) (map[string]SEOModelSnapshot, error) {
	budget := SEOModelBudget{TaskTokens: SEOWorkflowTaskCap, StageTokens: SEOWorkflowStageCap,
		MaxOutputTokens: SEOWorkflowMaxOutput, TimeoutSeconds: 60}
	roles := append([]string{SEOMasterRole, SEOPlanningRole}, seoSpecialistRoles...)
	models := make(map[string]SEOModelSnapshot, len(roles))
	for _, role := range roles {
		if role == SEOInternalLinkRole && len(paths) < 2 {
			continue
		}
		snapshot, err := freezeSEOModelBinding(ctx, tx, role, budget, policy)
		if SEOSpecialistRole(role) && (errors.Is(err, ErrSEOModelBindingMissing) || errors.Is(err, ErrSEOModelUnavailable)) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", role, err)
		}
		models[role] = snapshot
	}
	if len(models) == 2 {
		return nil, fmt.Errorf("configure a read-only specialist: %w", ErrSEOModelBindingMissing)
	}
	return models, nil
}

func workflowSystemStage(kind, role, purpose string, paths []string, generation int, dependencies []string) SEOWorkflowStageSpec {
	key := kind
	if kind != "master" {
		key += "-" + strconv.Itoa(generation)
	}
	if dependencies == nil {
		dependencies = []string{}
	}
	return SEOWorkflowStageSpec{Key: key, Role: role, Purpose: purpose, Paths: paths,
		DependsOn: dependencies, Priority: 10, TokenBudget: SEOWorkflowStageCap}
}

func insertSEOWorkflowStage(ctx context.Context, tx *sql.Tx, site, task string, shared, exploration, intent int64,
	kind string, generation, revision int, spec SEOWorkflowStageSpec, snapshot SEOModelSnapshot) error {
	host := isSEOHostStage(kind)
	if !host && (snapshot.Version != 1 || snapshot.Role != spec.Role) {
		return ErrSEOWorkflowPlan
	}
	if intent == 0 {
		payload, err := json.Marshal(map[string]string{"summary": spec.Purpose})
		if err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `INSERT INTO public.exploration_nodes(exploration_id,kind,payload,priority,state,origin)
VALUES($1,'intent',$2,$3,'open','system') RETURNING id`, exploration, payload, spec.Priority).Scan(&intent); err != nil {
			return err
		}
	}
	snapshot.Budget.StageTokens = int32(spec.TokenBudget)
	snapshot.Budget.MaxOutputTokens = min(snapshot.Budget.StageTokens, snapshot.Budget.MaxOutputTokens)
	model := []byte("null")
	if !host {
		var err error
		model, err = json.Marshal(snapshot)
		if err != nil {
			return err
		}
	}
	budget, err := json.Marshal(snapshot.Budget)
	if err != nil {
		return err
	}
	body, err := json.Marshal(spec)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO seo.task_stages
(id,site_id,seo_task_id,shared_task_id,shared_intent_id,stage_key,graph_revision,revision,role_key,stage_type,
 priority,depends_on,definition,model_snapshot,budget_snapshot)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15)`,
		uuid.NewString(), site, task, shared, intent, spec.Key, generation, revision, spec.Role, kind,
		spec.Priority, spec.DependsOn, body, model, budget)
	return err
}

func seedSEOWorkflow(ctx context.Context, tx *sql.Tx, site, task string, shared *Task, intent int64, paths []string, models map[string]SEOModelSnapshot, deps []string) error {
	master := workflowSystemStage("master", SEOMasterRole, "Understand the site goal and identify evidence needs", paths, 1, deps)
	if err := insertSEOWorkflowStage(ctx, tx, site, task, shared.ID, shared.ExplorationID, intent, "master", 1, 1, master, models[master.Role]); err != nil {
		return err
	}
	plan := workflowSystemStage("plan", SEOPlanningRole, "Build the read-only specialist plan", paths, 1, []string{master.Key})
	return insertSEOWorkflowStage(ctx, tx, site, task, shared.ID, shared.ExplorationID, 0, "plan", 1, 1, plan, models[plan.Role])
}
