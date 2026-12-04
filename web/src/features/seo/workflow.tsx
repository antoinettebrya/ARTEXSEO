"use client";

import { useState } from "react";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { t } from "@/i18n";

import { pageCatalogStateLabel } from "./page-catalog";
import { WorkflowArtifacts, type WorkflowArtifact } from "./workflow-artifacts";
import { stageColumns } from "./workflow-graph";

interface Usage {
  input_tokens: number;
  output_tokens: number;
  cost_eur?: number;
}

interface Result {
  summary?: string;
  status?: string;
  reason?: string;
  kind?: string;
  site_id?: string;
  task_id?: string;
  template_preview?: { candidate_sha256: string; target_manifest_sha256: string; frames: { route: string; width: number; sha256: string }[] };
  template_diff?: { path: string; first_line: number; before: string[]; after: string[]; truncated?: boolean }[];
  review?: { verdict: string; findings: string[] };
  template_release?: { operation_id?: string; receipt?: { operation_id: string; status: string } };
  count?: number;
  pagination_complete?: boolean;
  checks?: Record<string, number>;
  checked_pages?: { path: string; status: string; reason?: string }[];
  objectives?: string[];
  roles?: string[];
  observations?: { path: string; text: string; evidence_ids: string[] }[];
  recommendations?: string[];
  gaps?: string[];
  contract_version?: number;
  artifacts?: WorkflowArtifact[];
  article?: { draft: { title: string; seo_title?: string; meta_description?: string } };
  qa?: { report: { overall_status: string } };
}

interface WorkflowStage {
  id: string;
  key: string;
  role: string;
  type: string;
  state: string;
  started_at?: string;
  completed_at?: string;
  next_attempt_at?: string;
  last_retry_reason?: string;
  graph_revision: number;
  revision: number;
  current_attempt: boolean;
  depends_on: string[];
  definition: { purpose: string; acceptance: string; paths: string[] };
  output?: { result?: Result; error?: string; usage: Usage };
  tools?: { name: string; status: string; evidence_id?: string; paths?: string[]; partial?: boolean }[];
  skills?: string[];
  dispatched_model?: { model: string; provider: string; profile_id: number; profile_revision: number };
  budget_snapshot: { stage_tokens: number; task_tokens: number };
}

export interface Workflow {
  revision: number;
  stages: WorkflowStage[];
  usage: Usage;
  report?: Result;
  recovery?: string;
  template_batches?: {
    route_count: number;
    unresolved_count: number;
    directory_version: string;
    coverage: string;
    total_batches: number;
    phases: { phase: string; completed_batches: number; state: string; reason?: string; next_attempt_at?: string }[];
  };
  template_workers?: { scope: { installation_id: string; worker_id: string }; state: string;
    current_version?: string; target_version?: string; reason?: string; observed_at?: string;
    apply_attempts: number; restore_attempts: number }[];
  template_dispatch?: { operation_id: string; action: string; state: string; attempts: number; next_at?: string; reason?: string }[];
}

const templateDispatchStatus: Record<string, string> = {
  reserved: "已预留，待发送", sending: "派发中", not_sent: "确认尚未送达", delivery_unknown: "待核对原操作",
  readback_pending: "等待独立回读", rejected: "发布端明确拒绝", not_executed: "已确认未执行", verified: "已公开验证",
  restored: "已完成恢复并回读", conflict: "当前版本冲突", expired: "许可过期", authority_changed: "当前授权已变更",
  exhausted: "对账时限已用完", cancelled: "任务已取消",
};

const templateWorkerStates: Record<string, string> = {
  reserved: "等待核对", unapplied: "等待发布", applying: "发布派发中", apply_unknown: "等待核对发布回执",
  applied: "目标版本已回读", restoring: "恢复中", restore_unknown: "等待核对恢复回执",
  restored: "原版本已回读", expired: "发布许可已过期", rejected: "节点拒绝发布", restore_rejected: "节点拒绝恢复", conflict: "节点版本冲突",
};

