package server

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"path/filepath"
	"slices"
	"time"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/norma/skill"
	actool "github.com/Autumn-27/norma/tool"
)

const (
	seoPlanningSkill = "seo-task-planning"
	seoReadProfile   = "seo_read_site_profile"
	seoReadPages     = "seo_read_page_versions"
	seoReadMCP       = "seo_read_mcp_summary"
	seoReadGSC       = "seo_read_workflow_gsc"
	seoReadMarket    = "seo_read_workflow_market"
	seoReadSERP      = "seo_read_workflow_serp"
	seoReadEditorial = "seo_read_workflow_editorial"
	seoReadLinks     = "seo_read_workflow_links"
	seoReadWordPress = "seo_read_workflow_wordpress"
)

var seoAgents = []db.SEOAgentSeed{
	{Key: db.SEOImageGenRole, Name: "SEO 图片生成", Role: "worker", Description: "按已审核计划生成受控图片资产。", Skills: []string{"image-brief"}, Enabled: true},
	{Key: db.SEOVisualQARole, Name: "SEO 独立视觉审核", Role: "worker", Description: "独立审核最终净化图片与文本说明。", Skills: []string{"seo-quality-assurance"}, Enabled: true},
	{Key: db.SEOMasterRole, Name: "SEO Master", Role: "main", Description: "Coordinate scoped objectives, evidence and independent review.", Skills: []string{seoPlanningSkill}, Enabled: true},
	{Key: "seo_goal_analyzer", Name: "SEO Goal Analyst", Role: "goals", Description: "Translate goals into testable SEO objectives.", Skills: []string{"search-intent-analysis"}},
	{Key: db.SEOPlanningRole, Name: "SEO Planner", Role: "planner", Description: "Prepare a read-only plan from the site's frozen scope and recorded evidence.", Skills: []string{seoPlanningSkill}, Enabled: true},
	{Key: db.SEOResearchRole, Name: "SEO Researcher", Role: "worker", Description: "Identify evidence and research gaps for the approved site.", Skills: []string{"keyword-research", "serp-analysis"}, Enabled: true},
	{Key: db.SEOKeywordRole, Name: "Keyword Researcher", Role: "worker", Description: "Assess query candidates and intent with attributed source data.", Skills: []string{"keyword-research", "search-intent-analysis"}, Enabled: true},
	{Key: db.SEOTechnicalRole, Name: "Technical SEO", Role: "worker", Description: "Review crawl and structured-data signals from permitted pages.", Skills: []string{"technical-seo-audit", "schema-analysis"}, Enabled: true},
	{Key: db.SEOContentRole, Name: "SEO Content", Role: "worker", Description: "Prepare briefs and write scoped content drafts.", Skills: []string{"content-brief", "content-writing", "content-refresh"}, Enabled: true},
	{Key: db.SEOOnPageRole, Name: "On-page SEO", Role: "worker", Description: "Recommend changes to captured titles, descriptions and headings.", Skills: []string{"technical-seo-audit", "content-refresh"}, Enabled: true},
	{Key: db.SEOInternalLinkRole, Name: "Internal Linking", Role: "worker", Description: "Recommend links between captured, approved pages.", Skills: []string{"internal-link-analysis"}, Enabled: true},
	{Key: db.SEOImageRole, Name: "SEO Image Briefs", Role: "worker", Description: "Prepare image requirements and accessibility guidance.", Skills: []string{"image-brief"}, Enabled: true},
	{Key: db.SEOWordPressRole, Name: "WordPress SEO", Role: "worker", Description: "Assess recorded Bridge capabilities and object versions for review.", Skills: []string{"wordpress-content-operations"}, Enabled: true},
	{Key: db.SEOReviewerRole, Name: "Independent SEO QA", Role: "worker", Description: "Review evidence and proposed changes independently.", Skills: []string{"seo-quality-assurance"}, Enabled: true},
	{Key: db.SEORepairerRole, Name: "SEO Content Repair", Role: "worker", Description: "Repair blocking issues in a new draft revision.", Skills: []string{"content-refresh"}, Enabled: true},
	{Key: db.SEOFinalQARole, Name: "Final SEO QA", Role: "worker", Description: "Independently assess the full final draft and source evidence.", Skills: []string{"seo-quality-assurance"}, Enabled: true},
}

type seoToolContract struct {
	Key     string `json:"key"`
	Summary string `json:"description"`
	Output  string `json:"output"`
	Source  string `json:"source"`
	Timeout int    `json:"timeout_seconds"`
}

