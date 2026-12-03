"use client";

import { useEffect, useState, type FormEvent } from "react";
import Link from "next/link";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Textarea } from "@/components/ui/textarea";
import { http } from "@/lib/api";
import { setVisibleInterval } from "@/lib/polling";

import { Notice } from "./records";
import { seoTaskHref, sitePath, useSEORequest } from "./session";

const adapters = { classic_theme: "经典主题", block_theme: "区块主题", elementor_document: "Elementor 普通文档" };
const kinds = { classic_php: "PHP 模板或部件", classic_css: "主题样式", wp_template: "区块模板",
  wp_template_part: "区块模板部件", elementor_post: "Elementor 文章", elementor_page: "Elementor 页面" };
const capabilities = { php: "修改授权 PHP 模板", css: "修改授权 CSS", block_markup: "修改受管区块",
  elementor_slots: "修改 Elementor 已授权槽位" };
const kindScope: Record<string, [string, string]> = {
  classic_php: ["classic_theme", "php"], classic_css: ["classic_theme", "css"],
  wp_template: ["block_theme", "block_markup"], wp_template_part: ["block_theme", "block_markup"],
  elementor_post: ["elementor_document", "elementor_slots"], elementor_page: ["elementor_document", "elementor_slots"],
};

interface DirectorySettings {
  adapters: string[];
  object_types: string[];
  capabilities: string[];
  themes: string[];
  auto_implement: boolean;
  auto_publish: boolean;
  review_hours: number;
  max_per_hour: number;
  failure_backoff_minutes: number;
  max_repairs: number;
  max_impact_routes?: number;
  batch_window_minutes?: number;
}

interface DirectoryOperation {
  object_key: string;
  native_id: string;
  adapter: string;
  kind: string;
  stylesheet: string;
  source_version: string;
  priority: number;
  basis: string;
  state: string;
  reason?: string;
  next_at?: string;
  next_action?: string;
  last_task_id?: string;
  last_result?: string;
  impact?: {
    coverage: string;
    directory_version: string;
    routes: { path: string; context?: string; relationship?: string }[];
    unresolved?: { path: string; reason: string }[];
  };
}

interface Settings {
  enabled: boolean;
  include_assets: boolean;
  routes: string[];
  asset_prefixes: string[];
  batch_size: number;
  directory_operations?: DirectorySettings;
  interval_hours: number;
  implementation?: { stylesheet: string; routes: string[]; files: string[]; max_repairs: number; auto_publish?: boolean; block_id?: string; elementor_object_id?: number; elementor_attachment_ids?: number[] };

}

interface Source {
  id: string;
  role: string;
  origin: string;
  adapter?: string;
  kind: string;
  relative_path?: string;
  post_id?: number;
  term_id?: number;
  sha256: string;
}

interface Observation {
  route: string;
  status: string;
  reason?: string;
  evidence?: {
    context: string;
    theme: string;
    theme_version: string;
    parent_theme?: string;
    parent_version?: string;
    source: Source;
    parts: Source[];
    builder?: { type: string; version?: string; document_type?: string; status: string; nodes?: unknown[] };
  };
}

interface View {
  policy?: { revision: number; settings: Settings };
  can_manage: boolean;
  routes: { observation: Observation; observed_impact_count: number; observed_at: string; next_at: string;
    edit_verified: boolean; publish_verified: boolean; restore_verified: boolean }[];
  after?: string;
  operations?: DirectoryOperation[];
  operations_after?: string;
  workers?: { installation_id: string; worker_id: string; state: string;
    contract_version?: string; current_version?: string }[];
}

