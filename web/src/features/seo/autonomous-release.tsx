"use client";

import { useEffect, useState, type FormEvent } from "react";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { t } from "@/i18n";
import { http } from "@/lib/api";
import { setVisibleInterval } from "@/lib/polling";

import { CreateRouteFields, type SEOCreateRule } from "./create-route-fields";
import { Notice } from "./records";
import { ImagePolicyFields, type SEOImagePolicy } from "./image-policy";
import { SEOLaunchReadiness } from "./launch-readiness";
import { pageCatalogStateLabel } from "./page-catalog";
import { sitePath, useSEORequest, type SEOSite } from "./session";

type ReleaseSettings = {
  auto_publish_enabled: boolean;
  seo_adapter?: "bridge_native";
  seo_adapter_version?: string;
  allowed_post_types: string[];
  allowed_paths: string[];
  create_rules?: SEOCreateRule[];
  create_permalink?: string;
  allowed_actions: string[];
  allowed_statuses: string[];
  max_daily_publishes: number;
  max_daily_updates: number;
  max_daily_operations: number;
  max_task_tokens: number;
  max_daily_tokens: number;
  max_daily_cost: number;
  ai_cost_mode?: "quality_completion" | "budget_limited";
  require_final_qa: boolean;
  require_independent_models: boolean;
  require_readback: boolean;
  rollback_if_unchanged: boolean;
  monitor_intervals_hours: number[];
  auto_replan_enabled: boolean;
  images?: SEOImagePolicy;
};

type ReleasePolicy = {
  revision: number;
  settings: Omit<ReleaseSettings, "monitor_intervals_hours"> & { monitor_intervals_hours: number[] | null };
};

export interface ReleaseEntry {
  operation_id: string;
  task_id: string;
  action: string;
  path: string;
  status: string;
  reason?: string;
  recovery?: ReleaseRecovery;
  public_page?: {
    body_status?: string;
    seo_head?: { title: string; title_count: number; description: string; description_count: number };
  };
  grant?: {
    approval_id: string;
    approval_version: number;
    policy_revision: number;
    expires_at: string;
    revoked_at?: string;
  };
  receipt?: { remote_object_id: number; remote_revision_id: number };
  readback?: {
    url: string; fields_hash: string; post_status: string; observed_at: string;
    page_optimization?: { status: string; write_succeeded: boolean; resolved?: string[]; remaining?: string[] };
  };
}

interface ReleaseRecovery {
  status: string;
  attempts: number;
  next_attempt_at?: string;
  last_error?: string;
}

export interface ReleaseMonitorEntry {
  operation_id: string;
  hours_after: number;
  observation_revision?: number;
  due_at: string;
  task_id?: string;
  next_task_id?: string;
  task_state?: string;
  recovery?: ReleaseRecovery;
  observation?: {
    status: string;
    observed_at: string;
    search_data_status?: string;
    public_page?: { http_status: number; final_url: string; title: string; noindex: boolean; sitemap: string };
  };
}

function RecoveryDetails({ recovery }: { recovery?: ReleaseRecovery }) {
  if (!recovery) return null;
  return <p className="flex flex-wrap gap-x-2 text-xs text-muted-foreground">
    <span>{t(recovery.status)}</span>
    <span>{t("Attempts {count}", { count: recovery.attempts })}</span>
    {recovery.next_attempt_at && <time dateTime={recovery.next_attempt_at}>
      {t("Next attempt")} {new Date(recovery.next_attempt_at).toLocaleString()}
    </time>}
    {recovery.last_error && <span>{t(recovery.last_error)}</span>}
  </p>;
}

interface ReleaseWorkspace {
  policy: ReleasePolicy | null;
  can_configure?: boolean;
  can_manage: boolean;
  pilot_configured: boolean;
  releases: ReleaseEntry[];
  monitoring: ReleaseMonitorEntry[];
}

