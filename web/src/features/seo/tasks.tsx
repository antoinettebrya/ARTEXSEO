"use client";

import { type FormEvent, useEffect, useRef, useState } from "react";
import Link from "next/link";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Textarea } from "@/components/ui/textarea";
import { t } from "@/i18n";
import { http } from "@/lib/api";

import { type ConsoleRow, Notice, RecordTable, SEOCollection } from "./records";
import { seoPath, SEOSiteChooser, type SEOSite, sitePath, useSEO, useSEORequest } from "./session";
import { WorkflowDetails, type Workflow } from "./workflow";
import { ReleaseHistory, type ReleaseEntry, type ReleaseMonitorEntry } from "./autonomous-release";

interface SEOTask {
  id: string;
  state: string;
  runtime_state?: string;
  end_reason?: string;
  read_only: boolean;
  workflow?: Workflow;
  autonomous_approval?: { approval_id: string; approval_version: number; expires_at: string; revoked_at?: string };
  releases?: ReleaseEntry[];
  release_monitoring?: ReleaseMonitorEntry[];
  record: {
    goal?: string;
    plan_result?: {
      steps?: { path: string; action: string }[];
      error?: string;
    };
  };
}

function GoalForm({
  site,
  enabled,
  member,
  defaultKind = "analysis",
  onAccepted,
}: {
  site: SEOSite;
  enabled: boolean;
  member: boolean;
  defaultKind?: "analysis" | "workflow";
  onAccepted?: (id: string) => void;
}) {
  const [goal, setGoal] = useState("");
  const [kind, setKind] = useState(defaultKind);
  const [path, setPath] = useState("");
  const [error, setError] = useState("");
  const [working, setWorking] = useState(false);
  const [accepted, setAccepted] = useState("");
  const retry = useRef<{ fingerprint: string; key: string } | null>(null);

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    setWorking(true);
    setError("");
    setAccepted("");
    const request = { site_id: site.id, goal: goal.trim(), kind, paths: path ? [path] : undefined };
    const body = JSON.stringify(request);
    if (retry.current?.fingerprint !== body) retry.current = { fingerprint: body, key: crypto.randomUUID() };
    try {
      const task = await http<SEOTask>(seoPath + "/tasks", {
        method: "POST",
        body,
        headers: { "Idempotency-Key": retry.current.key },
      });
      setAccepted(task.id);
      onAccepted?.(task.id);
      setGoal("");
      retry.current = null;
    } catch (problem) {
      setError(problem instanceof Error ? problem.message : String(problem));
    } finally {
      setWorking(false);
    }
  }

  if (member) return <Notice>{t("Site member access is read-only.")}</Notice>;
  if (!enabled) return <Notice>{t("Shared SEO task submission is disabled.")}</Notice>;
  if (site.status !== "active") return <Notice>{t("This site is paused.")}</Notice>;

  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("New SEO goal")}</CardTitle>
      </CardHeader>
      <CardContent>
        <form className="space-y-4" onSubmit={submit}>
          <div className="space-y-2">
            <Label htmlFor="seo-goal-kind">{t("Task type")}</Label>
            <select
              id="seo-goal-kind"
              value={kind}
              onChange={(e) => setKind(e.target.value === "workflow" ? "workflow" : "analysis")}
              className="block h-9 max-w-full rounded-md border bg-background px-2 text-sm"
            >
              <option value="workflow">{t("SEO workflow")}</option>
              <option value="analysis">{t("Read-only analysis")}</option>
            </select>
          </div>
          <div className="space-y-2">
            <Label htmlFor="seo-goal">{t("Goal")}</Label>
            <Textarea id="seo-goal" value={goal} onChange={(e) => setGoal(e.target.value)} required maxLength={2400} />
          </div>
          <div className="space-y-2">
            <Label htmlFor="seo-goal-path">{t("Approved paths")}</Label>
            <select
              id="seo-goal-path"
              value={path}
              onChange={(e) => setPath(e.target.value)}
              className="block h-9 max-w-full rounded-md border bg-background px-2 text-sm"
            >
              <option value="">{site.paths.length > 12 ? "默认任务范围（最多 12 个路径）" : t("All approved paths")}</option>
              {site.paths.map((item) => (
                <option value={item} key={item}>
                  {item}
                </option>
              ))}
            </select>
          </div>
          {error && (
            <p className="text-destructive text-sm" role="alert">
              {error}
            </p>
          )}
          {accepted && (
            <p role="status" className="text-sm">
              {t("Task accepted.")}{" "}
              <Link
                className="underline"
                href={
                  "/function/tasks/detail?site=" + encodeURIComponent(site.id) + "&id=" + encodeURIComponent(accepted)
                }
              >
                {t("View task")}
              </Link>
            </p>
          )}
          <Button type="submit" disabled={working || goal.trim() === ""}>
            {t("Submit SEO goal")}
          </Button>
        </form>
      </CardContent>
    </Card>
  );
}

