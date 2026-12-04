package db

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	TaskDomainSEO   = "seo"
	SEOPlanningRole = "seo_planner"
)

var (
	ErrSEOTaskInput       = errors.New("invalid SEO site, goal, paths, or idempotency key")
	ErrSEOTaskNotFound    = errors.New("SEO task or approved site not found")
	ErrSEOSiteConflict    = errors.New("SEO site ID or origin already registered")
	ErrSEOSitePaused      = errors.New("SEO site is paused")
	ErrSEOTaskBusy        = errors.New("this site already has an active SEO task")
	ErrSEOTaskReplay      = errors.New("idempotency key already used for different SEO input")
	ErrSEOTaskInactive    = errors.New("SEO task is unavailable for this operation")
	ErrSEODispatchUnknown = errors.New("a model dispatch was already recorded for this task")
)

var seoIdempotencyKey = regexp.MustCompile(`^[a-zA-Z0-9_.:-]{1,128}$`)

type SEOTaskRequest struct {
	SiteID  string             `json:"site_id"`
	Goal    string             `json:"goal"`
	Paths   []string           `json:"paths,omitempty"`
	Kind    string             `json:"kind,omitempty"`
	Content *SEOContentRequest `json:"content,omitempty"`

	workspaceSubmission bool
}

type SEOTaskScope struct {
	Origin string   `json:"origin"`
	Paths  []string `json:"paths"`
}

type SEOTaskDetails struct {
	Goal  string       `json:"goal"`
	Scope SEOTaskScope `json:"scope"`
}

type SEOSharedTask struct {
	ID                 string              `json:"id"`
	SiteID             string              `json:"site_id"`
	Kind               string              `json:"kind"`
	State              string              `json:"state"`
	RuntimeState       string              `json:"runtime_state,omitempty"`
	EndReason          string              `json:"end_reason,omitempty"`
	Revision           int                 `json:"revision"`
	SiteProfileVersion *int                `json:"site_profile_version,omitempty"`
	SharedTaskID       *int64              `json:"shared_task_id,string,omitempty"`
	ReadOnly           bool                `json:"read_only"`
	ModelSnapshot      *SEOModelSnapshot   `json:"model_snapshot,omitempty"`
	DispatchedProfile  *SEOProfileRef      `json:"dispatched_profile,omitempty"`
	Workflow           *SEOWorkflowView    `json:"workflow,omitempty"`
	AutonomousApproval *SEOApprovalStatus  `json:"autonomous_approval,omitempty"`
	Releases           []SEOReleaseSummary `json:"releases,omitempty"`
	Monitoring         []SEOReleaseDue     `json:"release_monitoring,omitempty"`
	Record             json.RawMessage     `json:"record"`
	CreatedAt          time.Time           `json:"created_at"`
	UpdatedAt          time.Time           `json:"updated_at"`
}

type SEOTaskStage struct {
	SEOTaskDetails
	SiteID             string
	SiteProfileVersion int
	CreatedAt          time.Time
	Snapshot           SEOModelSnapshot
	SiteActive         bool
	Dispatched         bool
}

type SEOPlanStep struct {
	Path   string `json:"path"`
	Action string `json:"action"`
}

