"use client";

import { useEffect, useState, type FormEvent } from "react";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Textarea } from "@/components/ui/textarea";
import { http } from "@/lib/api";
import { setVisibleInterval } from "@/lib/polling";

import { Notice } from "./records";
import { sitePath, useSEORequest } from "./session";

interface Settings {
  enabled: boolean;
  include_assets: boolean;
  routes: string[];
  asset_prefixes: string[];
  batch_size: number;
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
}

const names: Record<string, string> = {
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
  const [refresh, setRefresh] = useState(0);
  const path = sitePath(site) + "/template-sources";
  const request = useSEORequest<View>(path + "?" + new URLSearchParams({ after: after.at(-1) ?? "" }), refresh);
  useEffect(() => setVisibleInterval(() => setRefresh((n) => n + 1), 20_000), []);
  if (!request?.value) return <Notice error={Boolean(request?.error)}>{request?.error ?? "正在读取模板来源…"}</Notice>;
  const data = request.value;
  if (settings) {
    return <TemplatePolicyForm key={data.policy?.revision ?? 0} data={data} path={path} refresh={() => setRefresh((n) => n + 1)} />;
  }
  return <Card>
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
  </Card>;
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
  const [implement, setImplement] = useState(Boolean(initial.implementation));
  const [implementation, setImplementation] = useState(initial.implementation ?? { stylesheet: "", routes: ["/"], files: [], max_repairs: 1, auto_publish: false, block_id: "", elementor_object_id: 0, elementor_attachment_ids: [] });
  const [files, setFiles] = useState(initial.implementation?.files.join("\n") ?? "");
  const [impact, setImpact] = useState(initial.implementation?.routes.join("\n") ?? "/");
  const [attachments, setAttachments] = useState(initial.implementation?.elementor_attachment_ids?.join("\n") ?? "");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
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
          implementation: policy.enabled && implement ? { ...implementation,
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
          <label className="flex items-center gap-2"><input type="checkbox" checked={implement} onChange={(e) => setImplement(e.target.checked)} />允许主题或受管构建器文档生成候选</label>
          <label className="flex items-center gap-2"><input type="checkbox" disabled={!implement} checked={Boolean(implementation.auto_publish)}
            onChange={(e) => setImplementation({ ...implementation, auto_publish: e.target.checked })} />授权已验证候选自动发布</label>
          {implement && <>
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