export function SEOGoalsPanel({ sites, enabled, member }: { sites: SEOSite[]; enabled: boolean; member: boolean }) {
  const [target, setTarget] = useState("");
  const site = sites.find((candidate) => candidate.id === target && candidate.status === "active");
  if (sites.length === 0) {
    return <Notice>
      <p>{t("No approved site is available for this session.")}</p>
      {!member && <Button asChild variant="outline" size="sm" className="mt-3">
        <Link href="/function/assets">{t("SEO Sites and Pages")}</Link>
      </Button>}
    </Notice>;
  }

  return (
    <div className="space-y-4">
      <Card>
        <CardHeader><CardTitle className="text-base">授权站点</CardTitle></CardHeader>
        <CardContent className="space-y-4">
          <ul className="grid gap-2 sm:grid-cols-2 xl:grid-cols-3">
            {sites.map((candidate) => <li key={candidate.id} className="min-w-0 rounded-md border p-2.5 text-sm">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <span className="break-all font-medium">{candidate.name}</span>
                <Badge variant={candidate.status === "active" ? "secondary" : "outline"}>
                  {candidate.status === "active" ? "已启用" : "已暂停"}
                </Badge>
              </div>
              <p className="mt-1 break-all text-xs text-muted-foreground">{candidate.origin}</p>
            </li>)}
          </ul>
          <div className="space-y-2">
            <Label htmlFor="seo-goal-target-site">目标站点</Label>
            <select id="seo-goal-target-site" value={site?.id ?? ""} onChange={(event) => setTarget(event.target.value)}
              className="block h-9 w-full max-w-md rounded-md border bg-background px-2 text-sm">
              <option value="">请选择任务目标站点</option>
              {sites.map((candidate) => <option key={candidate.id} value={candidate.id} disabled={candidate.status !== "active"}>
                {candidate.name}{candidate.status !== "active" ? "（已暂停）" : ""}
              </option>)}
            </select>
          </div>
        </CardContent>
      </Card>
      {member ? <Notice>{t("Site member access is read-only.")}</Notice> :
        !enabled ? <Notice>{t("Shared SEO task submission is disabled.")}</Notice> :
        site && <GoalForm key={site.id} site={site} enabled={enabled} member={member} />}
    </div>
  );
}