var seoTools = []seoToolContract{
	{seoReadProfile, "Read the task's frozen site-profile metadata.", "Profile version, market and language.", "seo.site_profile_versions", 3},
	{seoReadPages, "Read captured versions of the task's approved paths.", "Path, version ID and capture timestamp.", "seo.page_versions", 3},
	{seoReadMCP, "Read page status from the site's approved MCP connection.", "Site, origin and approved page status codes.", "Site MCP", 8},
	{seoReadGSC, "Read archived Search Console query observations for the stage paths.", "Version, date range and measured query metrics.", "seo.gsc_versions", 3},
	{seoReadMarket, "Read authorized archived keyword metrics for queries observed on the stage paths.", "Version, observation time and measured search volume.", "seo.market_versions", 3},
	{seoReadSERP, "Read archived search-result observations for queries on the stage paths.", "Version, date, query and captured search-result features.", "seo.market_versions", 3},
	{seoReadEditorial, "Read captured editorial and image signals for the stage paths.", "Page version, title, description, heading and image coverage.", "seo.page_versions", 3},
	{seoReadLinks, "Read captured links between the stage's approved pages.", "Page versions, headings and already-observed scoped targets.", "seo.page_versions", 3},
	{seoReadWordPress, "Read recorded Bridge capabilities and object versions for the stage paths.", "Connection revision, verification time and scoped object evidence.", "seo.cms_capabilities / seo.cms_object_versions", 3},
}

func seoEmptyInputSchema() map[string]any {
	return map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false}
}

type seoRegistry struct {
	pg       *db.DB
	skillDir string
	connect  func(context.Context, *db.MCPServer) (mcpClient, error)
}

func (s *Server) prepareSEORegistry() error {
	if err := s.m.pg.MigrateSEOSharedTasks(s.ctx); err != nil {
		return err
	}
	r := &seoRegistry{pg: s.m.pg, skillDir: s.skillDir, connect: func(ctx context.Context, m *db.MCPServer) (mcpClient, error) {
		return connectMCP(ctx, m, s.execPriv)
	}}
	for _, spec := range seoAgents {
		if err := r.pg.SeedSEOAgent(s.ctx, spec); err != nil {
			return err
		}
	}
	input, _ := json.Marshal(seoEmptyInputSchema())
	for _, contract := range seoTools {
		keys, _ := json.Marshal(seoToolRoles(contract.Key))
		if err := r.pg.SeedTool(contract.Key, contract.Summary, input, keys); err != nil {
			return err
		}
	}
	s.engine.seoRegistry = r
	return nil
}

func (r *seoRegistry) skillsFor(a *db.Agent, allow []string, loaded *skill.Registry) (*skill.Registry, error) {
	names, err := r.pg.AgentSkillNames(a.ID)
	if err != nil {
		return nil, err
	}
	visible := skill.NewRegistry()
	for _, item := range loaded.List() {
		key := filepath.Base(item.Dir)
		if key == item.Name && slices.Contains(allow, key) && slices.Contains(names, key) &&
			len(item.MCPs) == 0 && len(item.Instructions) <= 4096 {
			visible.Add(item)
		}
	}
	return visible, nil
}

func (r *seoRegistry) toolBound(key, role string) bool {
	t, err := r.pg.GetTool(key)
	return err == nil && t != nil && t.System && t.Kind == "builtin" && t.Enabled && slices.Contains(t.Agents, role)
}

var errSEOPlanningRegistry = errors.New("SEO planner or required registry resources are unavailable")

type seoPlanningInputs struct {
	Profile json.RawMessage `json:"site_profile,omitempty"`
	Pages   json.RawMessage `json:"captured_pages,omitempty"`
	MCP     json.RawMessage `json:"mcp_observations,omitempty"`
}