const templateBatchLabels: Record<string, string> = {
  preview: "隔离预览", visual: "独立视觉审核", apply: "发布后公开验证", restore: "恢复后公开验证",
};
const templateBatchStates: Record<string, string> = {
  waiting: "等待执行", running: "执行中", succeeded: "已完成", failed: "失败",
  unknown: "等待核对", cancelled: "已取消",
};

function ResultText({ result }: { result: Result }) {
  if (result.template_diff?.length) {
    return <div className="space-y-2 text-sm">
      {result.template_diff.map((change) => <details key={change.path}>
        <summary className="cursor-pointer break-all">候选改动 {change.path} · 第 {change.first_line} 行</summary>
        <div className="mt-2 grid gap-2 sm:grid-cols-2">
          <div className="min-w-0"><p>原内容</p><pre className="overflow-auto rounded border p-2 text-xs">{change.before.join("\n")}</pre></div>
          <div className="min-w-0"><p>候选内容</p><pre className="overflow-auto rounded border p-2 text-xs">{change.after.join("\n")}</pre></div>
        </div>
        {change.truncated && <p className="text-xs text-muted-foreground">此处显示已归档差异的节选。</p>}
      </details>)}
    </div>;
  }
  if (result.review) {
    const verdict = { passed: "独立代码审核通过", repair: "需修复后重新审核", blocked: "独立代码审核阻止发布" } as Record<string, string>;
    return <div className="space-y-2 text-sm">
      <p>{verdict[result.review.verdict] ?? result.review.verdict}</p>
      {result.review.findings?.map((finding, i) => <p className="break-words" key={i}>{finding}</p>)}
    </div>;
  }
  if (result.template_preview && result.site_id && result.task_id) {
    const base = `/api/seo/v1/sites/${encodeURIComponent(result.site_id)}/template-previews/${encodeURIComponent(result.task_id)}`;
    return <div className="space-y-2 text-sm">
      <p>隔离模板预览</p>
      <p className="break-all text-xs text-muted-foreground">候选摘要 {result.template_preview.candidate_sha256}</p>
      <ul className="grid gap-2 sm:grid-cols-2">
        {result.template_preview.frames.map((frame) => <li key={frame.route + frame.width}>
          <a className="underline" href={`${base}/${frame.width}?route=${encodeURIComponent(frame.route)}`} target="_blank" rel="noreferrer">
            {frame.route} · {frame.width}px
          </a>
        </li>)}
      </ul>
    </div>;
  }
  if (result.template_release) {
    const operation = result.template_release.operation_id || result.template_release.receipt?.operation_id;
    return <p className="break-all text-sm">{pageCatalogStateLabel(result.status ?? "")}{operation && <> · {operation}</>}</p>;
  }
  if (result.kind === "inventory") {
    return <p className="text-sm">{result.reason ? pageCatalogStateLabel(result.reason) :
      `已归档 ${result.count ?? 0} 个 WordPress 对象 · ${result.pagination_complete ? "本轮枚举结束" : "仍有下一批"}`}</p>;
  }
  if (result.kind === "check" && result.checks) {
    return <div className="space-y-2 text-sm">
      <p>{Object.entries(result.checks).map(([state, count]) => `${pageCatalogStateLabel(state)} ${count}`).join(" · ")}</p>
      {result.checked_pages?.map((page) => <p className="break-all" key={page.path}>
        <code>{page.path}</code> · {pageCatalogStateLabel(page.reason || (page.status === "checked" ? "checked_page" : page.status))}
      </p>)}
    </div>;
  }
  return (
    <div className="space-y-3 text-sm">
      {result.status && <p>{t(result.status)}{result.reason && <> · {t(result.reason)}</>}</p>}
      {result.summary && <p className="whitespace-pre-wrap break-words">{result.summary}</p>}
      {result.article && <p className="break-words">{result.article.draft.title}</p>}
      {result.article?.draft.seo_title && <p className="break-words text-sm">SEO 标题 · {result.article.draft.seo_title}</p>}
      {result.article?.draft.meta_description && <p className="break-words text-sm">Meta 描述 · {result.article.draft.meta_description}</p>}
      {result.qa && <p>{t(result.qa.report.overall_status)}</p>}
      {result.roles?.length ? <p className="break-words">{result.roles.map((role) => t(role)).join(", ")}</p> : null}
      {result.observations?.length ? (
        <ul className="space-y-2">
          {result.observations.map((item, index) => (
            <li className="break-words" key={index}>
              <code className="mr-2">{item.path}</code>{item.text}
              <div className="break-all text-xs text-muted-foreground">{item.evidence_ids.join(" · ")}</div>
            </li>
          ))}
        </ul>
      ) : null}
      {([
        ["Objectives", result.objectives],
        ["Recommendations", result.recommendations],
        ["Missing evidence", result.gaps],
      ] as const).map(([label, items]) => items?.length ? (
        <div key={label}>
          <p className="font-medium">{t(label)}</p>
          <ul className="ml-5 list-disc">
            {items.map((item, index) => <li className="break-words" key={index}>{item}</li>)}
          </ul>
        </div>
      ) : null)}
      {result.artifacts?.length ? <WorkflowArtifacts artifacts={result.artifacts} version={result.contract_version} /> : null}
    </div>
  );
}

