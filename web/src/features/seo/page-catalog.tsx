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

interface Settings {
  enabled: boolean;
  include_existing: boolean;
  include_system: boolean;
  auto_update: boolean;
  object_types: string[];
  directory_prefixes: string[];
  fields: string[];
  inventory_hours: number;
  inventory_batch: number;
  check_hours: number;
  check_batch: number;
  daily_updates: number;
  evidence_max_age_hours: number;
  timezone: string;
}

interface Catalog {
  policy?: { revision: number; settings: Settings };
  can_manage: boolean;
  assets: {
    object_id: number; object_type: string; path: string; title: string;
    capability: string; managed_source?: string; asset_state: string; result: string; failure?: string;
    last_checked_at?: string; next_due_at?: string; reasons?: string[]; update_task_id?: string;
  }[];
  counts: Record<string, number>;
  after_id?: number;
  scanning: boolean;
  scan_objects: number;
  last_full_at?: string;
  last_completed_at?: string;
  next_scan_at?: string;
  next_check_at?: string;
  scan_failure?: string;
  active_task?: string;
}

const defaultSettings: Settings = {
  enabled: false, include_existing: false, include_system: true, auto_update: false,
  object_types: ["post", "page"], directory_prefixes: ["/"], fields: ["body"],
  inventory_hours: 24, inventory_batch: 25, check_hours: 168, check_batch: 6,
  daily_updates: 4, evidence_max_age_hours: 72, timezone: "UTC",
};

