package server

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/db"
	actool "github.com/Autumn-27/norma/tool"
	"github.com/google/uuid"
)

func seoWorkflowToolKeys(role string) []string {
	switch role {
	case db.SEOMasterRole:
		return []string{seoReadProfile}
	case db.SEOPlanningRole:
		return []string{seoReadProfile, seoReadPages, seoReadMCP}
	case db.SEOResearchRole:
		return []string{seoReadProfile, seoReadPages, seoReadGSC, seoReadMCP, seoReadSERP}
	case db.SEOKeywordRole:
		return []string{seoReadPages, seoReadGSC, seoReadMarket}
	case db.SEOTechnicalRole:
		return []string{seoReadPages, seoReadMCP}
	case db.SEOContentRole:
		return []string{seoReadEditorial, seoReadGSC}
	case db.SEOOnPageRole, db.SEOImageRole:
		return []string{seoReadEditorial}
	case db.SEOInternalLinkRole:
		return []string{seoReadLinks}
	case db.SEOWordPressRole:
		return []string{seoReadWordPress}
	default:
		return nil
	}
}

func seoToolRoles(tool string) []string {
	var roles []string
	for _, seed := range seoAgents {
		if slices.Contains(seoWorkflowToolKeys(seed.Key), tool) {
			roles = append(roles, seed.Key)
		}
	}
	return roles
}

func (r *seoRegistry) workflowAgent(ctx context.Context, role string) (*db.Agent, []string, error) {
	for _, seed := range seoAgents {
		if seed.Key != role || !seed.Enabled {
			continue
		}
		a, err := r.pg.SEOAgent(ctx, role)
		if err == nil && a != nil && a.Enabled && a.Role == seed.Role {
			return a, seed.Skills, nil
		}
		break
	}
	return nil, nil, errSEOPlanningRegistry
}