type SEOPlanResult struct {
	Steps            []SEOPlanStep `json:"steps,omitempty"`
	Error            string        `json:"error,omitempty"`
	InputTokens      int           `json:"input_tokens,omitempty"`
	OutputTokens     int           `json:"output_tokens,omitempty"`
	CacheReadTokens  int           `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens int           `json:"cache_write_tokens,omitempty"`
}

type SEOTerminalState struct {
	Status      string
	CompletedAt time.Time
}

func seoDigest(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

// CreateSEOSharedTask commits the site, model snapshot, queue position, and
// planner intent together. Replays are resolved before today's model or site
// profile is consulted; they always return the originally accepted task.
func (d *DB) CreateSEOSharedTask(ctx context.Context, request SEOTaskRequest, key string) (string, *Task, error) {
	if request.Content != nil {
		return "", nil, ErrSEOBridgeDenied
	}
	return d.createSEOSharedTask(ctx, request, key, "", "", nil, nil, nil, nil, nil, nil)
}

func (d *DB) CreateSEOAutonomousTask(ctx context.Context, request SEOTaskRequest, key, account, session string) (string, *Task, error) {
	if request.Content == nil || request.Kind != SEOWorkflowKind || account == "" {
		return "", nil, ErrSEOBridgeDenied
	}
	return d.createSEOSharedTask(ctx, request, key, account, session, nil, nil, nil, nil, nil, nil)
}

// CreateSEOWorkspaceAutonomousTask admits a content request after the server
// authenticates the workspace administrator on the configured HTTPS origin.
func (d *DB) CreateSEOWorkspaceAutonomousTask(ctx context.Context, request SEOTaskRequest, key string) (string, *Task, error) {
	if request.Content == nil || request.Kind != SEOWorkflowKind {
		return "", nil, ErrSEOBridgeDenied
	}
	request.workspaceSubmission = true
	return d.createSEOSharedTask(ctx, request, key, "", "", nil, nil, nil, nil, nil, nil)
}

func (d *DB) createSEOSharedTask(ctx context.Context, request SEOTaskRequest, key, account, session string, monitor *SEOReleaseMonitorSchedule,
	refresh *SEOSourceRecapture, search *SEOSearchTrigger, topic *SEOTopicAdmissionRequest, catalog *SEOPageCatalogRequest, update *SEOPageUpdateRequest,
	template ...*SEOTemplateImplementationRequest) (string, *Task, error) {
	request.Goal = strings.TrimSpace(request.Goal)
	if request.Kind == "" {
		request.Kind = "analysis"
	}
	if !seoSiteID.MatchString(request.SiteID) || !seoIdempotencyKey.MatchString(key) ||
		request.Goal == "" || len(request.Goal) > 2400 ||
		(request.Kind != "analysis" && request.Kind != SEOWorkflowKind) || !validSEOPaths(request.Paths) {
		return "", nil, ErrSEOTaskInput
	}
	body, err := json.Marshal(request)
	if search != nil {
		body, err = json.Marshal(struct {
			SEOTaskRequest
			Search SEOSearchTrigger `json:"search"`
		}{request, *search})
	}
	if len(template) == 1 {
		body, err = json.Marshal(template[0])
	}
	if err != nil {
		return "", nil, err
	}
	hash := seoDigest(body)
	policy := d.LLMRetryPolicy()
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return "", nil, err
	}
	defer tx.Rollback()

	var status, origin string
	var siteVersion int
	err = tx.QueryRowContext(ctx, `SELECT status, origin, current_profile_version
FROM seo.sites WHERE id=$1 FOR UPDATE`, request.SiteID).Scan(&status, &origin, &siteVersion)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil, ErrSEOTaskNotFound
	}
	if err != nil {
		return "", nil, err
	}
	if request.Content != nil && monitor == nil && refresh == nil && topic == nil && update == nil || search != nil && !search.Automatic {
		auth := SEOBridgeTx{q: tx, ctx: ctx, Site: SEOConsoleSite{ID: request.SiteID, Status: status, Origin: origin}}
		var owner SEOBridgeMember
		if request.workspaceSubmission {
			owner, err = auth.WorkspaceConfigurationOwner(true)
		} else {
			owner, err = auth.Member(account, session)
		}
		if err != nil {
			return "", nil, err
		}
		if !owner.Operator() {
			return "", nil, ErrSEOBridgeDenied
		}
	}
	var id, storedHash string
	err = tx.QueryRowContext(ctx, `SELECT id, request_hash FROM seo.tasks
WHERE site_id=$1 AND idempotency_key=$2 AND shared_task_id IS NOT NULL`, request.SiteID, key).Scan(&id, &storedHash)
	if err == nil {
		if storedHash != hash {
			return "", nil, ErrSEOTaskReplay
		}
		return id, nil, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", nil, err
	}
	if status != "active" {
		return "", nil, ErrSEOSitePaused
	}
	var active bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM seo.tasks
WHERE site_id=$1 AND state IN ('queued','running'))`, request.SiteID).Scan(&active); err != nil {
		return "", nil, err
	}
	if active {
		return "", nil, ErrSEOTaskBusy
	}

	var profileJSON []byte
	if err := tx.QueryRowContext(ctx, `SELECT record FROM seo.site_profile_versions
WHERE site_id=$1 AND version=$2`, request.SiteID, siteVersion).Scan(&profileJSON); err != nil {
		return "", nil, err
	}
	var profile SEOSiteProfile
	if err := json.Unmarshal(profileJSON, &profile); err != nil {
		return "", nil, err
	}
	site, err := validateSEOSite(profile.SEOSite)
	if err != nil || site.ID != request.SiteID || site.Origin != origin || profile.Version != siteVersion {
		return "", nil, ErrSEOTaskInput
	}
	paths := request.Paths
	if len(paths) == 0 {
		paths = site.Pages[:min(len(site.Pages), 12)]
		if len(site.Pages) > 12 && search != nil && search.Automatic && !search.TopicDiscovery {
			paths, err = scheduledSEOSearchPaths(ctx, tx, site)
			if err != nil {
				return "", nil, err
			}
		}
	}
	var topicAdmission *seoTopicAdmission
	if topic != nil {
		topicAdmission, err = prepareSEOTopicAdmission(ctx, tx, profile, topic)
		if err != nil {
			return "", nil, err
		}
	}
	var pageAdmission *SEOPageUpdateAdmission
	if update != nil {
		pageAdmission, err = prepareSEOPageUpdate(ctx, tx, profile, *update)
		if err != nil {
			return "", nil, err
		}
	}
	var templateRun *SEOTemplateImplementationRun
	if len(template) == 1 {
		templateRun, err = prepareSEOTemplateImplementation(ctx, tx, *template[0])
		if err != nil {
			return "", nil, err
		}
		if err := requireSEOTemplateDirectoryAdmission(ctx, tx, templateRun); err != nil {
			return "", nil, err
		}
	}
	for _, page := range paths {
		if !slices.Contains(site.Pages, page) && (topicAdmission == nil || page != topicAdmission.Path) &&
			(pageAdmission == nil || page != pageAdmission.Path) && templateRun == nil &&
			(monitor == nil || monitor.Replan || page != monitor.Path) {
			return "", nil, ErrSEOTaskInput
		}
	}

	if monitor != nil {
		if err := verifySEOMonitorAdmission(ctx, tx, monitor, profile); err != nil {
			return "", nil, err
		}
	}
	var pageWork SEOPageCatalogWork
	var pagePolicyRevision int
	if catalog != nil {
		auth := SEOBridgeTx{q: tx, ctx: ctx, Site: SEOConsoleSite{ID: site.ID, Origin: site.Origin, Status: status}}
		pageWork, pagePolicyRevision, err = auth.prepareSEOPageCatalog(catalog)
		if err != nil {
			return "", nil, err
		}
	}
	var searchItems []SEOSearchItem
	var growth *SEOTopicGrowthPolicy
	if search != nil && search.TopicDiscovery {
		growth, err = readSEOTopicGrowthPolicy(ctx, tx, request.SiteID)
		if err != nil {
			return "", nil, err
		}
		if growth == nil || !growth.Settings.AutoDiscover {
			return "", nil, ErrSEOTopicScope
		}
		if err := requireTopicOwner(ctx, tx, growth); err != nil {
			return "", nil, err
		}
		search.TopicSeeds, search.RequiredEvidence = growth.Settings.Seeds, growth.Settings.RequiredEvidence
		search.TopicEvidenceMaxAgeHours = growth.Settings.EvidenceMaxAgeHours
	}
	if request.Kind == SEOWorkflowKind && catalog == nil {
		searchItems, err = buildSEOSearchItems(ctx, tx, site, paths, search, monitor)
		if err != nil {
			return "", nil, err
		}
		if search != nil && len(searchItems) == 0 {
			return "", nil, ErrSEOTaskInput
		}
	}
	monitorOnly := monitor != nil && !monitor.Replan
	budget := SEOModelBudget{TaskTokens: 12288, StageTokens: 12288, MaxOutputTokens: 768, TimeoutSeconds: 60}
	var snapshot SEOModelSnapshot
	var models map[string]SEOModelSnapshot
	var workflowJSON []byte
	var content *SEOContentRun
	var workflowRevision, timeout int
	description, summary := "SEO plan", "Prepare a read-only SEO plan"
	if templateRun != nil {
		workflowRevision, timeout = 1, 1800
		if templateRun.UsesBatchedEvidence() {
			timeout = max(timeout, int(templateRun.batchEvidenceWindow()/time.Second))
		}
		description, summary = "SEO 主题模板候选", "为已核验模板制定限定改动"
		models, err = freezeSEOTemplateModels(ctx, tx, policy, templateRun.Preview, len(templateRun.RouteBatches()))
		if err != nil {
			return "", nil, err
		}
		workflowJSON, err = json.Marshal(models)
		snapshot = models[SEOContentRole]
	} else if catalog != nil {
		workflowRevision, timeout, workflowJSON = 1, 900, []byte("{}")
		description, summary = "SEO 页面目录", "采集页面目录和检查页面证据"
	} else if search != nil {
		workflowRevision, timeout, workflowJSON = 1, 1800, []byte("{}")
		description, summary = "SEO 搜索数据同步", "采集和冻结站点搜索证据"
		if growth != nil {
			models, err = freezeSEOTopicModels(ctx, tx, policy)
			if err == nil {
				workflowJSON, err = json.Marshal(models)
			}
			description = "SEO 主题研究"
		}
	} else if monitorOnly {
		workflowRevision, timeout, workflowJSON = 1, 600, []byte("{}")
		description, summary = "SEO release monitoring", "Check the published page and its current WordPress revision"
	} else if request.Kind == SEOWorkflowKind {
		if request.Content != nil {
			content, err = admitSEOContentBound(ctx, tx, profile, paths, *request.Content, topicAdmission, pageAdmission)
			if err != nil {
				return "", nil, err
			}
			if refresh != nil {
				if err := bindSEOSourceRecapture(ctx, tx, refresh, content); err != nil {
					return "", nil, err
				}
			}
		}
		models, err = freezeSEOWorkflow(ctx, tx, policy, paths)
		if err != nil {
			return "", nil, err
		}
		workflowRevision, timeout = 1, SEOWorkflowTimeout
		if content != nil {
			if err := freezeSEOContentModels(ctx, tx, models, content.Policy, policy); err != nil {
				return "", nil, err
			}
			if err := FreezeSEOImageModels(ctx, tx, models, content, policy); err != nil {
				return "", nil, err
			}
			timeout = 1800
		}
		workflowJSON, err = json.Marshal(models)
		description, summary = "SEO workflow", "Understand the site goal and identify evidence needs"
		snapshot = models[SEOMasterRole]
	} else {
		snapshot, err = freezeSEOModelBinding(ctx, tx, SEOPlanningRole, budget, policy)
	}
	if err != nil {
		return "", nil, err
	}
	snapshotJSON, err := json.Marshal(snapshot)
	if err != nil {
		return "", nil, err
	}
	coverage := false
	shared, err := createTaskTx(tx, description, request.Goal, TaskDomainSEO,
		TaskCreateOptions{CoverageEnabled: &coverage, TimeoutSeconds: timeout})
	if err != nil {
		return "", nil, err
	}
	if err := tx.QueryRowContext(ctx, `UPDATE public.tasks
SET status='running', queued=true, queued_at=clock_timestamp(), queue_mode='bootstrap'
WHERE id=$1 RETURNING status, queued, queued_at, queue_mode`, shared.ID).
		Scan(&shared.Status, &shared.Queued, &shared.QueuedAt, &shared.QueueMode); err != nil {
		return "", nil, err
	}
	var intentID int64
	if err := tx.QueryRowContext(ctx, `INSERT INTO public.exploration_nodes(exploration_id,kind,payload,priority,state,origin)
VALUES ($1,'intent',jsonb_build_object('summary',$2::text),0,'open','system') RETURNING id`, shared.ExplorationID, summary).Scan(&intentID); err != nil {
		return "", nil, err
	}
	record, err := json.Marshal(SEOTaskDetails{Goal: request.Goal, Scope: SEOTaskScope{Origin: origin, Paths: paths}})
	if err != nil {
		return "", nil, err
	}
	id = uuid.NewString()
	_, err = tx.ExecContext(ctx, `INSERT INTO seo.tasks(id, site_id, site_profile_version, kind, state, revision, created_at, updated_at,
record, shared_task_id, shared_intent_id, idempotency_key, request_hash, model_snapshot, workflow_models, workflow_revision)
VALUES ($1,$2,$3,$10,'queued',1,now(),now(),
        $4::jsonb || jsonb_build_object('id',$1::text,'site_id',$2::text,'kind',$10::text,'state','queued',
                                       'revision',1,'created_at',now(),'updated_at',now(),'paths',$4::jsonb->'scope'->'paths'),
        $5,$6,$7,$8,$9,$11,$12)`, id, request.SiteID, siteVersion, record, shared.ID, intentID, key, hash, snapshotJSON,
		request.Kind, workflowJSON, workflowRevision)
	if err != nil {
		return "", nil, err
	}
	if templateRun != nil {
		raw, err := json.Marshal(templateRun)
		if err != nil {
			return "", nil, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO seo.template_implementation_runs(site_id,task_id,policy_revision,record)
VALUES($1,$2,$3,$4)`, request.SiteID, id, templateRun.PolicyRevision, raw); err != nil {
			return "", nil, err
		}
		w := lockedSEOWorkflow{site: request.SiteID, task: id, shared: shared.ID, exploration: shared.ExplorationID, generation: 1}
		if err := insertSEOTemplateCandidateStage(ctx, tx, w, SEOTemplateImplementationStage, 1, paths, nil, intentID, snapshot); err != nil {
			return "", nil, err
		}
		return id, shared, tx.Commit()
	}
	if catalog != nil {
		auth := SEOBridgeTx{q: tx, ctx: ctx, Site: SEOConsoleSite{ID: site.ID}}
		if err := auth.saveSEOPageCatalogRun(id, pageWork, pagePolicyRevision); err != nil {
			return "", nil, err
		}
		spec := workflowSystemStage(SEOPageCatalogStage, SEOTechnicalRole, summary, paths, 1, nil)
		spec.ContractVersion, spec.TokenBudget = seoHostStageContract, 0
		if err := insertSEOWorkflowStage(ctx, tx, request.SiteID, id, shared.ID, shared.ExplorationID, intentID,
			SEOPageCatalogStage, 1, 1, spec, SEOModelSnapshot{}); err != nil {
			return "", nil, err
		}
		if err := tx.Commit(); err != nil {
			return "", nil, err
		}
		return id, shared, nil
	}
	if request.Kind == SEOWorkflowKind {
		if content != nil {
			if err := saveSEOTopicAdmission(ctx, tx, request.SiteID, id, topicAdmission); err != nil {
				return "", nil, err
			}
			if err := saveSEOPageUpdate(ctx, tx, id, pageAdmission); err != nil {
				return "", nil, err
			}
			if err := saveSEOContentRun(ctx, tx, id, content); err != nil {
				return "", nil, err
			}
		}
		var deps []string
		if len(searchItems) > 0 {
			spec := workflowSystemStage(SEOSearchStage, SEOResearchRole, "采集和冻结站点搜索证据", paths, 1, nil)
			spec.ContractVersion, spec.TokenBudget = seoHostStageContract, 0
			if err := saveSEOSearchPlan(ctx, tx, request.SiteID, id, search != nil, searchItems); err != nil {
				return "", nil, err
			}
			if err := insertSEOWorkflowStage(ctx, tx, request.SiteID, id, shared.ID, shared.ExplorationID, intentID,
				SEOSearchStage, 1, 1, spec, SEOModelSnapshot{}); err != nil {
				return "", nil, err
			}
			intentID, deps = 0, []string{spec.Key}
		}
		if search != nil {
			if growth != nil {
				if err := saveSEOTopicResearchRun(ctx, tx, request.SiteID, id, growth); err != nil {
					return "", nil, err
				}
				if err := seedSEOTopicStages(ctx, tx, request.SiteID, id, shared, paths, deps, models); err != nil {
					return "", nil, err
				}
			}
			if err := tx.Commit(); err != nil {
				return "", nil, err
			}
			return id, shared, nil
		}
		if monitorOnly {
			spec := workflowSystemStage(SEOMonitorStage, SEOTechnicalRole, summary, paths, 1, deps)
			spec.ContractVersion, spec.TokenBudget = seoHostStageContract, 0
			err = insertSEOWorkflowStage(ctx, tx, request.SiteID, id, shared.ID, shared.ExplorationID, intentID,
				SEOMonitorStage, 1, 1, spec, SEOModelSnapshot{})
			if err == nil {
				_, err = tx.ExecContext(ctx, `INSERT INTO seo.release_monitor_runs(site_id,task_id,operation_id,hours_after,revision)
VALUES($1,$2,$3,$4,$5)`, request.SiteID, id, monitor.Operation, monitor.Hours, monitor.Revision)
			}
		} else {
			err = seedSEOWorkflow(ctx, tx, request.SiteID, id, shared, intentID, paths, models, deps)
			if err == nil && monitor != nil {
				_, err = tx.ExecContext(ctx, `INSERT INTO seo.release_monitor_replans(site_id,operation_id,hours_after,observation_revision,task_id)
VALUES($1,$2,$3,$4,$5)`, request.SiteID, monitor.Operation, monitor.Hours, monitor.Revision, id)
			}
		}
		if err != nil {
			return "", nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return "", nil, err
	}
	return id, shared, nil
}

func (d *DB) GetSEOSharedTask(ctx context.Context, siteID, id string) (SEOSharedTask, error) {
	var task SEOSharedTask
	var snapshot []byte
	var profileID, profileRevision sql.NullInt64
	err := d.QueryRowContext(ctx, `SELECT seo.id, seo.site_id, seo.kind, seo.state, seo.revision, seo.site_profile_version,
seo.shared_task_id, seo.model_snapshot, seo.record, seo.created_at, seo.updated_at,
CASE WHEN shared.paused THEN 'paused' WHEN shared.queued THEN 'queued' ELSE COALESCE(shared.status,'') END,
COALESCE(shared.end_reason,''), shared.id IS NULL OR shared.deleted_at IS NOT NULL OR shared.archived_at IS NOT NULL,
seo.dispatched_profile_id, seo.dispatched_profile_revision
FROM seo.tasks seo LEFT JOIN public.tasks shared ON shared.id=seo.shared_task_id
WHERE seo.site_id=$1 AND seo.id=$2`, siteID, id).
		Scan(&task.ID, &task.SiteID, &task.Kind, &task.State, &task.Revision, &task.SiteProfileVersion,
			&task.SharedTaskID, &snapshot, &task.Record, &task.CreatedAt, &task.UpdatedAt,
			&task.RuntimeState, &task.EndReason, &task.ReadOnly, &profileID, &profileRevision)
	if errors.Is(err, sql.ErrNoRows) {
		return task, ErrSEOTaskNotFound
	}
	if err == nil && len(snapshot) > 0 {
		err = json.Unmarshal(snapshot, &task.ModelSnapshot)
	}
	if profileID.Valid && profileRevision.Valid {
		task.DispatchedProfile = &SEOProfileRef{ProfileID: profileID.Int64, ProfileRevision: profileRevision.Int64}
	}
	if err == nil && task.Kind == SEOWorkflowKind {
		task.Workflow, err = d.getSEOWorkflowView(ctx, &task)
		if err == nil {
			err = d.addSEOReleaseDetails(ctx, &task)
		}
	}
	return task, err
}

// SEOClaimableIntent identifies the only stage the shared worker may claim for
// this task. Extra frontier nodes cannot enter the SEO execution path.
func (d *DB) SEOClaimableIntent(ctx context.Context, taskID int64) (int64, error) {
	var id int64
	err := d.QueryRowContext(ctx, `SELECT node.id FROM seo.tasks seo
JOIN public.tasks task ON task.id=seo.shared_task_id
JOIN public.exploration_nodes node ON node.id=seo.shared_intent_id AND node.exploration_id=task.exploration_id
WHERE task.id=$1 AND seo.kind='analysis' AND task.task_domain='seo' AND task.status='running' AND NOT task.queued AND NOT task.paused
AND task.deleted_at IS NULL AND task.archived_at IS NULL AND node.kind='intent' AND node.state='open'`, taskID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return id, err
}

func (d *DB) LoadSEOTaskStage(ctx context.Context, taskID, intentID int64) (SEOTaskStage, error) {
	var stage SEOTaskStage
	var record, snapshot []byte
	err := d.QueryRowContext(ctx, `SELECT seo.record, seo.model_snapshot, site.status='active', seo.dispatched_at IS NOT NULL,
seo.site_id, seo.site_profile_version, seo.created_at
FROM seo.tasks seo JOIN seo.sites site ON site.id=seo.site_id
WHERE seo.shared_task_id=$1 AND seo.shared_intent_id=$2`, taskID, intentID).
		Scan(&record, &snapshot, &stage.SiteActive, &stage.Dispatched, &stage.SiteID, &stage.SiteProfileVersion, &stage.CreatedAt)
	if err != nil {
		return stage, err
	}
	if err := json.Unmarshal(record, &stage.SEOTaskDetails); err != nil {
		return stage, err
	}
	return stage, json.Unmarshal(snapshot, &stage.Snapshot)
}

func lockSEOSharedTask(ctx context.Context, tx *sql.Tx, taskID, intentID int64) (int64, error) {
	var explorationID int64
	err := tx.QueryRowContext(ctx, `SELECT task.exploration_id FROM public.tasks task
JOIN seo.tasks seo ON seo.shared_task_id=task.id
WHERE task.id=$1 AND task.task_domain='seo' AND seo.kind='analysis' AND seo.shared_intent_id=$2 AND task.status='running'
AND NOT task.queued AND NOT task.paused AND task.deleted_at IS NULL AND task.archived_at IS NULL
FOR UPDATE OF task`, taskID, intentID).Scan(&explorationID)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrSEOTaskInactive
	}
	return explorationID, err
}

// BeginSEOTaskDispatch durably fences a single outbound call. A different
// worker can resume a pre-dispatch claim; after this commit an interrupted
// request is reconciled as unknown and is never automatically issued again.
func (d *DB) BeginSEOTaskDispatch(ctx context.Context, taskID, intentID int64, token string, ref SEOProfileRef) error {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	expID, err := lockSEOSharedTask(ctx, tx, taskID, intentID)
	if err != nil {
		return err
	}
	var active string
	err = tx.QueryRowContext(ctx, `SELECT site.status FROM seo.tasks seo JOIN seo.sites site ON site.id=seo.site_id
WHERE seo.shared_task_id=$1 FOR SHARE OF site`, taskID).Scan(&active)
	if err != nil {
		return err
	}
	if active != "active" {
		return ErrSEOSitePaused
	}
	var id int64
	err = tx.QueryRowContext(ctx, `SELECT profile.id FROM public.llm_profiles profile
JOIN public.llm_profile_versions version ON version.profile_id=profile.id AND version.config_revision=$2
WHERE profile.id=$1 AND profile.seo_revoked_at IS NULL AND EXISTS (
    SELECT 1 FROM seo.tasks seo, jsonb_array_elements(seo.model_snapshot->'candidates') candidate
    WHERE seo.shared_task_id=$3 AND candidate->>'profile_id'=$1::bigint::text
      AND candidate->>'profile_revision'=$2::bigint::text
) FOR SHARE OF profile`, ref.ProfileID, ref.ProfileRevision, taskID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrSEOModelUnavailable
	}
	if err != nil {
		return err
	}
	err = tx.QueryRowContext(ctx, `SELECT id FROM public.exploration_nodes WHERE id=$1 AND exploration_id=$2
AND kind='intent' AND state='running' AND unclaim_token=$3
AND last_heartbeat_at >= clock_timestamp() - $4 * INTERVAL '1 second' FOR UPDATE`,
		intentID, expID, token, IntentClaimTTL.Seconds()).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrIntentClaimLost
	}
	if err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `UPDATE seo.tasks
SET dispatched_at=clock_timestamp(), dispatched_profile_id=$2, dispatched_profile_revision=$3
WHERE shared_task_id=$1 AND dispatched_at IS NULL`, taskID, ref.ProfileID, ref.ProfileRevision)
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return ErrSEODispatchUnknown
	}
	return tx.Commit()
}

func (d *DB) FinishSEOTaskStage(ctx context.Context, taskID, intentID int64, token string, result SEOPlanResult) (SEOTerminalState, error) {
	body, err := json.Marshal(result)
	if err != nil {
		return SEOTerminalState{}, err
	}
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return SEOTerminalState{}, err
	}
	defer tx.Rollback()
	expID, err := lockSEOSharedTask(ctx, tx, taskID, intentID)
	if err != nil {
		return SEOTerminalState{}, err
	}
	status, nodeState := "done", "done"
	if result.Error != "" {
		status, nodeState = "failed", "exhausted"
	}
	if result.Error == "model_timeout" {
		status = "timeout"
	}
	settled, err := tx.ExecContext(ctx, settleIntentClaimSQL+
		` AND last_heartbeat_at >= clock_timestamp() - $6 * INTERVAL '1 second'`,
		nodeState, intentID, expID, token, true, IntentClaimTTL.Seconds())
	if err != nil {
		return SEOTerminalState{}, err
	}
	if n, _ := settled.RowsAffected(); n != 1 {
		return SEOTerminalState{}, ErrIntentClaimLost
	}
	updated, err := tx.ExecContext(ctx, `UPDATE seo.tasks
SET record=record || jsonb_build_object('plan_result',$2::jsonb)
WHERE shared_task_id=$1 AND ($3 OR dispatched_at IS NOT NULL)`, taskID, body, result.Error != "")
	if err != nil {
		return SEOTerminalState{}, err
	}
	if n, _ := updated.RowsAffected(); n != 1 {
		return SEOTerminalState{}, ErrSEOTaskInactive
	}
	state := SEOTerminalState{Status: status}
	err = tx.QueryRowContext(ctx, `UPDATE public.tasks SET status=$2, end_reason=$3, completed_at=now()
WHERE id=$1 RETURNING completed_at`, taskID, status, result.Error).Scan(&state.CompletedAt)
	if err != nil {
		return SEOTerminalState{}, err
	}
	return state, tx.Commit()
}

// CancelSEOSharedTask revokes even an active intent's claim in the same
// transaction as the terminal state. The stable site/task mapping is retained.
func (d *DB) CancelSEOSharedTask(ctx context.Context, siteID, id string) (SEOTerminalState, error) {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return SEOTerminalState{}, err
	}
	defer tx.Rollback()
	state := SEOTerminalState{Status: "failed"}
	var expID, intentID, sharedID int64
	var kind string
	err = tx.QueryRowContext(ctx, `UPDATE public.tasks task
SET status='failed', end_reason='cancelled', paused=false, paused_at=NULL,
    queued=false, queued_at=NULL, queue_mode='', completed_at=now()
FROM seo.tasks seo
WHERE seo.site_id=$1 AND seo.id=$2 AND task.id=seo.shared_task_id AND task.task_domain='seo'
AND task.deleted_at IS NULL AND task.archived_at IS NULL AND task.status NOT IN ('done','failed','timeout')
RETURNING task.exploration_id, seo.shared_intent_id, task.completed_at, task.id, seo.kind`, siteID, id).
		Scan(&expID, &intentID, &state.CompletedAt, &sharedID, &kind)
	if errors.Is(err, sql.ErrNoRows) {
		return SEOTerminalState{}, ErrSEOTaskInactive
	}
	if err != nil {
		return SEOTerminalState{}, err
	}
	if kind == SEOWorkflowKind {
		if err := stopSEOWorkflowStages(ctx, tx, sharedID, expID, "cancelled"); err != nil {
			return SEOTerminalState{}, err
		}
		return state, tx.Commit()
	}
	_, err = tx.ExecContext(ctx, `UPDATE public.exploration_nodes
SET state='stopped', owner=NULL, unclaim_token=NULL, last_heartbeat_at=NULL, completed_at=now(), content_version=content_version+1
WHERE id=$1 AND exploration_id=$2 AND kind='intent' AND state IN ('open','running')`, intentID, expID)
	if err != nil {
		return SEOTerminalState{}, err
	}
	return state, tx.Commit()
}