const names: Record<string, string> = {
  ...adapters, ...kinds,
  configured: "已登记", online: "在线", offline: "暂未响应", identity_mismatch: "安装身份不匹配",
  remote_theme_preview_source_missing: "等待相同版本的隔离预览源",
  ready: "待处理", awaiting_policy: "仅发现，等待运营授权", waiting_impact_limit: "等待跨批验证能力",
  running: "正在执行", unchanged: "无需修改", verified: "发布已验证", restored: "已恢复并验证",
  reviewed: "审核完成", failed: "执行失败", conflict: "来源版本冲突", out_of_scope: "当前范围外",
  qa_blocked: "质量审核阻断", delivery_unknown: "原操作结果待核实",
  recapture: "重新采集来源后续试", inspect_original: "核对原任务记录", await_new_basis: "等待新的优化依据",
  backoff: "等待再次检查", waiting_throughput: "等待下一调度名额",
  directory_first_review: "首次运营复查", directory_source_changed: "来源版本变化",
  directory_periodic_review: "定期复查",
  template_impact_exceeds_validation_capacity: "影响范围超过当前站点允许的一次部署容量",
  template_affected_route_outside_scope: "已发现授权范围外的受影响路径",
  template_inventory_incomplete: "页面资产目录尚未完成本轮覆盖",
  template_route_evidence_stale: "等待更新签名来源证据",
  template_route_evidence_missing: "尚未取得签名来源证据",
  template_affected_route_needs_recapture: "等待复查发布或恢复影响的路由",
  template_builder_overlap_requires_adapter: "主题与构建器共同参与渲染，等待兼容适配",
  template_route_exceeds_validation_contract: "路由超出当前发布验证合同",
  template_object_version_inconsistent: "不同路由返回的对象版本不一致",
  template_elementor_canonical_route_unresolved: "Elementor 文档规范路由待确认",
  template_site_hourly_capacity: "已达到站点每小时处理上限",
  template_directory_automatic_disabled: "当前策略只记录候选",
  template_directory_admission_waiting: "等待本轮候选准入",
  template_directory_runner_unavailable: "发布或预览运行器暂不可用",
  template_source_preflight_unavailable: "暂时无法核对原生来源",
  template_directory_retry_needs_recapture: "退避已结束，等待更新本次影响范围的签名证据",
  host_stage_unavailable: "工作流系统阶段暂不可用",
  registry_unavailable: "角色注册暂不可用",
  model_unavailable: "冻结的模型候选暂不可用",
  stage_preparation_timeout: "准备模型请求超时",
  stage_runtime_unavailable: "模型运行器暂不可用",
  workflow_timeout: "工作流执行超时",
  isolated_template_renderer_unavailable: "隔离预览运行器暂不可用",
  template_preview_generation_failed: "暂时无法准备预览版本",
  template_visual_provider_unavailable: "视觉模型服务暂不可用",
  template_visual_model_unavailable: "视觉模型暂不可用",
  template_deployment_worker_unavailable: "部署工作进程暂不可用",
  template_deployment_connection_unavailable: "站点部署连接暂不可用",
  template_source_unavailable: "原生来源暂不可读取",
  template_source_recheck_pending: "等待重新核对原生来源",
  template_capability_unavailable: "暂时无法核对 Bridge 能力",
  template_code_review_blocked: "代码审核未通过",
  template_visual_rejected: "视觉审核未通过",
  template_preview_evidence_unverified: "预览证据未通过核验",
  template_preview_frame_unverified: "预览画面未通过核验",
  template_preview_failed: "候选未通过隔离预览",
  invalid_stage_output: "模型结果不符合阶段合同",
  model_delivery_unknown: "模型请求结果未确认",
  template_visual_unknown: "视觉审核请求结果未确认",
  template_delivery_unknown: "发布结果未确认",
  template_restore_delivery_unknown: "恢复结果未确认",
  template_policy_owner_inactive: "站点运营授权已失效",
  template_release_verified: "已发布并通过公开验证",
  template_release_restored: "已恢复并通过公开验证",
  template_unchanged: "当前版本无需修改",
  root: "主模板", part: "模板部件",
  public_render_failure: "公开页面渲染错误", public_template_discovery_unavailable: "暂时无法核验路由来源",
  template_style_relationship_unresolved: "样式与路由关系待核实",
  resolved: "已确认来源", partial: "部分来源已确认", unsupported: "无法解析当前来源",
  awaiting_adapter: "待接入发现能力", waiting_evidence: "等待证据", not_editable: "不可编辑",
  static_front_page: "静态主页", posts_front_page: "首页文章流", posts_index: "文章索引",
  page: "页面", single: "单篇文章", post_type_archive: "类型归档", taxonomy: "分类或标签",
  author_archive: "作者归档", date_archive: "日期归档", theme_file: "主题文件", database: "数据库覆盖",
  classic_theme: "经典主题源码", block_theme: "区块主题", observe_only: "仅可观察",
  wordpress_template_proof_missing: "公开请求未返回可核验的模板来源",
  wordpress_template_discovery_disabled: "Bridge 模板发现能力未开启",
  wordpress_template_path_unsupported: "当前路径无法进行模板探测",
};