func (r *seoRegistry) workflowInputs(ctx context.Context, stage db.SEOClaimedWorkflowStage) (db.SEOWorkflowInput, error) {
	input := db.SEOWorkflowInput{SEOTaskDetails: stage.SEOTaskDetails, Definition: stage.Definition}
	editorial := db.IsSEOEditorialContract(stage.Definition.ContractVersion)
	topicStage := db.IsSEOTopicStage(stage.Type)
	templateStage := db.IsSEOTemplateCandidateStage(stage.Type)
	if !editorial {
		input.Scope.Paths = stage.Definition.Paths
	}
	a, allowedSkills, err := r.workflowAgent(ctx, stage.Role)
	if err != nil {
		return input, err
	}
	if stage.Role == db.SEOContentRole && !editorial && !templateStage {
		allowedSkills = []string{"content-brief"}
	}
	loaded, err := loadSkillsConfined(r.skillDir)
	if err != nil {
		return input, errSEOPlanningRegistry
	}
	visible, err := r.skillsFor(a, allowedSkills, loaded)
	if err != nil || len(visible.List()) == 0 {
		return input, errSEOPlanningRegistry
	}
	if stage.Type == "master" || stage.Type == "plan" {
		for role := range stage.Models {
			if db.SEOSpecialistRole(role) {
				if _, _, err := r.workflowAgent(ctx, role); err == nil {
					input.Roles = append(input.Roles, role)
				}
			}
		}
	}
	if stage.Type == "plan" && stage.Generation == 1 {
		for _, previous := range stage.Previous {
			if previous.Type == "master" && previous.Output != nil {
				var master workflowMasterResult
				if err := json.Unmarshal(previous.Output.Result, &master); err != nil {
					return input, err
				}
				input.Roles = slices.DeleteFunc(input.Roles, func(role string) bool { return !slices.Contains(master.Roles, role) })
			}
		}
	}
	if (stage.Type == "master" || stage.Type == "plan") && len(input.Roles) == 0 {
		return input, errSEOPlanningRegistry
	}
	slices.Sort(input.Roles)
	if !topicStage && (!editorial || stage.Type == "write") {
		input.Context, err = workflowPriorResults(stage.Previous, input.Scope.Paths)
		if err != nil {
			return input, err
		}
	}
	search, err := r.pg.FrozenSEOSearchEvidence(ctx, stage.SiteID, stage.TaskID)
	if err != nil {
		return input, err
	}
	switch {
	case editorial || topicStage || templateStage:
		// Editorial and topic contracts already carry their own frozen evidence.
	case stage.Role == db.SEOMasterRole || stage.Role == db.SEOPlanningRole:
		input.Search = db.SummarizeSEOSearchEvidence(search, input.Scope, 2600)
	case stage.Role == db.SEOResearchRole || stage.Role == db.SEOKeywordRole:
		input.Search = db.SummarizeSEOSearchEvidence(search, input.Scope, 1200)
	}
	readers := r.workflowReaders(stage, input.Scope, a.ID)
	for kind, data := range db.SEOSearchToolReads(search, input.Scope) {
		key := map[string]string{"gsc": seoReadGSC, "market": seoReadMarket, "serp": seoReadSERP, "pages": seoReadPages}[kind]
		if key != "" {
			readers[key] = func(context.Context) (any, error) { return data, nil }
		}
	}
	ri := agent.RunInfo{TaskID: stage.SharedTaskID, ExplorationID: stage.Exploration, IntentID: stage.Intent}
	ctx = agent.WithRunInfo(ctx, ri)
	allowed := seoWorkflowToolKeys(a.Key)
	if topicStage {
		input.Topic, err = r.topicWorkflowInput(ctx, stage)
		if err != nil {
			return input, err
		}
		allowed, input.Search = nil, nil
	}
	if templateStage {
		input.Template, err = r.pg.BuildSEOTemplateCandidateInput(ctx, stage)
		if err != nil {
			return input, err
		}
		allowed = nil
	}
	if editorial {
		input.Editorial, err = r.pg.BuildSEOEditorialInput(ctx, stage)
		if err != nil {
			return input, err
		}
		allowed = nil
	}
	evidenceLimit := 3500
	if stage.Definition.ContractVersion == db.SEOSpecialistContractVersion {
		// Leave room for the stage contract, goal and completion. Keep valid
		// rows from large captures so one long page cannot mask all coverage.
		available := int(stage.Budget.StageTokens) - 2200 - len(input.Context)
		evidenceLimit = min(1800, max(480, available/max(1, len(allowed))))
	} else if stage.Role == db.SEOResearchRole {
		allowed = slices.DeleteFunc(allowed, func(key string) bool { return key == seoReadSERP })
	}
	var base []actool.CoreTool
	for _, contract := range seoTools {
		if slices.Contains(allowed, contract.Key) && readers[contract.Key] != nil {
			base = append(base, r.readTool(contract, a.Key, ri, readers[contract.Key]))
		}
	}

	ctx = agent.WithScopedToolAssembly(ctx, func(_ context.Context, _ string) ([]actool.CoreTool, agent.DeferredInfo, func()) {
		return []actool.CoreTool{meterSkillTool(visible.Tool(), r.pg, visible, a.Key, ri)}, agent.DeferredInfo{}, nil
	}, func(_ context.Context, key string, all []actool.CoreTool) []actool.CoreTool {
		return slices.DeleteFunc(all, func(t actool.CoreTool) bool {
			return t.Name() != "Skill" && (!slices.Contains(allowed, t.Name()) || !r.toolBound(t.Name(), key))
		})
	})
	tools, _, cleanup := agent.AugmentTools(ctx, a.Key, base)
	defer cleanup()

	input.Skills = map[string]string{}
	called := map[string]bool{}
	tc := &actool.ToolContext{AgentID: a.Key, MaxOutputChars: 4096}
	for _, tool := range tools {
		if tool.Name() == "Skill" {
			for _, spec := range visible.List() {
				arg, _ := json.Marshal(map[string]string{"name": spec.Name})
				value, err := tool.Call(ctx, arg, tc)
				if err == nil && !value.IsError && len(value.Extra) == 1 {
					doc := value.Extra[0].Text()
					if len(doc) <= 4096 {
						input.Skills[spec.Name] = doc
					}
				}
			}
			continue
		}
		called[tool.Name()] = true
		started := time.Now().UTC()
		value, err := tool.Call(ctx, json.RawMessage("{}"), tc)
		item := db.SEOWorkflowTool{Name: tool.Name(), Status: "unavailable"}
		raw := bytes.TrimSpace([]byte(value.Flatten()))
		if err == nil && !value.IsError && json.Valid(raw) {
			switch {
			case bytes.Equal(raw, []byte("[]")):
				item.Status = "no_observations"
			default:
				data, partial := boundedWorkflowEvidence(raw, evidenceLimit)
				if len(data) == 0 {
					item.Status = "input_limit"
					break
				}
				item.Status, item.ID, item.Data, item.Partial = "observed", uuid.NewString(), data, partial
				item.Paths = workflowEvidencePaths(item.Name, data, input.Scope)
				if item.Name != seoReadProfile && len(item.Paths) == 0 {
					item = db.SEOWorkflowTool{Name: item.Name, Status: "no_observations"}
				}
			}
		}
		if err := r.pg.RecordSEOToolResult(ctx, ri.TaskID, ri.IntentID, item.Name, item.Status, started); err != nil {
			return input, err
		}
		input.Tools = append(input.Tools, item)
	}
	for _, name := range allowed {
		if !called[name] {
			input.Tools = append(input.Tools, db.SEOWorkflowTool{Name: name, Status: "unavailable"})
		}
	}
	if len(input.Skills) == 0 {
		return input, errSEOPlanningRegistry
	}
	return input, nil
}