const releaseActions = ["publish_owned_draft", "update_published_post"];
const releasePath = /^\/[a-z0-9]+(?:[a-z0-9-]*[a-z0-9])?(?:\/[a-z0-9]+(?:[a-z0-9-]*[a-z0-9])?)*\/?$/;
const defaults: ReleaseSettings = {
  auto_publish_enabled: false,
  allowed_post_types: ["post"], allowed_paths: [], allowed_actions: ["publish_owned_draft"], allowed_statuses: ["publish"],
  max_daily_publishes: 1, max_daily_updates: 1, max_daily_operations: 3, max_task_tokens: 200000, max_daily_tokens: 300000,
  max_daily_cost: 1000000, ai_cost_mode: "quality_completion", require_final_qa: true, require_independent_models: true, require_readback: true,
  rollback_if_unchanged: false, monitor_intervals_hours: [24, 168, 672], auto_replan_enabled: false,
};

const limits = [
  ["max_daily_publishes", "Daily publish limit", 0, 120],
  ["max_daily_updates", "Daily update limit", 0, 120],
  ["max_daily_operations", "Daily WordPress operation limit", 1, 120],
  ["max_task_tokens", "Task token limit", 2048, 300000],
  ["max_daily_tokens", "Daily token limit", 2048, 10000000],
] as const;

