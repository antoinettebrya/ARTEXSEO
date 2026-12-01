CREATE FUNCTION seo.validate_approval_reapproval() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    parent seo.approvals%ROWTYPE;
    child seo.approvals%ROWTYPE;
BEGIN
    SELECT * INTO parent FROM seo.approvals WHERE (site_id,id)=(NEW.site_id,NEW.supersedes_approval_id);
    SELECT * INTO child FROM seo.approvals WHERE (site_id,id)=(NEW.site_id,NEW.approval_id);
    IF ((parent.status,parent.version,parent.proposal_content_hash)=(NEW.parent_status,NEW.parent_version,NEW.parent_content_hash)
        AND (child.proposal_type,child.proposal_id)=(parent.proposal_type,parent.proposal_id)
        AND child.status='pending' AND child.version=1 AND child.execution_status='not_started'
        AND child.record->'requester'->>'kind'='account'
        AND child.qa_task_id<>parent.qa_task_id AND child.qa_stage_id<>parent.qa_stage_id
        AND (child.record->'qa_binding'->>'qa_created_at')::timestamptz>(parent.record->'qa_binding'->>'qa_created_at')::timestamptz) IS NOT TRUE THEN
        RAISE EXCEPTION 'SEO reapproval requires the terminal parent and new QA for the same proposal' USING ERRCODE='55000';
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER approval_reapproval_guard BEFORE INSERT ON seo.approval_reapprovals
    FOR EACH ROW EXECUTE FUNCTION seo.validate_approval_reapproval();