func boundedWorkflowEvidence(raw json.RawMessage, limit int) (json.RawMessage, bool) {
	if len(raw) <= limit {
		return raw, false
	}
	var rows []json.RawMessage
	if len(raw) == 0 || raw[0] != '[' || json.Unmarshal(raw, &rows) != nil {
		return nil, true
	}
	payload := []byte{'['}
	for _, row := range rows {
		extra := 1
		if len(payload) > 1 {
			extra++
		}
		if len(payload)+len(row)+extra > limit {
			continue
		}
		if len(payload) > 1 {
			payload = append(payload, ',')
		}
		payload = append(payload, row...)
	}
	if len(payload) == 1 {
		return nil, true
	}
	return append(payload, ']'), true
}

func workflowEvidencePaths(name string, raw json.RawMessage, scope db.SEOTaskScope) []string {
	rows := workflowEvidenceRows(name, raw)
	var observed []string
	for _, path := range scope.Paths {
		for _, row := range rows {
			if row.matches(scope.Origin, path) {
				observed = append(observed, path)
				break
			}
		}
	}
	return observed
}

func (r *seoRegistry) workflowReaders(stage db.SEOClaimedWorkflowStage, scope db.SEOTaskScope, agentID int64) map[string]func(context.Context) (any, error) {
	return map[string]func(context.Context) (any, error){
		seoReadProfile: func(ctx context.Context) (any, error) {
			return r.pg.SEOPlanningProfile(ctx, stage.SiteID, scope.Origin, stage.SiteProfileVersion)
		},
		seoReadPages: func(ctx context.Context) (any, error) {
			return r.pg.SEOWorkflowPageSignals(ctx, stage.SiteID, scope, stage.SEOTaskStage.CreatedAt)
		},
		seoReadGSC: func(ctx context.Context) (any, error) {
			return r.pg.SEOWorkflowSearchConsole(ctx, stage.SiteID, scope, stage.SEOTaskStage.CreatedAt)
		},
		seoReadMarket: func(ctx context.Context) (any, error) {
			return r.pg.SEOWorkflowKeywordMetrics(ctx, stage.SiteID, stage.SiteProfileVersion, scope, stage.SEOTaskStage.CreatedAt)
		},
		seoReadSERP: func(ctx context.Context) (any, error) {
			return r.pg.SEOWorkflowSERP(ctx, stage.SiteID, stage.SiteProfileVersion, scope, stage.SEOTaskStage.CreatedAt)
		},
		seoReadEditorial: func(ctx context.Context) (any, error) {
			return r.pg.SEOWorkflowEditorial(ctx, stage.SiteID, scope, stage.SEOTaskStage.CreatedAt)
		},
		seoReadLinks: func(ctx context.Context) (any, error) {
			return r.pg.SEOWorkflowLinks(ctx, stage.SiteID, scope, stage.SEOTaskStage.CreatedAt)
		},
		seoReadWordPress: func(ctx context.Context) (any, error) {
			return r.pg.SEOWorkflowWordPress(ctx, stage.SiteID, scope, stage.SEOTaskStage.CreatedAt)
		},
		seoReadMCP: func(ctx context.Context) (any, error) {
			m, err := r.pg.SEOMCP(ctx, stage.SiteID, seoMCPSummaryTool, false)
			if err != nil || m == nil || !m.Enabled || !m.Approved {
				return nil, db.ErrSEOTaskInactive
			}
			visible, err := r.pg.SEOMCPVisible(ctx, agentID, m.ID, seoMCPToolName(m.Name))
			if err != nil || !visible {
				return nil, db.ErrSEOTaskInactive
			}
			approved := stage.SEOTaskStage
			approved.Scope = scope
			summary, err := r.readMCPSummary(ctx, m, approved)
			if err == nil && len(summary.Pages) == 0 {
				return []string{}, nil
			}
			return summary, err
		},
	}
}