function stageState(stage: WorkflowStage, byKey: Map<string, WorkflowStage>) {
  if (stage.state !== "waiting") return stage.state;
  return stage.depends_on.some((dependency) => byKey.get(dependency)?.state !== "succeeded")
    ? "Waiting for dependencies"
    : "Ready to run";
}

export function WorkflowDetails({
  workflow,
  canControl,
  working,
  onControl,
}: {
  workflow: Workflow;
  canControl: boolean;
  working: boolean;
  onControl: (action: "retry_stage" | "replan", stage?: string) => void;
}) {
  const [selection, setSelection] = useState("");
  const stages = workflow.stages.filter((stage) => stage.current_attempt);
  const history = workflow.stages.filter((stage) => !stage.current_attempt);
  const active = stages.find((stage) => stage.state === "running");
  const selected = workflow.stages.find((stage) => stage.id === selection) ?? active ?? stages.find((stage) => stage.state === "failed") ?? stages[0];
  const byKey = new Map(stages.map((stage) => [stage.key, stage]));
  const columns = stageColumns(stages);
  const completed = stages.filter((stage) => stage.state === "succeeded").length;
  const canRecover = canControl && (workflow.recovery === "stage_failed" || workflow.recovery === "replan_requested") && !active;
  return (
    <div className="space-y-4">
      <div className="flex flex-wrap gap-x-4 gap-y-2 text-sm">
        <span>{t("{done} of {total} stages complete", { done: completed, total: stages.length })}</span>
        <span>{t("Workflow revision {revision}", { revision: workflow.revision })}</span>
        <span>{t("{count} reported tokens", { count: workflow.usage.input_tokens + workflow.usage.output_tokens })}</span>
        {typeof workflow.usage.cost_eur === "number" && <span>{t("Recorded model cost")} €{workflow.usage.cost_eur.toFixed(4)}</span>}
      </div>
      {workflow.recovery && <p role="status" className="text-sm text-muted-foreground">
        {workflow.recovery === "template_batch_pending" ? pageCatalogStateLabel(workflow.recovery) : t(workflow.recovery)}
      </p>}
      {workflow.template_batches && <section className="space-y-2 rounded-md border p-3 text-sm">
        <p className="font-medium">共享模板验证</p>
        <p className="text-muted-foreground">
          已确认 {workflow.template_batches.route_count} 条路由 · 待解析 {workflow.template_batches.unresolved_count} 条
        </p>
        {workflow.template_batches.phases.map((phase) => <div key={phase.phase}>
          <p>{templateBatchLabels[phase.phase]} · 已完成 {phase.completed_batches}/{workflow.template_batches?.total_batches} 批
            {" · "}{templateBatchStates[phase.state] ?? templateDispatchStatus[phase.state] ?? phase.state}</p>
          {Boolean(phase.reason || phase.next_attempt_at) && <p className="text-xs text-muted-foreground">
            {phase.reason && pageCatalogStateLabel(phase.reason)}
            {phase.next_attempt_at && <> · 下次执行 {new Date(phase.next_attempt_at).toLocaleString("zh-CN", { hour12: false })}</>}
          </p>}
        </div>)}
        <details className="text-xs text-muted-foreground">
          <summary className="cursor-pointer">目录核对信息</summary>
          <p className="break-all">目录水位 {workflow.template_batches.directory_version}</p>
          <p>覆盖状态 {workflow.template_batches.coverage === "complete" ? "授权范围已确认" : "仍有关系待核对"}</p>
        </details>
      </section>}
      {Boolean(workflow.template_workers?.length) && <section className="space-y-2 rounded-md border p-3 text-sm">
        <p className="font-medium">主题部署节点</p>
        {workflow.template_workers?.map((node) => <div className="space-y-1 border-t pt-2" key={node.scope.worker_id}>
          <p>{node.scope.worker_id} · {templateWorkerStates[node.state] ?? node.state}</p>
          {node.reason && <p className="text-muted-foreground">{pageCatalogStateLabel(node.reason)}</p>}
          {node.observed_at && <p className="text-muted-foreground">最近回读 {new Date(node.observed_at).toLocaleString("zh-CN", { hour12: false })}</p>}
          <details className="text-xs text-muted-foreground">
            <summary className="cursor-pointer">版本与发送记录</summary>
            <p className="break-all">安装 {node.scope.installation_id}</p>
            {node.current_version && <p className="break-all">当前 {node.current_version}</p>}
            {node.target_version && <p className="break-all">目标 {node.target_version}</p>}
            <p>发布尝试 {node.apply_attempts} 次 · 恢复尝试 {node.restore_attempts} 次</p>
          </details>
        </div>)}
      </section>}
      {Boolean(workflow.template_dispatch?.length) && <ul className="space-y-2 rounded-md border p-3 text-sm">
        {workflow.template_dispatch?.map((dispatch) => <li key={dispatch.action} className="break-words">
          <p>{dispatch.action === "restore" ? "恢复" : "发布"} · {templateDispatchStatus[dispatch.state] ?? dispatch.state} · 发送尝试 {dispatch.attempts} 次</p>
          <p className="text-xs text-muted-foreground">
            <code>{dispatch.operation_id}</code>
            {dispatch.reason && <> · {pageCatalogStateLabel(dispatch.reason)}</>}
            {dispatch.next_at && <> · 下次核对 {new Date(dispatch.next_at).toLocaleString("zh-CN", { hour12: false })}</>}
          </p>
        </li>)}
      </ul>}
      {canRecover && workflow.revision < 3 && (
        <Button variant="outline" size="sm" disabled={working} onClick={() => onControl("replan")}>{t("Replan workflow")}</Button>
      )}
      <div className="space-y-2">
        <h3 className="font-medium text-sm">{t("Stage dependencies")}</h3>
        <div className="overflow-x-auto pb-2" aria-label={t("Stage dependencies")}>
          <div className="flex min-w-max items-start gap-3">
            {columns.map((column, index) => (
              <div className="flex items-center gap-2" key={index}>
                {index > 0 && <span aria-hidden="true" className="text-muted-foreground">→</span>}
                <div className="flex w-48 flex-col gap-2">
                  {column.map((stage) => (
                    <button
                      key={stage.id}
                      type="button"
                      aria-pressed={selected?.id === stage.id}
                      className="rounded-md border bg-background p-2 text-left text-sm hover:bg-muted focus-visible:ring-2 aria-pressed:border-primary"
                      onClick={() => setSelection(stage.id)}
                    >
                      <span className="block font-medium">{t(stage.role)}</span>
                      <span className="block text-xs text-muted-foreground">{stage.key}</span>
                      <Badge variant="outline" className="mt-1">{t(stageState(stage, byKey))}</Badge>
                      {stage.depends_on.length > 0 && (
                        <span className="mt-1 block break-words text-xs text-muted-foreground">{stage.depends_on.join(" · ")}</span>
                      )}
                    </button>
                  ))}
                </div>
              </div>
            ))}
          </div>
        </div>
      </div>
      {selected && (
        <section className="space-y-3 rounded-md border p-3" aria-label={t("Stage details")}>
          <h3 className="font-medium">{t(selected.role)} · {selected.key}</h3>
          <p className="break-words text-sm">{selected.definition.purpose}</p>
          {selected.definition.acceptance && <p className="break-words text-sm text-muted-foreground">{selected.definition.acceptance}</p>}
          <div className="flex flex-wrap gap-1">{selected.definition.paths.map((path) => <code className="break-all rounded bg-muted px-1 text-xs" key={path}>{path}</code>)}</div>
          {selected.dispatched_model && (
            <p className="break-words text-xs text-muted-foreground">
              {selected.dispatched_model.provider} · {selected.dispatched_model.model} · #{selected.dispatched_model.profile_id} / {selected.dispatched_model.profile_revision}
            </p>
          )}
          <p className="text-xs text-muted-foreground">
            {t("{count} reported tokens", { count: (selected.output?.usage?.input_tokens ?? 0) + (selected.output?.usage?.output_tokens ?? 0) })}
            {" / "}{selected.budget_snapshot.stage_tokens}
          </p>
          {selected.started_at && selected.completed_at && <p className="text-xs text-muted-foreground">
            {t("Stage duration {seconds}s", { seconds: Math.max(0, Math.round((Date.parse(selected.completed_at) - Date.parse(selected.started_at)) / 1000)) })}
          </p>}
          {selected.skills?.length ? <p className="break-words text-xs">{t("Skills")} · {selected.skills.join(", ")}</p> : null}
          {selected.tools?.length ? (
            <ul className="space-y-1 text-xs">
              {selected.tools.map((tool) => (
                <li className="break-all" key={tool.name}>
                  {t(tool.name)} · {t(tool.status)}
                  {tool.partial ? <span className="text-muted-foreground"> · {t("Evidence excerpt")}</span> : null}
                  {tool.evidence_id ? <span className="text-muted-foreground"> · {tool.evidence_id}</span> : null}
                </li>
              ))}
            </ul>
          ) : null}
          {selected.output?.result && selected.type !== "plan" && <ResultText result={selected.output.result} />}
          {selected.output?.error && <p className="text-sm text-destructive">{t(selected.output.error)}</p>}
          {selected.current_attempt && selected.state === "waiting" && selected.next_attempt_at && <p className="text-xs text-muted-foreground">
            {t("Attempts {count}", { count: selected.revision - 1 })} · {t("Next attempt")}{" "}
            <time dateTime={selected.next_attempt_at}>{new Date(selected.next_attempt_at).toLocaleString()}</time>
            {selected.last_retry_reason && <> · {t(selected.last_retry_reason)}</>}
          </p>}
          {canRecover && selected.current_attempt && selected.state === "failed" && selected.revision < 3 &&
            selected.output?.error !== "task_budget_exhausted" && (
              <Button variant="outline" size="sm" disabled={working} onClick={() => onControl("retry_stage", selected.id)}>
                {t("Retry stage")}
              </Button>
            )}
        </section>
      )}
      {history.length > 0 && (
        <details className="space-y-2 text-sm">
          <summary className="cursor-pointer font-medium">{t("Stage history")}</summary>
          <ul className="space-y-1">
            {history.map((stage) => (
              <li key={stage.id}>
                <button type="button" className="underline" onClick={() => setSelection(stage.id)}>
                  {stage.key} · {t("Attempt {revision}", { revision: stage.revision })} · {t(stage.state)}
                </button>
              </li>
            ))}
          </ul>
        </details>
      )}
      {workflow.report && (
        <section className="space-y-2 border-t pt-3">
          <h3 className="font-medium">{t("Workflow report")}</h3>
          <ResultText result={workflow.report} />
        </section>
      )}
    </div>
  );
}