const states: Record<string, string> = {
  template_release_verified: "主题已发布并回读验证", template_release_restored: "主题已条件恢复并回读验证",
  template_delivery_unknown: "主题发布待对账", template_readback_pending: "主题发布等待公开回读",
  template_restore_pending: "等待原操作恢复", template_restore_readback_pending: "主题恢复等待公开回读",
  template_restore_delivery_unknown: "恢复响应待核对原操作", template_restore_evidence_missing: "缺少已验证恢复凭据",
  template_restore_public_mismatch: "原生对象已恢复，公开读回仍不一致",
  template_release_conflict: "主题版本冲突",
  template_deployment_rejected: "Bridge 明确拒绝部署", template_release_rejected: "主题工作进程拒绝部署",
  template_restore_rejected: "主题工作进程拒绝恢复", template_source_changed: "主题来源版本已变化",
  template_scope_changed: "模板策略或发布授权已变化", template_apply_permit_expired: "许可过期并确认未执行",
  template_pilot_authority_unavailable: "当前站点发布授权不可用", template_restore_authority_changed: "当前授权已变更，停止自动恢复",
  template_worker_membership_changed: "登记的节点与任务冻结范围不一致",
  template_worker_enrollment_unavailable: "当前无法访问已登记节点",
  template_worker_receipt_unavailable: "暂时无法读取节点回执",
  template_worker_waiting_retry: "已核对当前版本，等待续接原发布操作",
  template_worker_version_unavailable: "暂时无法读取节点主题版本",
  template_worker_version_conflict: "节点当前版本与原操作冲突",
  template_worker_observation_pending: "节点操作可能刚刚提交，继续核对原回执",
  template_worker_conflict_corrected: "已用原操作回执和当前版本纠正先前冲突",
  template_worker_atomic_conflict: "同一次节点观察确认版本与原操作不一致",
  template_worker_receipt_conflict: "节点回执与冻结版本不匹配",
  template_worker_apply_permit_expired: "节点发布许可已过期",
  template_worker_scope_rejected: "节点拒绝授权范围",
  template_worker_apply_response_unknown: "节点发布响应待核对",
  template_worker_restore_response_unknown: "节点恢复响应待核对",
  template_remote_worker_readback_unavailable: "等待节点版本回读",
  template_remote_worker_version_changed: "节点版本已变化",
  template_partial_restore_conflict: "可恢复节点已处理，仍有独立版本冲突",
  template_batch_pending: "等待执行下一批",
  template_batch_evidence_expired: "批次证据已过期，等待重新取证",
  template_batch_bridge_upgrade_required: "Bridge 需要支持跨批发布许可",
  template_original_public_unverified: "暂时无法核实发布前的公开页面",
  public_readback_batch_verified: "本批公开验证通过",
  template_readback_expired: "原操作回读时限已到",
  template_readback_receipt_changed: "原操作回执身份已变化",
  template_readback_evidence_changed: "原操作批次证据已变化",
  template_readback_authority_changed: "连接已变更，无法继续原回读", template_source_recheck_pending: "等待重新核对主题来源",
  template_deployment_authority_changed: "部署授权已变更",
  public_render_mismatch: "公开渲染与批准版本不同，等待缓存收敛",
  public_render_unavailable: "暂时无法读取公开渲染", native_object_unavailable: "暂时无法读取原生对象",
  public_render_failure: "公开页面渲染错误，等待核实是否需要恢复",
  public_template_discovery_unavailable: "暂时无法核验签名路由来源",
  template_style_relationship_unresolved: "样式与路由关系待核实",
  public_elementor_slots_unavailable: "暂时无法读取 Elementor 公开字段",
  public_elementor_slots_mismatch: "Elementor 公开字段与批准版本不同",
  native_object_version_changed: "原生对象版本已变化", conditional_restore_prepared: "条件恢复已预留",
  conditional_restore_authority_changed: "条件恢复的当前授权已变更",
  native_and_public_readback_verified: "原生对象和公开页面均已验证",
  restored_native_public_mismatch: "条件恢复后公开渲染持续不一致",
  worker_response_unavailable: "主题工作进程响应不明", workflow_timeout: "任务时限已到",
  total: "总资产", checked: "已检查", pending: "待检查", recorded: "已归档", checked_page: "已检查", inventory_absent: "等待核实目录缺失",
  unchanged: "无需修改", opportunity: "待优化", executing: "执行中", verified: "已验证更新", verified_update: "已验证更新",
  issues_resolved: "原问题已解决", issues_partially_resolved: "部分问题仍在", issues_unresolved: "当前提案无法修复",
  page_issues_unresolved: "原问题仍在，等待内容、证据或能力变化", optimization_outcome_pending: "已写入，等待发布后搜索数据",
  search_observation_waiting_window: "等待发布后的两个相邻完整七日统计窗口",
  managed_link_target_changed: "引用目标变化，等待重新采集", no_optimization_needed: "无需修改",
  waiting_evidence: "等待证据", unsupported: "暂不支持", out_of_scope: "范围外", conflict: "对象冲突",
  missing: "页面已移除", redirected: "规范地址已变更", published: "已发布",
  managed_update: "支持受控更新", scope_excluded: "Bridge 范围外", unsupported_body: "正文类型暂不支持",
  unsupported_permalink: "固定链接暂不支持", wordpress_author_unassigned: "对象无有效作者", system: "系统创建", existing: "已纳入存量对象",
  topic_update_existing: "主题审核建议更新旧文", image_alt_missing: "图片缺少 Alt 属性",
  heading_level_gap: "标题层级跳级", link_destination_missing: "链接缺少目标",
  link_target_missing: "站内链接目标已移除", search_clicks_declined: "可比较统计窗口点击下降",
  page_outside_operation_scope: "页面超出自动运营范围",
  wordpress_inventory_capability_missing: "Bridge 未启用目录读取",
  wordpress_object_version_changed: "对象版本变化，等待重新采集",
  wordpress_object_identity_changed: "WordPress 对象已不可按原身份读取",
  wordpress_identity_or_version_changed: "连接身份或对象版本发生变化",
  wordpress_temporarily_unavailable: "WordPress 暂不可用",
  wordpress_authorization_rejected: "WordPress 拒绝当前凭据",
  wordpress_body_contract_unsupported: "当前正文无法按受控块合同编辑",
  public_page_unavailable: "公开页面暂不可用",
  public_body_stale: "公开正文与 WordPress 当前版本不一致",
  public_body_unknown: "暂无法可靠识别公开正文",
  public_page_canonical_changed: "公开页面规范地址已变更",
  public_page_missing: "公开页面已移除",
};

export const pageCatalogStateLabel = (state: string) => states[state] ?? state;
const date = (at?: string) => at ? new Date(at).toLocaleString("zh-CN", { hour12: false }) : "—";