func (r *seoRegistry) planningInputs(ctx context.Context, stage db.SEOTaskStage, ri agent.RunInfo) (string, seoPlanningInputs, error) {
	var evidence seoPlanningInputs
	a, err := r.pg.SEOAgent(ctx, db.SEOPlanningRole)
	if err != nil || a == nil || !a.Enabled || a.Role != "planner" {
		return "", evidence, errSEOPlanningRegistry
	}
	loaded, err := loadSkillsConfined(r.skillDir)
	if err != nil {
		return "", evidence, errSEOPlanningRegistry
	}
	visible, err := r.skillsFor(a, []string{seoPlanningSkill}, loaded)
	if err != nil {
		return "", evidence, errSEOPlanningRegistry
	}
	if _, ok := visible.Get(seoPlanningSkill); !ok {
		return "", evidence, errSEOPlanningRegistry
	}

	base := []actool.CoreTool{
		meterSkillTool(visible.Tool(), r.pg, visible, a.Key, ri),
		r.readTool(seoTools[0], a.Key, ri, func(ctx context.Context) (any, error) {
			return r.pg.SEOPlanningProfile(ctx, stage.SiteID, stage.Scope.Origin, stage.SiteProfileVersion)
		}),
		r.readTool(seoTools[1], a.Key, ri, func(ctx context.Context) (any, error) {
			return r.pg.SEOPageEvidenceAt(ctx, stage.SiteID, stage.Scope.Origin, stage.Scope.Paths, stage.CreatedAt)
		}),
	}
	m, err := r.pg.SEOMCP(ctx, stage.SiteID, seoMCPSummaryTool, true)
	if err == nil && m != nil && m.Enabled && m.Approved && validSEOEndpoint(stage.Scope.Origin, m.URL) {
		visible, err := r.pg.SEOMCPVisible(ctx, a.ID, m.ID, seoMCPToolName(m.Name))
		if err == nil && visible {
			base = append(base, r.readTool(seoTools[2], a.Key, ri, func(ctx context.Context) (any, error) {
				return r.readMCPSummary(ctx, m, stage)
			}))
		}
	}
	tools, _, closeTools := agent.AssembleTools(ctx, a.Key, base, nil, func(_ context.Context, role string, tools []actool.CoreTool) []actool.CoreTool {
		return slices.DeleteFunc(tools, func(tool actool.CoreTool) bool {
			switch tool.Name() {
			case "Skill":
				return false
			case seoReadProfile, seoReadPages, seoReadMCP:
				return !r.toolBound(tool.Name(), role)
			default:
				return true
			}
		})
	})
	defer closeTools()

	skillInput, _ := json.Marshal(map[string]string{"name": seoPlanningSkill})
	var instructions string
	callContext := &actool.ToolContext{AgentID: a.Key, MaxOutputChars: 4096}
	for _, tool := range tools {
		switch tool.Name() {
		case "Skill":
			result, err := tool.Call(ctx, skillInput, callContext)
			if err == nil && !result.IsError && len(result.Extra) == 1 {
				instructions = result.Extra[0].Text()
			}
		case seoReadProfile, seoReadPages, seoReadMCP:
			result, err := tool.Call(ctx, json.RawMessage("{}"), callContext)
			state := "failed"
			data := json.RawMessage(result.Flatten())
			if err == nil && !result.IsError && json.Valid(data) {
				state = "succeeded"
				switch tool.Name() {
				case seoReadProfile:
					evidence.Profile = data
				case seoReadPages:
					evidence.Pages = data
				case seoReadMCP:
					evidence.MCP = data
				}
			}
			if err := r.pg.RecordSEOToolResult(ctx, ri.TaskID, ri.IntentID, tool.Name(), state, time.Now().UTC()); err != nil && ctx.Err() == nil {
				log.Printf("[seo registry] record tool outcome for shared task %d: %v", ri.TaskID, err)
			}
		}
	}
	if instructions == "" || len(instructions) > 8192 || evidence.Profile == nil || evidence.Pages == nil {
		return "", seoPlanningInputs{}, errSEOPlanningRegistry
	}
	return instructions, evidence, nil
}

func (r *seoRegistry) readTool(spec seoToolContract, role string, ri agent.RunInfo, run func(context.Context) (any, error)) actool.CoreTool {
	tool := actool.Build(actool.Spec{
		Name: spec.Key, Description: spec.Summary, Schema: seoEmptyInputSchema(),
		ReadOnly: func(json.RawMessage) bool { return true },
		Run: func(ctx context.Context, input json.RawMessage, _ *actool.ToolContext) (actool.Result, error) {
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(input, &fields); err != nil || fields == nil || len(fields) != 0 {
				return actool.Errorf("SEO tools use the authorized task scope"), nil
			}
			ctx, cancel := context.WithTimeout(ctx, time.Duration(spec.Timeout)*time.Second)
			defer cancel()
			value, err := run(ctx)
			if err != nil {
				return actool.Errorf("SEO evidence is unavailable"), nil
			}
			payload, err := json.Marshal(value)
			if err != nil {
				return actool.Result{}, err
			}
			return actool.Text(string(payload)), nil
		},
	})
	return meterTool(tool, r.pg, spec.Key, role, ri)
}
