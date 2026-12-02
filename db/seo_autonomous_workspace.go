package db

type SEOAutonomousProposalRow struct {
	ProposalID string `json:"proposal_id"`
	TaskID     string `json:"task_id"`
	TargetPath string `json:"target_path"`
	Mode       string `json:"mode"`
	State      string `json:"state"`
	EndReason  string `json:"end_reason,omitempty"`
}

type SEOAutonomousProfileBinding struct {
	Role      string `json:"role"`
	ProfileID int64  `json:"profile_id"`
	Name      string `json:"name"`
	Model     string `json:"model"`
	Provider  string `json:"provider"`
}

type SEOAutonomousWorkspace struct {
	Policy      *SEOAutonomousPolicy          `json:"policy"`
	ImagePolicy *SEOImagePolicy               `json:"image_policy,omitempty"`
	ImagePaths  []string                      `json:"image_policy_paths,omitempty"`
	Profiles    []SEOAutonomousProfileBinding `json:"profiles"`
	Proposals   []SEOAutonomousProposalRow    `json:"proposals"`
	CanManage   bool                          `json:"can_manage"`
}

type SEOAutonomousProposal struct {
	Run      *SEOContentRun           `json:"run"`
	Task     SEOAutonomousProposalRow `json:"task"`
	Stages   []SEOWorkflowStage       `json:"stages"`
	Sources  []SEOEditorialSource     `json:"sources,omitempty"`
	Approval *SEOAutonomousApproval   `json:"approval,omitempty"`
	Usage    SEOWorkflowUsage         `json:"usage"`
	Images   []SEOImageProgress       `json:"images,omitempty"`
}

func (x *SEOBridgeTx) AutonomousWorkspace(canManage, showModels bool) (SEOAutonomousWorkspace, error) {
	view := SEOAutonomousWorkspace{CanManage: canManage, Profiles: []SEOAutonomousProfileBinding{}, Proposals: []SEOAutonomousProposalRow{}}
	var err error
	view.Policy, err = x.AutonomousPolicy()
	if err != nil {
		return view, err
	}
	release, err := x.ReleasePolicy()
	if err != nil {
		return view, err
	}
	if release != nil && release.Enabled {
		view.ImagePolicy = release.Images
		if release.Images != nil {
			view.ImagePaths = release.Paths
		}
	}
	rows, err := x.q.QueryContext(x.ctx, `SELECT run.proposal_id,run.task_id,run.target_path,run.record->>'mode',seo.state,task.end_reason
FROM seo.autonomous_content_runs run JOIN seo.tasks seo ON (seo.site_id,seo.id)=(run.site_id,run.task_id)
JOIN public.tasks task ON task.id=seo.shared_task_id WHERE run.site_id=$1 AND task.deleted_at IS NULL
ORDER BY run.created_at DESC,run.proposal_id LIMIT 30`, x.Site.ID)
	if err != nil {
		return view, err
	}
	for rows.Next() {
		var row SEOAutonomousProposalRow
		if err := rows.Scan(&row.ProposalID, &row.TaskID, &row.TargetPath, &row.Mode, &row.State, &row.EndReason); err != nil {
			rows.Close()
			return view, err
		}
		view.Proposals = append(view.Proposals, row)
	}
	err = rows.Err()
	rows.Close()
	if err != nil || !showModels {
		return view, err
	}
	rows, err = x.q.QueryContext(x.ctx, `SELECT binding.role_key,profile.id,profile.name,profile.model,profile.format
FROM seo.llm_role_bindings binding JOIN public.llm_profiles profile ON profile.id=binding.primary_profile_id
WHERE binding.role_key=ANY($1::text[]) AND profile.seo_revoked_at IS NULL ORDER BY binding.role_key`,
		append(append([]string{}, seoContentRoles...), SEOImageGenRole, SEOVisualQARole))
	if err != nil {
		return view, err
	}
	defer rows.Close()
	for rows.Next() {
		var binding SEOAutonomousProfileBinding
		if err := rows.Scan(&binding.Role, &binding.ProfileID, &binding.Name, &binding.Model, &binding.Provider); err != nil {
			return view, err
		}
		view.Profiles = append(view.Profiles, binding)
	}
	return view, rows.Err()
}

func (x *SEOBridgeTx) AutonomousProposal(id string, showModels bool) (SEOAutonomousProposal, error) {
	var proposal SEOAutonomousProposal
	run, err := readSEOContentRun(x.ctx, x.q, x.Site.ID, id)
	if err != nil {
		return proposal, err
	}
	proposal.Run = run
	proposal.Task = SEOAutonomousProposalRow{ProposalID: id, TaskID: run.TaskID, TargetPath: run.TargetPath, Mode: run.Mode}
	err = x.q.QueryRowContext(x.ctx, `SELECT seo.state,task.end_reason FROM seo.tasks seo JOIN public.tasks task ON task.id=seo.shared_task_id
WHERE seo.site_id=$1 AND seo.id=$2 AND task.deleted_at IS NULL`, run.SiteID, run.TaskID).Scan(&proposal.Task.State, &proposal.Task.EndReason)
	if err != nil {
		return proposal, err
	}
	rows, err := x.q.QueryContext(x.ctx, `SELECT `+workflowStageColumns+` FROM seo.task_stages stage
WHERE stage.site_id=$1 AND stage.seo_task_id=$2 ORDER BY stage.created_at,stage.stage_key,stage.revision`, run.SiteID, run.TaskID)
	if err != nil {
		return proposal, err
	}
	for rows.Next() {
		stage, input, err := scanSEOWorkflowStage(rows)
		if err != nil {
			rows.Close()
			return proposal, err
		}
		if stage.Output != nil {
			usage := stage.Output.Usage
			proposal.Usage.InputTokens += usage.InputTokens
			proposal.Usage.OutputTokens += usage.OutputTokens
			proposal.Usage.CacheReadTokens += usage.CacheReadTokens
			proposal.Usage.CacheWriteTokens += usage.CacheWriteTokens
			if usage.CostEUR != nil {
				if proposal.Usage.CostEUR == nil {
					proposal.Usage.CostEUR = new(float64)
				}
				*proposal.Usage.CostEUR += *usage.CostEUR
			}
		}
		if stage.Definition.ProposalRevision == 0 && stage.Type != SEOImageStage && !(run.HasImagePlan() && stage.Type == SEOReleaseStage) {
			continue
		}
		if stage.Type == "write" && input != nil && input.Editorial != nil {
			proposal.Sources = input.Editorial.Sources
		}
		if !showModels {
			stage.Model, stage.Dispatch = nil, nil
		}
		proposal.Stages = append(proposal.Stages, stage)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return proposal, err
	}
	proposal.Approval, err = x.autonomousApproval(run)
	if err == nil && run.HasImagePlan() {
		proposal.Images, err = x.proposalImageProgress(run)
	}
	if err == nil && !showModels && proposal.Approval != nil {
		a := proposal.Approval
		a.WriterModel, a.ReviewerModel, a.FinalModel = SEOPerformedContentModel{}, SEOPerformedContentModel{}, SEOPerformedContentModel{}
		a.RepairModels = nil
		a.RepairModel = nil
	}
	return proposal, err
}