export function SEOPageCatalog({ site, mode }: { site: string; mode: "assets" | "sync" | "findings" | "policy" | "workspace" }) {
  const [after, setAfter] = useState<number[]>([0]);
  const [refresh, setRefresh] = useState(0);
  const path = sitePath(site) + "/page-catalog";
  const query = new URLSearchParams({ after: String(after[after.length - 1]), ...(mode === "findings" ? { filter: "opportunities" } : {}) });
  const request = useSEORequest<Catalog>(path + "?" + query, refresh);
  useEffect(() => setVisibleInterval(() => setRefresh((n) => n + 1), 15_000), []);

  if (!request?.value) return <Notice error={Boolean(request?.error)}>{request?.error || "正在读取页面运营状态…"}</Notice>;
  const data = request.value;
  if (mode === "policy") {
    return <PageOperationsPolicy key={data.policy?.revision ?? 0} path={path} data={data} onSave={() => setRefresh((n) => n + 1)} />;
  }
  const list = mode === "assets" || mode === "findings";
  const names = { assets: "WordPress 页面目录", sync: "目录与页面检查进度", findings: "页面优化机会", workspace: "存量页面更新队列" };
  return (
    <Card>
      <CardHeader><CardTitle>{names[mode]}</CardTitle></CardHeader>
      <CardContent className="space-y-4">
        {!data.policy?.settings.enabled && <p className="text-sm text-muted-foreground">页面自动运营未启用。</p>}
        <dl className="grid grid-cols-2 gap-x-4 gap-y-2 text-sm sm:grid-cols-3 lg:grid-cols-5">
          {["total", "checked", "unchanged", "opportunity", "executing", "verified", "issues_partially_resolved", "issues_unresolved", "optimization_outcome_pending", "waiting_evidence", "unsupported", "out_of_scope"].map((key) => (
            <div key={key} className="flex justify-between gap-2 border-b pb-1"><dt>{pageCatalogStateLabel(key)}</dt><dd className="tabular-nums">{data.counts[key] ?? 0}</dd></div>
          ))}
        </dl>
        {mode === "sync" && <dl className="grid grid-cols-2 gap-x-4 gap-y-1 text-sm sm:grid-cols-[auto_1fr]">
          <dt>本轮枚举进度</dt><dd>{data.scan_objects} 个对象 · {data.scanning ? "分页进行中" : data.last_completed_at ? "本轮已结束" : "尚未完成扫描"}</dd>
          <dt>上次完整扫描</dt><dd>{date(data.last_full_at)}</dd>
          <dt>上次增量或完整扫描</dt><dd>{date(data.last_completed_at)}</dd>
          <dt>下次扫描</dt><dd>{date(data.next_scan_at)}</dd>
          <dt>下次页面检查</dt><dd>{date(data.next_check_at)}</dd>
          {data.scan_failure && <><dt>等待原因</dt><dd>{pageCatalogStateLabel(data.scan_failure)}</dd></>}
        </dl>}
        {data.active_task && <Link className="text-sm underline" href={seoTaskHref(site, data.active_task)}>查看当前目录或检查任务</Link>}
        {list && data.assets.length === 0 && <p className="text-sm text-muted-foreground">{mode === "findings" ? "当前没有待处理的页面优化机会。" : "当前没有已归档的 WordPress 对象。"}</p>}
        {list && data.assets.map((asset) => (
          <div key={asset.object_id} className="grid gap-2 border-t pt-3 text-sm sm:grid-cols-[minmax(0,1fr)_auto]">
            <div className="min-w-0 space-y-1">
              <p className="break-words font-medium">{asset.title || asset.path || "无标题"}</p>
              <code className="break-all text-xs text-muted-foreground">{asset.path || "—"} · {asset.object_type === "page" ? "页面" : "文章"} #{asset.object_id}</code>
              {asset.reasons?.length ? <p>{asset.reasons.map(pageCatalogStateLabel).join("、")}</p> : asset.failure && <p>{pageCatalogStateLabel(asset.failure)}</p>}
              {asset.update_task_id && <Link className="underline" href={seoTaskHref(site, asset.update_task_id)}>查看更新任务</Link>}
            </div>
            <div className="space-y-1 text-xs text-muted-foreground">
              <div className="flex flex-wrap gap-1">
                <Badge variant="outline">{pageCatalogStateLabel(asset.asset_state === "published" ? asset.result : asset.asset_state)}</Badge>
                <Badge variant="outline">{pageCatalogStateLabel(asset.managed_source || asset.capability)}</Badge>
              </div>
              <p>最近检查 {date(asset.last_checked_at)}</p><p>下次检查 {date(asset.next_due_at)}</p>
            </div>
          </div>
        ))}
        {list && (after.length > 1 || data.after_id) && <div className="flex gap-2">
          <Button variant="outline" size="sm" disabled={after.length < 2} onClick={() => setAfter((pages) => pages.slice(0, -1))}>上一页</Button>
          <Button variant="outline" size="sm" disabled={!data.after_id} onClick={() => data.after_id && setAfter((pages) => [...pages, data.after_id!])}>下一页</Button>
        </div>}
      </CardContent>
    </Card>
  );
}