export function SEOTasksPanel({ site, detail }: { site: SEOSite; detail: boolean }) {
  const { data, linkedTask } = useSEO();
  const [selected, setSelected] = useState("");
  const [revision, setRevision] = useState(0);
  const [poll, setPoll] = useState(0);
  const [showForm, setShowForm] = useState(false);
  const [error, setError] = useState("");
  const [working, setWorking] = useState(false);
  const base = sitePath(site.id);
  const history = useSEORequest<{ rows: ConsoleRow[] }>(base + "/collections/tasks", revision);
  const taskPath = selected ? base + "/tasks/" + encodeURIComponent(selected) : null;
  const task = useSEORequest<SEOTask>(taskPath, revision + poll);
  useEffect(() => {
    if (detail) setSelected(linkedTask);
  }, [detail, linkedTask]);

  async function control(action: "pause" | "resume" | "cancel" | "retry_stage" | "replan", stageID?: string) {
    if (!taskPath) return;
    setWorking(true);
    setError("");
    try {
      const workflowRevision = action === "retry_stage" || action === "replan" ? task?.value?.workflow?.revision : undefined;
      await http<SEOTask>(taskPath + "/control", {
        method: "POST",
        body: JSON.stringify({ action, stage_id: stageID, workflow_revision: workflowRevision }),
      });
      setRevision((n) => n + 1);
    } catch (problem) {
      setError(problem instanceof Error ? problem.message : String(problem));
    } finally {
      setWorking(false);
    }
  }

  const current = task?.value;
  const status = current?.runtime_state || current?.state || "";
  const live = status === "queued" || status === "running";
  useEffect(() => {
    if (!taskPath || !live) return;
    const timer = window.setInterval(() => {
      if (!document.hidden) setPoll((n) => n + 1);
    }, 3000);
    return () => window.clearInterval(timer);
  }, [taskPath, live]);
  const canControl =
    current &&
    data?.shared_tasks_enabled &&
    !current.read_only &&
    ["queued", "running", "paused", "created"].includes(status);
  return (
    <div className="space-y-4">
      <div className="flex flex-wrap gap-2">
        {!data?.member && (
          <Button onClick={() => setShowForm((open) => !open)} aria-expanded={showForm}>
            {t("New SEO goal")}
          </Button>
        )}
        <Button variant="outline" onClick={() => setRevision((n) => n + 1)}>
          {t("Refresh")}
        </Button>
      </div>
      {showForm && (
        <GoalForm
          site={site}
          enabled={data?.shared_tasks_enabled ?? false}
          member={data?.member ?? false}
          defaultKind="workflow"
          onAccepted={(id) => {
            setShowForm(false);
            setSelected(id);
            setRevision((n) => n + 1);
          }}
        />
      )}
      {history?.error ? (
        <Notice error>{history.error}</Notice>
      ) : history?.value ? (
        <RecordTable
          rows={history.value.rows}
          choose={(row) => {
            setError("");
            setSelected(row.id);
          }}
        />
      ) : (
        <Notice>{t("Loading SEO records…")}</Notice>
      )}
      {task?.error && <Notice error>{task.error}</Notice>}
      {selected && !task && <Notice>{t("Loading SEO records…")}</Notice>}
      {current && (
        <Card>
          <CardHeader>
            <CardTitle className="flex flex-wrap items-center gap-2">
              <span>{current.record.goal || t("Task details")}</span> <Badge variant="secondary">{t(status)}</Badge>
              {current.read_only && <Badge variant="outline">{t("Read-only")}</Badge>}
            </CardTitle>
          </CardHeader>
          <CardContent className="space-y-3">
            {current.workflow ? (
              <WorkflowDetails key={current.id} workflow={current.workflow} canControl={Boolean(canControl)}
                working={working} onControl={control} />
            ) : current.record.plan_result?.steps?.length ? (
              <ol className="ml-5 list-decimal space-y-2">
                {current.record.plan_result.steps.map((step, i) => (
                  <li key={step.path + "-" + i} className="text-sm">
                    <code className="mr-2 rounded bg-muted px-1">{step.path}</code>
                    {step.action}
                  </li>
                ))}
              </ol>
            ) : (
              <p className="text-muted-foreground text-sm">{t("No plan has been saved.")}</p>
            )}
            {current.autonomous_approval && <p className="break-all text-sm">
              {t("Machine approval")} · {current.autonomous_approval.approval_id} / {current.autonomous_approval.approval_version} ·
              {" "}{t(current.autonomous_approval.revoked_at ? "Revoked" :
                Date.parse(current.autonomous_approval.expires_at) <= Date.now() ? "Expired" : "approved")}
            </p>}
            <ReleaseHistory releases={current.releases ?? []} monitoring={current.release_monitoring ?? []} origin={site.origin} />
            {(current.end_reason || current.record.plan_result?.error) && (
              <p className="text-muted-foreground text-sm">
                {t(current.end_reason || current.record.plan_result?.error || "")}
              </p>
            )}
            {error && (
              <p className="text-destructive text-sm" role="alert">
                {error}
              </p>
            )}
            {canControl && (
              <div className="flex flex-wrap gap-2">
                {status === "paused" ? (
                  <Button disabled={working} onClick={() => control("resume")}>
                    {t("Resume")}
                  </Button>
                ) : (
                  <Button variant="outline" disabled={working} onClick={() => control("pause")}>
                    {t("Pause")}
                  </Button>
                )}
                <Button variant="outline" disabled={working} onClick={() => control("cancel")}>
                  {t("Cancel task")}
                </Button>
              </div>
            )}
          </CardContent>
        </Card>
      )}
    </div>
  );
}