function ReleasePolicyForm({ policy, paths, working, onSave }: {
  policy: ReleasePolicy | null; paths: string[]; working: boolean; onSave: (settings: ReleaseSettings) => void;
}) {
  const [settings, setSettings] = useState<ReleaseSettings>(() => {
    if (!policy?.settings.auto_publish_enabled) return defaults;
    return { ...policy.settings, monitor_intervals_hours: policy.settings.monitor_intervals_hours ?? [] };
  });
  const updates = settings.allowed_actions.includes("update_published_post");
  const creates = settings.allowed_actions.includes("publish_owned_draft");
  const routes = settings.create_rules ?? [];
  const blocksAICost = settings.ai_cost_mode === "budget_limited";
  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    onSave({
      ...settings,
      seo_adapter_version: undefined,
      rollback_if_unchanged: updates && settings.rollback_if_unchanged,
      auto_replan_enabled: updates && settings.auto_replan_enabled,
      create_rules: creates && routes.length ? routes : undefined,
      create_permalink: creates && routes.length ? settings.create_permalink?.trim() : undefined,
    });
  }
  return (
    <form onSubmit={submit} className="space-y-4">
      <label className="flex items-center gap-2 text-sm">
        <input type="checkbox" checked={settings.auto_publish_enabled}
          onChange={(event) => setSettings({ ...settings, auto_publish_enabled: event.target.checked })} />
        {t("Enable automatic WordPress release")}
      </label>
      {settings.auto_publish_enabled && <>
        <p className="text-sm text-muted-foreground">{t("Posts only. Independent final QA and readback are required.")}</p>
        <label className="flex items-center gap-2 text-sm">
          <input type="checkbox" checked={settings.seo_adapter === "bridge_native"}
            onChange={(event) => setSettings({ ...settings, seo_adapter: event.target.checked ? "bridge_native" : undefined })} />
          通过 Bridge 发布并验证 SEO 标题与描述
        </label>
        <fieldset className="space-y-2">
          <legend className="text-sm font-medium">{t("Approved paths")}</legend>
          <div className="flex flex-wrap gap-3">
            {paths.filter((path) => path.length <= 161 && releasePath.test(path)).map((path) => (
              <label key={path} className="flex items-center gap-2 break-all text-sm">
                <input type="checkbox" checked={settings.allowed_paths.includes(path)} onChange={(event) => setSettings({
                  ...settings, allowed_paths: event.target.checked ? [...settings.allowed_paths, path] : settings.allowed_paths.filter((item) => item !== path),
                })} />{path}
              </label>
            ))}
          </div>
        </fieldset>
        <fieldset className="space-y-2">
          <legend className="text-sm font-medium">{t("Allowed actions")}</legend>
          <div className="flex flex-wrap gap-3">
            {releaseActions.map((action) => (
              <label key={action} className="flex items-center gap-2 text-sm">
                <input type="checkbox" checked={settings.allowed_actions.includes(action)} onChange={(event) => setSettings({
                  ...settings, allowed_actions: event.target.checked ? [...settings.allowed_actions, action] : settings.allowed_actions.filter((item) => item !== action),
                })} />{t(action)}
              </label>
            ))}
          </div>
        </fieldset>
        {creates && <div className="space-y-3">
          <CreateRouteFields rules={routes} maximum={8}
            onChange={(value) => setSettings({ ...settings, create_rules: value })} />
          {routes.length > 0 && <label className="block max-w-xl space-y-1 text-sm">WordPress 固定链接模板
            <Input required maxLength={161} value={settings.create_permalink ?? ""} placeholder="/guides/%postname%/"
              onChange={(event) => setSettings({ ...settings, create_permalink: event.target.value })} />
            <span className="block text-muted-foreground text-xs">使用 WordPress 已配置并由 Bridge 验证的模板。</span>
          </label>}
        </div>}
        <label className="flex flex-wrap items-center gap-2 text-sm">AI 运行模式
          <select className="h-9 rounded-md border bg-background px-2" value={settings.ai_cost_mode ?? "quality_completion"}
            onChange={(event) => {
              const mode = event.target.value as ReleaseSettings["ai_cost_mode"];
              if (mode === "budget_limited" && settings.max_daily_cost === 0) {
                setSettings({ ...settings, ai_cost_mode: mode, max_daily_cost: defaults.max_daily_cost });
              } else {
                setSettings({ ...settings, ai_cost_mode: mode });
              }
            }}>
            <option value="quality_completion">质量与完成优先，费用不阻断</option>
            <option value="budget_limited">按费用预算运行</option>
          </select>
        </label>
        <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-3">
          {limits.map(([key, label, min, max]) => (
            <label key={key} className="space-y-1 text-sm">{t(label)}
              <Input required type="number" min={min} max={max} value={settings[key]}
                onChange={(event) => setSettings({ ...settings, [key]: Number(event.target.value) })} />
            </label>
          ))}
          {blocksAICost && <label className="space-y-1 text-sm">{t("Daily model cost limit (EUR)")}
            <Input required type="number" min={0.000001} max={1000} step={0.000001} value={settings.max_daily_cost / 1000000}
              onChange={(event) => setSettings({ ...settings, max_daily_cost: Math.round(Number(event.target.value) * 1000000) })} />
          </label>}
        </div>
        <ImagePolicyFields policy={settings.images} blocksAICost={blocksAICost}
          onChange={(images) => setSettings({ ...settings, images })} />
        <fieldset className="space-y-2">
          <legend className="text-sm font-medium">{t("Monitoring intervals")}</legend>
          <div className="flex flex-wrap gap-3">
            {[24, 168, 672].map((hours) => (
              <label key={hours} className="flex items-center gap-2 text-sm">
                <input type="checkbox" checked={settings.monitor_intervals_hours.includes(hours)} onChange={(event) => setSettings({
                  ...settings, monitor_intervals_hours: event.target.checked
                    ? [...settings.monitor_intervals_hours, hours] : settings.monitor_intervals_hours.filter((item) => item !== hours),
                })} />{t("{hours} hours after release", { hours })}
              </label>
            ))}
          </div>
        </fieldset>
        {updates && <div className="space-y-2">
          <label className="flex items-center gap-2 text-sm">
            <input type="checkbox" checked={settings.rollback_if_unchanged}
              onChange={(event) => setSettings({ ...settings, rollback_if_unchanged: event.target.checked })} />{t("Allow conditional restoration")}
          </label>
          <label className="flex items-center gap-2 text-sm">
            <input type="checkbox" checked={settings.auto_replan_enabled}
              onChange={(event) => setSettings({ ...settings, auto_replan_enabled: event.target.checked })} />{t("Replan from sustained search decline")}
          </label>
        </div>}
      </>}
      <Button type="submit" disabled={working} size="sm">{t("Save release policy")}</Button>
    </form>
  );
}