function PageOperationsPolicy({ path, data, onSave }: { path: string; data: Catalog; onSave: () => void }) {
  const initial = data.policy?.settings ?? defaultSettings;
  const [settings, setSettings] = useState(initial);
  const [prefixes, setPrefixes] = useState(initial.directory_prefixes?.join("\n") ?? "/");
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");
  function change<K extends keyof Settings>(key: K, value: Settings[K]) {
    setSettings((current) => ({ ...current, [key]: value }));
  }
  function toggle(key: "object_types" | "fields", value: string) {
    const current = settings[key] ?? [];
    change(key, current.includes(value) ? current.filter((entry) => entry !== value) : [...current, value]);
  }
  async function update(event: FormEvent) {
    event.preventDefault();
    setSaving(true);
    setError("");
    setNotice("");
    try {
      await http(path + "/policy", { method: "PUT", body: JSON.stringify({
        expected_revision: data.policy?.revision ?? 0,
        settings: { ...settings, auto_update: settings.enabled && settings.auto_update,
          directory_prefixes: prefixes.split("\n").map((line) => line.trim()).filter(Boolean) },
      }) });
      setNotice("页面运营策略已保存。");
      onSave();
    } catch (failure) {
      setError(failure instanceof Error ? failure.message : String(failure));
    } finally {
      setSaving(false);
    }
  }
  return (
    <Card>
      <CardHeader><CardTitle>页面自动运营策略</CardTitle></CardHeader>
      <CardContent>
        <form className="space-y-4" onSubmit={update}>
          <fieldset className="space-y-4" disabled={!data.can_manage || saving}>
            <div className="grid gap-2 text-sm sm:grid-cols-2">
              {([["enabled", "启用目录和周期检查"], ["include_existing", "纳入已发布的存量对象"],
                ["include_system", "纳入系统创建的对象"], ["auto_update", "允许自动执行通过审核的更新"]] as const).map(([key, label]) => (
                <label className="flex items-center gap-2" key={key}><input type="checkbox" checked={settings[key]} onChange={(event) => change(key, event.target.checked)} />{label}</label>
              ))}
            </div>
            <div className="grid gap-3 text-sm sm:grid-cols-2">
              <div className="space-y-1"><p>允许的对象类型</p>{([["post", "文章"], ["page", "页面"]] as const).map(([value, label]) =>
                <label className="mr-4 inline-flex items-center gap-2" key={value}><input type="checkbox" checked={settings.object_types?.includes(value) ?? false} onChange={() => toggle("object_types", value)} />{label}</label>)}</div>
              <div className="space-y-1"><p>允许更新的原生字段</p>{([["body", "正文"], ["title", "标题"]] as const).map(([value, label]) =>
                <label className="mr-4 inline-flex items-center gap-2" key={value}><input type="checkbox" checked={settings.fields?.includes(value) ?? false} onChange={() => toggle("fields", value)} />{label}</label>)}</div>
            </div>
            <label className="block space-y-1 text-sm">允许的目录，每行一个，以 / 结尾<Textarea value={prefixes} onChange={(event) => setPrefixes(event.target.value)} rows={3} /></label>
            <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-3">
              {([["inventory_hours", "目录同步间隔（小时）", 1, 168], ["inventory_batch", "目录每批对象数", 1, 50],
                ["check_hours", "页面复核间隔（小时）", 1, 720], ["check_batch", "检查每批页面数", 1, 12],
                ["daily_updates", "每日更新上限", 0, 60], ["evidence_max_age_hours", "证据有效期（小时）", 1, 720]] as const).map(([key, label, min, max]) => (
                <label className="space-y-1 text-sm" key={key}>{label}<Input type="number" min={min} max={max} value={settings[key]} onChange={(event) => change(key, Number(event.target.value))} /></label>
              ))}
              <label className="space-y-1 text-sm">每日额度时区<Input value={settings.timezone} onChange={(event) => change("timezone", event.target.value)} required /></label>
            </div>
          </fieldset>
          {error && <p className="text-sm text-destructive" role="alert">{error}</p>}
          {notice && <p className="text-sm" role="status">{notice}</p>}
          {data.can_manage ? <Button type="submit" disabled={saving}>保存页面策略</Button> : <p className="text-sm text-muted-foreground">站点所有者可保存此策略。</p>}
        </form>
      </CardContent>
    </Card>
  );
}