export function SEOSitesPanel() {
  const { data, site, selectSite, reloadSites } = useSEO();
  const [error, setError] = useState("");
  const [working, setWorking] = useState(false);

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const form = event.currentTarget;
    const entries = new FormData(form);
    setError("");
    setWorking(true);
    try {
      const id = String(entries.get("id") ?? "").trim();
      const pages = String(entries.get("paths") ?? "")
        .split("\n")
        .map((line) => line.trim())
        .filter(Boolean);
      if (pages.length > 512) {
        setError("手工登记最多支持 512 个站点路径");
        return;
      }
      await http(seoPath + "/sites", {
        method: "POST",
        body: JSON.stringify({
          id,
          name: String(entries.get("name") ?? "").trim(),
          origin: String(entries.get("origin") ?? "").trim(),
          pages,
        }),
      });
      form.reset();
      selectSite(id);
      reloadSites();
    } catch (problem) {
      setError(problem instanceof Error ? problem.message : String(problem));
    } finally {
      setWorking(false);
    }
  }

  return (
    <div className="space-y-4">
      {site && (
        <Card>
          <CardHeader>
            <CardTitle>{site.name}</CardTitle>
          </CardHeader>
          <CardContent>
            <p className="mb-2 text-muted-foreground text-sm">{t("Approved paths")}</p>
            <ul className="flex flex-wrap gap-2">
              {site.paths.map((path) => (
                <li key={path}>
                  <Badge variant="outline">{path}</Badge>
                </li>
              ))}
            </ul>
          </CardContent>
        </Card>
      )}
      {site ? <SEOCollection kind="assets" /> : data?.sites.length ? <Notice><SEOSiteChooser /></Notice> :
        <Notice>{t("No approved site is available for this session.")}</Notice>}
      {!data?.member && (
        <Card>
          <CardHeader>
            <CardTitle>{t("Register an approved site")}</CardTitle>
          </CardHeader>
          <CardContent>
            <form className="grid gap-3 sm:grid-cols-2" onSubmit={submit}>
              <label className="space-y-2 text-sm">
                {t("Site ID")}
                <Input name="id" pattern={"[a-z0-9][a-z0-9_\\-]{0,63}"} required />
              </label>
              <label className="space-y-2 text-sm">
                {t("Name")}
                <Input name="name" maxLength={120} required />
              </label>
              <label className="space-y-2 text-sm sm:col-span-2">
                {t("Site origin")}
                <Input name="origin" type="url" placeholder="https://example.com" required />
              </label>
              <label className="space-y-2 text-sm sm:col-span-2">
                {t("Approved paths, one per line")}
                <Textarea name="paths" defaultValue="/" maxLength={512 * 257} />
              </label>
              {error && (
                <p className="text-destructive text-sm sm:col-span-2" role="alert">
                  {error}
                </p>
              )}
              <div>
                <Button type="submit" disabled={working}>
                  {t("Register site")}
                </Button>
              </div>
            </form>
          </CardContent>
        </Card>
      )}
    </div>
  );
}