export function ReleaseHistory({ releases, monitoring, origin, onAction, working }: {
  releases: ReleaseEntry[]; monitoring: ReleaseMonitorEntry[]; origin: string;
  onAction?: (id: string, action: "revoke" | "reconcile") => void; working?: boolean;
}) {
  if (!releases.length && !monitoring.length) return null;
  return (
    <div className="space-y-4">
      {releases.length > 0 && <section className="space-y-2">
        <h3 className="text-sm font-medium">{t("Release history")}</h3>
        <ul className="space-y-2">
          {releases.map((release) => {
            const unresolved = release.status === "dispatch" || release.status === "delivery_unknown" || release.status === "readback_pending";
            const finalURL = release.status === "verified" && release.readback?.post_status === "publish" &&
              release.readback.url === origin + release.path ? release.readback.url : "";
            return <li key={release.operation_id} className="space-y-2 rounded border p-3 text-sm">
              <div className="flex flex-wrap items-center gap-2">
                <code className="break-all">{release.path}</code><span>{t(release.action)}</span>
                <Badge variant="outline">{t(release.status)}</Badge>
                {finalURL && release.public_page?.body_status === "matched" && <Badge variant="outline">{t("Published and verified")}</Badge>}
                {release.grant?.revoked_at && <Badge variant="outline">{t("Revoked")}</Badge>}
              </div>
              <p className="break-all text-xs text-muted-foreground">{release.operation_id}</p>
              {release.reason && !release.recovery?.last_error && <p className="break-words text-muted-foreground">{t(release.reason)}</p>}
              <RecoveryDetails recovery={release.recovery} />
              {release.grant && <p className="break-words text-xs">
                {t("Policy revision {revision}", { revision: release.grant.policy_revision })} · {release.grant.approval_id} / {release.grant.approval_version}
              </p>}
              {release.receipt && <p>
                {t("Post ID")} {release.receipt.remote_object_id} · {t("Remote revision")} {release.receipt.remote_revision_id}
              </p>}
              {release.readback && <p className="break-all text-xs">{t("Independent readback")} · {release.readback.fields_hash}</p>}
              {release.public_page?.seo_head && <dl className="space-y-1 break-words text-xs">
                <div><dt className="font-medium">公开页面 SEO 标题</dt>
                  <dd>{release.public_page.seo_head.title || "未找到标题"} · {release.public_page.seo_head.title_count} 个标签</dd></div>
                <div><dt className="font-medium">公开页面 Meta 描述</dt>
                  <dd>{release.public_page.seo_head.description || "未找到描述"} · {release.public_page.seo_head.description_count} 个标签</dd></div>
              </dl>}
              {release.readback?.page_optimization && <>
                <p>{pageCatalogStateLabel(release.readback.page_optimization.status)}</p>
                {!!release.readback.page_optimization.resolved?.length && <p>已解决 {release.readback.page_optimization.resolved.map(pageCatalogStateLabel).join("、")}</p>}
                {!!release.readback.page_optimization.remaining?.length && <p>仍待处理 {release.readback.page_optimization.remaining.map(pageCatalogStateLabel).join("、")}</p>}
              </>}
              {finalURL && <a className="break-all underline" href={finalURL} target="_blank" rel="noopener noreferrer">{finalURL}</a>}
              {onAction && (unresolved || release.status === "reserved") && <div className="flex flex-wrap gap-2">
                {unresolved && <Button variant="outline" size="sm" disabled={working}
                  onClick={() => onAction(release.operation_id, "reconcile")}>{t("Reconcile release")}</Button>}
                {!release.grant?.revoked_at && !release.receipt && <Button variant="outline" size="sm" disabled={working}
                  onClick={() => onAction(release.operation_id, "revoke")}>{t("Revoke release authorization")}</Button>}
              </div>}
            </li>;
          })}
        </ul>
      </section>}
      {monitoring.length > 0 && <section className="space-y-2">
        <h3 className="text-sm font-medium">{t("Release monitoring")}</h3>
        <ul className="space-y-2 text-sm">
          {monitoring.map((item) => (
            <li key={`${item.operation_id}-${item.hours_after}-${item.observation_revision ?? 1}`} className="space-y-1 rounded border p-2">
              <div className="flex flex-wrap gap-x-2">
                <span>{item.hours_after ? t("{hours} hours after release", { hours: item.hours_after }) : t("Immediate check")}</span>
                <time dateTime={item.due_at}>{new Date(item.due_at).toLocaleString()}</time>
                <Badge variant="outline">{t(item.recovery?.status === "retry_waiting" ? "monitor_retry_waiting" :
                  item.observation?.status || item.task_state || "pending")}</Badge>
              </div>
              <RecoveryDetails recovery={item.recovery} />
              {item.observation?.search_data_status === "data_not_ready" &&
                <p className="text-xs text-muted-foreground">{t("data_not_ready")}</p>}
              {item.observation?.public_page && <p className="break-all text-xs text-muted-foreground">
                HTTP {item.observation.public_page.http_status || "—"} · {item.observation.public_page.title || item.observation.public_page.final_url}
              </p>}
              {item.next_task_id && <p className="break-all text-xs">{t("Follow-up SEO task")} · {item.next_task_id}</p>}
            </li>
          ))}
        </ul>
      </section>}
    </div>
  );
}