const label = (value: string) => names[value] || value;
const date = (at: string) => new Date(at).toLocaleString("zh-CN", { hour12: false });

export function SEOTemplateSources({ site, settings = false }: { site: string; settings?: boolean }) {
  const [after, setAfter] = useState([""]);
  const [objectAfter, setObjectAfter] = useState([""]);
  const [refresh, setRefresh] = useState(0);
  const path = sitePath(site) + "/template-sources";
  const request = useSEORequest<View>(path + "?" + new URLSearchParams({ after: after.at(-1) ?? "", after_object: objectAfter.at(-1) ?? "" }), refresh);
  useEffect(() => setVisibleInterval(() => setRefresh((n) => n + 1), 20_000), []);
  if (!request?.value) return <Notice error={Boolean(request?.error)}>{request?.error ?? "正在读取模板来源…"}</Notice>;
  const data = request.value;
  if (settings) {
    return <TemplatePolicyForm key={data.policy?.revision ?? 0} data={data} path={path} refresh={() => setRefresh((n) => n + 1)} />;
  }
  return <div className="space-y-4">
    {Boolean(data.workers?.length) && <Card>
      <CardHeader><CardTitle>远程主题 Worker</CardTitle></CardHeader>
      <CardContent className="space-y-2">
        {data.workers?.map((worker) => <section className="rounded-md border p-3 text-sm" key={worker.worker_id}>
          <div className="flex flex-wrap items-center gap-2">
            <span>{worker.worker_id}</span>
            <Badge variant="outline">{label(worker.state)}</Badge>
          </div>
          <p className="mt-1 text-muted-foreground">WordPress 安装 {worker.installation_id}</p>
          {worker.contract_version && <p>通信合同 {worker.contract_version}</p>}
          {worker.current_version && <p className="break-all">当前主题版本 {worker.current_version}</p>}
        </section>)}
      </CardContent>
    </Card>}
    {data.policy?.settings.directory_operations && <Card>
      <CardHeader><CardTitle>模板运营对象</CardTitle></CardHeader>
      <CardContent className="space-y-3">
        {!data.operations?.length && <p className="text-sm text-muted-foreground">等待目录确认授权范围内的对象。</p>}
        {data.operations?.map((object) => <DirectoryObject key={object.object_key} object={object} site={site} />)}
        {(objectAfter.length > 1 || data.operations_after) && <div className="flex gap-2">
          <Button size="sm" variant="outline" disabled={objectAfter.length < 2} onClick={() => setObjectAfter((value) => value.slice(0, -1))}>上一页</Button>
          <Button size="sm" variant="outline" disabled={!data.operations_after} onClick={() => data.operations_after && setObjectAfter((value) => [...value, data.operations_after!])}>下一页</Button>
        </div>}
      </CardContent>
    </Card>}
    <Card>
    <CardHeader><CardTitle>实际模板来源</CardTitle></CardHeader>
    <CardContent className="space-y-3">
      {data.routes.length === 0 && <p className="text-sm text-muted-foreground">{data.policy?.settings.enabled ? "等待采集实际展示来源。" : "模板来源发现未启用。"}</p>}
      {data.routes.map(({ observation, observed_impact_count, observed_at, next_at, edit_verified, publish_verified, restore_verified }) => {
        const evidence = observation.evidence;
        const configured = data.policy?.settings.implementation;
        const editable = observation.status === "resolved" && configured?.routes.includes(observation.route);
        return <details className="rounded-md border p-3 text-sm" key={observation.route}>
          <summary className="cursor-pointer break-words"><code>{observation.route}</code> · {label(observation.status)}
            {evidence && <> · {label(evidence.context)} · {evidence.theme}</>}
          </summary>
          <div className="mt-3 space-y-2">
            {observation.reason && <p>{label(observation.reason)}</p>}
            {evidence && <>
              <div className="flex flex-wrap gap-2">
                <Badge variant="outline">{edit_verified ? "候选编辑已验证" : editable ? "已授权生成编辑候选" : "来源观察"}</Badge>
                {editable && configured?.auto_publish && <Badge variant="outline">{publish_verified ? "自动发布已验证" : "自动发布待验证"}</Badge>}
                {restore_verified && <Badge variant="outline">已完成恢复验收</Badge>}
              </div>
              <p>主题 {evidence.theme} {evidence.theme_version}{evidence.parent_theme && evidence.parent_theme !== evidence.theme &&
                <> · 父主题 {evidence.parent_theme} {evidence.parent_version}</>}</p>
              {evidence.source?.id && <SourceLine source={evidence.source} />}
              {evidence.parts?.map((part) => <SourceLine source={part} key={part.id} />)}
              {evidence.builder && <p>构建器 {evidence.builder.type} {evidence.builder.version} · {evidence.builder.document_type || "文档待识别"} · 已识别组件 {evidence.builder.nodes?.length ?? 0}</p>}
              <p>已观察到使用该主模板的路径 {observed_impact_count} 个</p>
            </>}
            <p className="text-xs text-muted-foreground">采集于 {date(observed_at)} · 下次采集 {date(next_at)}</p>
          </div>
        </details>;
      })}
      {(after.length > 1 || data.after) && <div className="flex gap-2">
        <Button size="sm" variant="outline" disabled={after.length < 2} onClick={() => setAfter((value) => value.slice(0, -1))}>上一页</Button>
        <Button size="sm" variant="outline" disabled={!data.after} onClick={() => data.after && setAfter((value) => [...value, data.after!])}>下一页</Button>
      </div>}
    </CardContent>
  </Card>
  </div>;
}

