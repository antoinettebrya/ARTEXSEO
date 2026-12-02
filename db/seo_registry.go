package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

type SEOAgentSeed struct {
	Key, Name, Description, Role string
	Skills                       []string
	Enabled                      bool
}

// SeedSEOAgent installs a managed role and its default skill visibility in the
// shared registry. A legacy row with the same key keeps its original domain.
func (d *DB) SeedSEOAgent(ctx context.Context, seed SEOAgentSeed) error {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO public.agents
(key, name, description, role, agent_domain, builtin, enabled, max_turns, run_seconds)
VALUES ($1, $2, $3, $4, 'seo', true, $5, 1, 60)
ON CONFLICT (key) DO NOTHING`, seed.Key, seed.Name, seed.Description, seed.Role, seed.Enabled); err != nil {
		return err
	}
	var id int64
	err = tx.QueryRowContext(ctx, `SELECT id FROM public.agents WHERE key=$1 AND agent_domain='seo' AND role=$2`, seed.Key, seed.Role).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return tx.Commit()
	}
	if err != nil {
		return err
	}
	for _, name := range seed.Skills {
		if _, err := tx.ExecContext(ctx, `INSERT INTO public.agent_skill_visibility(agent_id, skill_name)
VALUES ($1, $2) ON CONFLICT DO NOTHING`, id, name); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (d *DB) SEOAgent(ctx context.Context, key string) (*Agent, error) {
	a, err := scanAgent(d.QueryRowContext(ctx, `SELECT `+agentCols+` FROM public.agents
WHERE key=$1 AND agent_domain='seo' AND builtin AND NOT interactive_shell AND NOT web_search`, key))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return a, err
}

type SEOPageEvidence struct {
	Path       string    `json:"path"`
	VersionID  string    `json:"version_id"`
	ObservedAt time.Time `json:"observed_at"`
}

// SEOPageEvidenceAt reads version references from the task's site and frozen
// paths. Later captures remain available to future tasks.
func (d *DB) SEOPageEvidenceAt(ctx context.Context, site, origin string, paths []string, at time.Time) ([]SEOPageEvidence, error) {
	rows, err := d.QueryContext(ctx, `SELECT scope.path, v.id, v.created_at
FROM unnest($3::text[]) WITH ORDINALITY AS scope(path, position)
JOIN seo.pages p ON p.site_id=$1 AND p.url_key=$2 || scope.path
JOIN LATERAL (
    SELECT id, created_at FROM seo.page_versions
    WHERE site_id=$1 AND page_id=p.id AND created_at<=$4 ORDER BY created_at DESC,id DESC LIMIT 1
) v ON true ORDER BY scope.position`, site, origin, paths, at)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SEOPageEvidence{}
	for rows.Next() {
		var page SEOPageEvidence
		if err := rows.Scan(&page.Path, &page.VersionID, &page.ObservedAt); err != nil {
			return nil, err
		}
		out = append(out, page)
	}
	return out, rows.Err()
}

// RecordSEOToolResult attaches the outcome to the original site/task audit
// record. The shared tool usage ledger records the invocation separately.
func (d *DB) RecordSEOToolResult(ctx context.Context, sharedTask, intent int64, name, state string, started time.Time) error {
	_, err := d.ExecContext(ctx, `INSERT INTO seo.tool_invocations(id, site_id, task_id, started_at, record)
SELECT gen_random_uuid()::text, site_id, id, $5,
       jsonb_build_object('tool_key', $3::text, 'status', $4::text, 'shared_intent_id', $2::bigint)
FROM seo.tasks seo WHERE seo.shared_task_id=$1 AND (
    seo.kind='analysis' AND seo.shared_intent_id=$2 OR
    seo.kind='workflow' AND EXISTS (SELECT 1 FROM seo.task_stages stage
        WHERE stage.shared_task_id=$1 AND stage.shared_intent_id=$2 AND stage.current_attempt)
)`, sharedTask, intent, name, state, started)
	return err
}

type SEOSiteMCP struct {
	MCPServer
	Revision int64
	Approved bool
}

// SEOMCP finds one typed, site-owned connection. It never scans or decrypts
// other sites' credentials or legacy MCP server rows.
func (d *DB) SEOMCP(ctx context.Context, site, toolName string, withSecret bool) (*SEOSiteMCP, error) {
	var m SEOSiteMCP
	var env []byte
	err := d.QueryRowContext(ctx, `SELECT m.id, m.name, m.transport, COALESCE(m.url,''), m.enabled, m.insecure,
       m.timeout_seconds, m.last_connect_at, m.last_connect_ok, m.seo_revision,
       CASE WHEN $3 THEN m.env ELSE '{}'::jsonb END,
       EXISTS(SELECT 1 FROM public.mcp_tools_cache c
              WHERE c.server_id=m.id AND c.tool_name='mcp__' || m.name || '__' || $2)
FROM public.mcp_servers m WHERE m.seo_site_id=$1`, site, toolName, withSecret).Scan(
		&m.ID, &m.Name, &m.Transport, &m.URL, &m.Enabled, &m.Insecure, &m.TimeoutSeconds,
		&m.LastConnectAt, &m.LastConnectOK, &m.Revision, &env, &m.Approved)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if withSecret {
		plain, err := openSecret(colMCPEnv, string(env))
		if err != nil {
			return nil, err
		}
		m.Env = json.RawMessage(plain)
	}
	return &m, nil
}

// SaveSEOMCP updates the site's shared MCP record and invalidates discovery in
// the same transaction. An omitted token is retained only for the exact URL.
func (d *DB) SaveSEOMCP(ctx context.Context, site, origin, name, endpoint, toolName string, enabled bool, token *string) error {
	headers := map[string]string{}
	if token != nil && *token != "" {
		headers["Authorization"] = "Bearer " + *token
	}
	content, err := json.Marshal(headers)
	if err != nil {
		return err
	}
	secret, err := sealSecret(colMCPEnv, string(content))
	if err != nil {
		return err
	}
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var id int64
	err = tx.QueryRowContext(ctx, `INSERT INTO public.mcp_servers AS m
(name, transport, env, url, enabled, timeout_seconds, seo_site_id, seo_revision)
SELECT $3, 'http', $5, $4, $6, 5, id, 1 FROM seo.sites WHERE id=$1 AND origin=$2 AND status='active'
ON CONFLICT (seo_site_id) DO UPDATE SET
  url=EXCLUDED.url, enabled=EXCLUDED.enabled, updated_at=now(), seo_revision=m.seo_revision+1,
  env=CASE WHEN NOT $7 AND m.url=EXCLUDED.url THEN m.env ELSE EXCLUDED.env END,
  last_connect_at=NULL, last_connect_ok=NULL, last_connect_err=NULL
RETURNING id`, site, origin, name, endpoint, secret, enabled, token != nil).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrSEOTaskInactive
	}
	if err != nil {
		return err
	}
	if err := replaceMCPTools(ctx, tx, id, nil); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO public.agent_visibility(agent_id, resource_kind, resource_id, mcp_tool_name, enabled)
SELECT id, 'mcp', $1, 'mcp__' || (SELECT name FROM public.mcp_servers WHERE id=$1) || '__' || $2, true
FROM public.agents WHERE key=$3 AND agent_domain='seo'
ON CONFLICT (agent_id, resource_kind, resource_id, mcp_tool_name) DO NOTHING`, id, toolName, SEOPlanningRole)
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (d *DB) SEOMCPVisible(ctx context.Context, agentID, serverID int64, tool string) (bool, error) {
	var visible bool
	err := d.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM public.agent_visibility
WHERE agent_id=$1 AND resource_id=$2 AND resource_kind='mcp' AND mcp_tool_name=$3 AND enabled)`, agentID, serverID, tool).Scan(&visible)
	return visible, err
}

// SaveSEOMCPDiscovery discards a response obtained for a superseded connection.
func (d *DB) SaveSEOMCPDiscovery(ctx context.Context, m *SEOSiteMCP, tools []MCPTool, failure string) error {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var id int64
	err = tx.QueryRowContext(ctx, `UPDATE public.mcp_servers
SET last_connect_at=now(), last_connect_ok=$3, last_connect_err=NULLIF($4,'')
WHERE id=$1 AND seo_site_id IS NOT NULL AND seo_revision=$2 AND enabled RETURNING id`,
		m.ID, m.Revision, failure == "", failure).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrSEOTaskInactive
	}
	if err != nil {
		return err
	}
	if err := replaceMCPTools(ctx, tx, id, tools); err != nil {
		return err
	}
	return tx.Commit()
}