export function AutonomousRelease({ site }: { site: SEOSite }) {
  const url = sitePath(site.id) + "/autonomous";
  const [request, setRequest] = useState(0);
  const [readinessRevision, setReadinessRevision] = useState(0);
  const [working, setWorking] = useState(false);
  const [error, setError] = useState("");
  const result = useSEORequest<ReleaseWorkspace>(url + "/releases", request);
  const view = result?.value;
  const canConfigure = view?.can_configure ?? view?.can_manage ?? false;
  const retrying = [...(view?.releases ?? []), ...(view?.monitoring ?? [])]
    .some((item) => item.recovery?.status === "retry_waiting" || item.recovery?.status === "recovering");
  useEffect(() => {
    if (retrying) return setVisibleInterval(() => setRequest((value) => value + 1), 5000);
  }, [retrying]);

  async function apply(path: string, method: "PUT" | "POST", data?: object) {
    setWorking(true);
    setError("");
    try {
      await http(url + path, { method, body: JSON.stringify(data ?? {}) });
      setRequest((value) => value + 1);
      if (path === "/release-policy") setReadinessRevision((value) => value + 1);
    } catch (problem) {
      setError(problem instanceof Error ? problem.message : String(problem));
    } finally {
      setWorking(false);
    }
  }

  return (
    <Card>
      <CardHeader><CardTitle>{t("Autonomous WordPress release")}</CardTitle></CardHeader>
      <CardContent className="space-y-4">
        {error && <Notice error>{t(error)}</Notice>}
        {!view && <Notice error={Boolean(result?.error)}>{result?.error ?? t("Loading SEO records…")}</Notice>}
        {view && <>
          <div className="flex flex-wrap items-center gap-3">
            <Badge variant="outline">{t(view.pilot_configured ? "Site pilot authorized" : "wrt30_blocked")}</Badge>
            {view.policy && <Badge variant="outline">
              {t("Policy revision {revision}", { revision: view.policy.revision })} · {t(view.policy.settings.auto_publish_enabled ? "Enabled" : "Disabled")}
            </Badge>}
            <Button variant="outline" size="sm" disabled={working} onClick={() => setRequest((value) => value + 1)}>{t("Refresh")}</Button>
          </div>
          {canConfigure && <SEOLaunchReadiness path={url + "/releases?launch_readiness=1"} revision={readinessRevision} />}
          {canConfigure && <ReleasePolicyForm key={view.policy?.revision ?? 0} policy={view.policy} paths={site.paths} working={working}
            onSave={(settings) => void apply("/release-policy", "PUT", { expected_revision: view.policy?.revision ?? 0, settings })} />}
          {canConfigure && view.policy?.settings.auto_publish_enabled && <Button variant="destructive" size="sm" disabled={working}
            onClick={() => void apply("/release-policy", "PUT", {
              expected_revision: view.policy?.revision ?? 0, settings: { auto_publish_enabled: false },
            })}>{t("Disable automatic release")}</Button>}
          <ReleaseHistory releases={view.releases} monitoring={view.monitoring} origin={site.origin} working={working}
            onAction={view.can_manage ? (id, action) => void apply("/releases/" + id + "/" + action, "POST") : undefined} />
        </>}
      </CardContent>
    </Card>
  );
}