function DirectoryObject({ object, site }: { object: DirectoryOperation; site: string }) {
  const routes = object.impact?.routes ?? [];
  const unresolved = object.impact?.unresolved ?? [];
  return <section className="rounded-md border p-3 text-sm">
    <div className="flex flex-wrap items-center gap-2">
      <span className="break-all font-medium">{object.native_id.split("//").at(-1)}</span>
      <Badge variant="outline">{label(object.kind)}</Badge>
      <Badge variant="secondary">{label(object.state)}</Badge>
    </div>
    <p className="mt-2 text-muted-foreground">{label(object.adapter)} · {object.stylesheet} · {label(object.basis)} · 优先级 {object.priority}</p>
    {object.reason && <p className="mt-1">{label(object.reason)}</p>}
    {(object.next_at || object.next_action) && <p className="mt-1 text-muted-foreground">
      {object.next_action ? label(object.next_action) : "下次处理"}{object.next_at && <> · {date(object.next_at)}</>}
    </p>}
    {(object.last_result || object.last_task_id) && <p className="mt-1 flex flex-wrap gap-2">
      {object.last_result && <span>最近结果 {label(object.last_result)}</span>}
      {object.last_task_id && <Link href={seoTaskHref(site, object.last_task_id)} className="underline">查看最近任务</Link>}
    </p>}
    <details className="mt-2">
      <summary className="cursor-pointer">影响范围 · 已确认 {routes.length} · 待解析 {unresolved.length}</summary>
      <ul className="mt-2 space-y-1 break-all">
        {routes.map((item) => <li key={item.path}>{item.path}{item.context && <> · {label(item.context)}</>}
          {item.relationship && <> · {label(item.relationship)}</>}</li>)}
        {unresolved.map((item) => <li key={item.path + item.reason}>{item.path} · {label(item.reason)}</li>)}
      </ul>
    </details>
    <details className="mt-2 text-muted-foreground">
      <summary className="cursor-pointer">诊断信息</summary>
      <p className="break-all">对象键 {object.object_key}</p>
      <p className="break-all">来源版本 {object.source_version}</p>
      {object.impact && <>
        <p>目录覆盖 {object.impact.coverage === "complete" ? "授权范围已确认" : "仍有关系待核对"}</p>
        <p className="break-all">目录水位 {object.impact.directory_version}</p>
      </>}
      {object.last_task_id && <p className="break-all">最近任务 {object.last_task_id}</p>}
    </details>
  </section>;
}

function SourceLine({ source }: { source: Source }) {
  return <div className="flex flex-wrap items-center gap-2">
    <Badge variant="outline">{label(source.origin)}</Badge>
    <code className="break-all">{source.relative_path || source.id}</code>
    {source.adapter && <span>{label(source.adapter)}</span>}
    <code className="text-xs text-muted-foreground" title={source.sha256}>{source.sha256.slice(0, 12)}</code>
  </div>;
}

function TemplatePolicyForm({ data, path, refresh }: { data: View; path: string; refresh: () => void }) {
  const initial: Settings = data.policy?.settings ?? { enabled: false, include_assets: true, routes: ["/"], asset_prefixes: ["/"], batch_size: 6, interval_hours: 24 };
  const [policy, setPolicy] = useState(initial);
  const [routes, setRoutes] = useState(initial.routes?.join("\n") ?? "/");
  const [prefixes, setPrefixes] = useState(initial.asset_prefixes?.join("\n") ?? "/");
  const [mode, setMode] = useState(initial.directory_operations ? "directory" : initial.implementation ? "fixed" : "observe");
  const [directory, setDirectory] = useState<DirectorySettings>(initial.directory_operations ?? {
    adapters: Object.keys(adapters), object_types: Object.keys(kinds), capabilities: Object.keys(capabilities), themes: [],
    auto_implement: true, auto_publish: false, review_hours: 24, max_per_hour: 4, failure_backoff_minutes: 30, max_repairs: 1,
  });
  const [themes, setThemes] = useState(initial.directory_operations?.themes.join("\n") ?? "");
  const [implementation, setImplementation] = useState(initial.implementation ?? { stylesheet: "", routes: ["/"], files: [], max_repairs: 1, auto_publish: false, block_id: "", elementor_object_id: 0, elementor_attachment_ids: [] });
  const [files, setFiles] = useState(initial.implementation?.files.join("\n") ?? "");
  const [impact, setImpact] = useState(initial.implementation?.routes.join("\n") ?? "/");
  const [attachments, setAttachments] = useState(initial.implementation?.elementor_attachment_ids?.join("\n") ?? "");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const availableKinds = Object.fromEntries(Object.entries(kinds).filter(([key]) => {
    const [adapter, capability] = kindScope[key];
    return directory.adapters.includes(adapter) && directory.capabilities.includes(capability);
  }));
  function updateDirectoryScope(next: DirectorySettings) {
    const objectTypes = next.object_types.filter((key) => {
      const [adapter, capability] = kindScope[key];
      return next.adapters.includes(adapter) && next.capabilities.includes(capability);
    });
    setDirectory({ ...next, object_types: objectTypes });
  }
  function lines(text: string) {
    return text.split("\n").map((line) => line.trim()).filter(Boolean);
  }
  async function save(event: FormEvent) {
    event.preventDefault();
    setBusy(true);
    setError("");
    try {
      await http(path + "/policy", { method: "PUT", body: JSON.stringify({ expected_revision: data.policy?.revision ?? 0,
        settings: { ...policy, routes: lines(routes), asset_prefixes: lines(prefixes),
          directory_operations: policy.enabled && mode === "directory" ? { ...directory, themes: lines(themes) } : undefined,
          implementation: policy.enabled && mode === "fixed" ? { ...implementation,
            block_id: implementation.block_id?.trim() || undefined,
            files: implementation.elementor_object_id ? ["document.json"] : implementation.block_id?.trim() ? ["template.html"] : lines(files),
            elementor_attachment_ids: implementation.elementor_object_id ? lines(attachments).map(Number) : undefined, routes: lines(impact) } : undefined } }) });
      refresh();
    } catch (failure) {
      setError(failure instanceof Error ? failure.message : String(failure));
    } finally {
      setBusy(false);
    }
  }
  return <Card>
    <CardHeader><CardTitle>模板来源采集策略</CardTitle></CardHeader>
    <CardContent>
      <form onSubmit={save} className="space-y-3">
        <fieldset className="grid gap-3 text-sm sm:grid-cols-2" disabled={!data.can_manage || busy}>
          <label className="flex items-center gap-2"><input type="checkbox" checked={policy.enabled} onChange={(e) => setPolicy({ ...policy, enabled: e.target.checked })} />启用模板来源采集</label>
          <label className="flex items-center gap-2"><input type="checkbox" checked={policy.include_assets} onChange={(e) => setPolicy({ ...policy, include_assets: e.target.checked })} />纳入页面目录中的路径</label>
          <label className="space-y-1">主页、分类和归档等额外路径，每行一个<Textarea rows={4} value={routes} onChange={(e) => setRoutes(e.target.value)} /></label>
          <label className="space-y-1">目录范围，每行一个<Textarea rows={4} value={prefixes} onChange={(e) => setPrefixes(e.target.value)} /></label>
          <label className="space-y-1">每批路径数<Input type="number" min={1} max={12} value={policy.batch_size} onChange={(e) => setPolicy({ ...policy, batch_size: Number(e.target.value) })} /></label>
          <label className="space-y-1">采集间隔（小时）<Input type="number" min={1} max={720} value={policy.interval_hours} onChange={(e) => setPolicy({ ...policy, interval_hours: Number(e.target.value) })} /></label>
        </fieldset>
        <fieldset className="grid gap-3 border-t pt-3 text-sm sm:grid-cols-2" disabled={!data.can_manage || busy}>
          <label className="space-y-1">模板运营模式
            <select className="block h-9 w-full rounded-md border bg-background px-3" value={mode} onChange={(e) => setMode(e.target.value)}>
              <option value="observe">仅采集来源</option>
              <option value="directory">从目录自动选择对象</option>
              <option value="fixed">固定实施目标</option>
            </select>
          </label>
          {mode === "directory" && <>
            <label className="space-y-1">授权主题，每行一个<Textarea required={policy.enabled} rows={3} value={themes} onChange={(e) => setThemes(e.target.value)} /></label>
            <DirectoryChoices title="允许的适配器" choices={adapters} selected={directory.adapters} update={(value) => updateDirectoryScope({ ...directory, adapters: value })} />
            <DirectoryChoices title="可修改能力" choices={capabilities} selected={directory.capabilities} update={(value) => updateDirectoryScope({ ...directory, capabilities: value })} />
            <DirectoryChoices title="允许的对象类型" choices={availableKinds} selected={directory.object_types} update={(value) => setDirectory({ ...directory, object_types: value })} />
            <label className="flex items-center gap-2"><input type="checkbox" checked={directory.auto_implement} onChange={(e) => setDirectory({ ...directory, auto_implement: e.target.checked, auto_publish: directory.auto_publish && e.target.checked })} />自动生成和审核候选</label>
            <label className="flex items-center gap-2"><input type="checkbox" disabled={!directory.auto_implement} checked={directory.auto_publish} onChange={(e) => setDirectory({ ...directory, auto_publish: e.target.checked })} />自动发布通过验证的候选</label>
            <label className="space-y-1">复查间隔（小时）<Input type="number" min={1} max={720} value={directory.review_hours}
              onChange={(e) => setDirectory({ ...directory, review_hours: Number(e.target.value) })} /></label>
            <label className="space-y-1">每小时最多处理<Input type="number" min={1} max={12} value={directory.max_per_hour}
              onChange={(e) => setDirectory({ ...directory, max_per_hour: Number(e.target.value) })} /></label>
            <label className="space-y-1">失败退避（分钟）<Input type="number" min={1} max={1440} value={directory.failure_backoff_minutes}
              onChange={(e) => setDirectory({ ...directory, failure_backoff_minutes: Number(e.target.value) })} /></label>
            <label className="space-y-1">影响路由上限<Input type="number" min={1} max={512} value={directory.max_impact_routes || 100}
              onChange={(e) => {
                const limit = Number(e.target.value);
                setDirectory({ ...directory, max_impact_routes: limit,
                  batch_window_minutes: limit > 100 ? Math.max(60, directory.batch_window_minutes ?? 20) : directory.batch_window_minutes });
              }} /></label>
            <label className="space-y-1">批次执行窗口（分钟）<Input type="number" min={(directory.max_impact_routes ?? 100) > 100 ? 60 : 20} max={180}
              value={directory.batch_window_minutes || 20}
              onChange={(e) => setDirectory({ ...directory, batch_window_minutes: Number(e.target.value) })} /></label>
            <label className="space-y-1">候选修复上限<Input type="number" min={0} max={2} value={directory.max_repairs}
              onChange={(e) => setDirectory({ ...directory, max_repairs: Number(e.target.value) })} /></label>
          </>}
          {mode === "fixed" && <>
            <label className="flex items-center gap-2"><input type="checkbox" checked={Boolean(implementation.auto_publish)}
              onChange={(e) => setImplementation({ ...implementation, auto_publish: e.target.checked })} />授权已验证候选自动发布</label>
            <label className="space-y-1">已登记主题标识<Input required value={implementation.stylesheet} onChange={(e) => setImplementation({ ...implementation, stylesheet: e.target.value })} /></label>
            <label className="space-y-1">自动修复上限<Input type="number" min={0} max={2} value={implementation.max_repairs}
              onChange={(e) => setImplementation({ ...implementation, max_repairs: Number(e.target.value) })} /></label>
            <label className="space-y-1">受影响的公开路径，每行一个<Textarea rows={3} value={impact} onChange={(e) => setImpact(e.target.value)} /></label>
            <label className="space-y-1">区块模板原生标识<Input placeholder="主题//模板名称" value={implementation.block_id ?? ""}
              disabled={Boolean(implementation.elementor_object_id)} onChange={(e) => setImplementation({ ...implementation, block_id: e.target.value })} /></label>
            <label className="space-y-1">Elementor 受管文档 ID<Input type="number" min={0} disabled={Boolean(implementation.block_id?.trim())}
              value={implementation.elementor_object_id || ""} onChange={(e) => setImplementation({ ...implementation, elementor_object_id: Number(e.target.value) })} /></label>
            {Boolean(implementation.elementor_object_id) && <label className="space-y-1">批准用于替换图片的现有附件 ID，每行一个
              <Textarea rows={3} value={attachments} onChange={(e) => setAttachments(e.target.value)} /></label>}
            {!implementation.block_id?.trim() && !implementation.elementor_object_id && <label className="space-y-1">已发现并授权的 PHP 或 CSS 文件，每行一个
              <Textarea rows={3} value={files} onChange={(e) => setFiles(e.target.value)} /></label>}
          </>}
        </fieldset>
        {error && <p className="text-sm text-destructive" role="alert">{error}</p>}
        {data.can_manage && <Button type="submit" disabled={busy}>保存模板采集策略</Button>}
      </form>
    </CardContent>
  </Card>;
}

function DirectoryChoices({ title, choices, selected, update }: {
  title: string;
  choices: Record<string, string>;
  selected: string[];
  update: (value: string[]) => void;
}) {
  return <fieldset className="space-y-1 rounded-md border p-2">
    <legend className="px-1">{title}</legend>
    {Object.entries(choices).map(([key, name]) => <label key={key} className="flex items-center gap-2">
      <input type="checkbox" checked={selected.includes(key)}
        onChange={(e) => update(e.target.checked ? [...selected, key] : selected.filter((value) => value !== key))} />
      {name}
    </label>)}
  </fieldset>;
}
