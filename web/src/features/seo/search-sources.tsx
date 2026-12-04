"use client";

import Link from "next/link";
import { useEffect, useRef, useState, type FormEvent } from "react";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Textarea } from "@/components/ui/textarea";
import { http } from "@/lib/api";
import { setVisibleInterval } from "@/lib/polling";

import { Notice } from "./records";
import { seoTaskHref, sitePath, useSEORequest, type SEOSite } from "./session";

type SourceName = "gsc" | "market" | "pages";
interface SourceSettings {
  automatic: boolean;
  required?: boolean;
  property?: string;
  location_code?: number;
  language_code?: string;
  device?: string;
  keywords?: string[];
  seeds?: string[];
}

interface SearchSource {
  source: SourceName;
  revision: number;
  enabled: boolean;
  interval_hours: number;
  status: string;
  settings: SourceSettings;
  reason?: string;
  task_id?: string;
  active_task?: boolean;
  last_success_at?: string;
  next_attempt_at?: string;
  coverage?: { day: string; state: string }[] | null;
  items?: { kind: string; status: string; reason?: string; task_id?: string; last_success_at?: string; next_attempt_at?: string }[];
}

const sourceNames: Record<SourceName, string> = { gsc: "Google Search Console", market: "DataForSEO", pages: "页面采集" };
const itemNames: Record<string, string> = { keyword_metrics: "关键词指标", keyword_suggestions: "市场扩词", serp: "自然搜索结果" };
const sourceStates: Record<string, string> = {
  unconfigured: "未配置", unverified: "待验证", disabled: "已停用", ready: "可用",
  empty: "有效空结果", stale: "已过期", queued: "已排队", dispatching: "同步中", waiting: "等待续接", paused: "已暂停",
  unknown: "结果待核对", failed: "同步失败", revoked: "授权已撤销",
};
const reasons: Record<string, string> = {
  gsc_window_not_final_or_missing: "统计日期尚未定稿或缺少数据",
  gsc_property_denied: "当前 Google 账号无权读取此 Search Console 资源。请核对资源地址，并确认授权账号具有该资源的访问权限。",
  gsc_reauthorize: "Google 拒绝了令牌刷新。再次同步可查看更具体的原因。",
  gsc_oauth_invalid_grant: "Google 拒绝了刷新令牌。请先用同一个 OAuth 客户端在授权工具中验证令牌能刷新，再将该客户端的三项凭据一起保存。",
  gsc_oauth_invalid_client: "Google 拒绝了 OAuth 客户端认证。请核对客户端 ID 和密钥是否属于同一个仍启用的客户端。",
  gsc_oauth_invalid_scope: "Google 拒绝了 OAuth 授权范围。请重新授权并选择 Search Console 只读权限（webmasters.readonly）。",
  gsc_oauth_policy_denied: "Google 的组织或应用策略阻止了 OAuth 授权。请使用获准账号，或联系管理员核对授权策略。",
  gsc_oauth_invalid_request: "Google 拒绝了 OAuth 请求参数。请完整填写客户端 ID、密钥和为该客户端生成的刷新令牌。",
  gsc_oauth_http_rejected: "Google 拒绝用刷新令牌换取访问令牌。请核对同一 OAuth 客户端的三项凭据，必要时重新授权。",
  gsc_oauth_access_denied: "Google 在获取访问令牌时拒绝了授权。请核对授权账号和 OAuth 应用的授权设置，再重新授权。",
  gsc_oauth_rate_limited: "Google OAuth 暂时限流。请等待下一次同步。",
  gsc_oauth_unavailable: "暂时无法连接 Google OAuth。请查看下一次同步计划。",
  gsc_oauth_quota_exceeded: "Google 拒绝继续发放访问令牌。请检查 OAuth 客户端所在项目的用量限制。",
  gsc_oauth_request_invalid: "平台无法发起 Google OAuth 请求。请检查同步服务的连接配置。",
  gsc_oauth_invalid_response: "Google OAuth 返回的令牌结果无法使用。请稍后再试，持续失败时联系平台管理员。",
  gsc_oauth_response_too_large: "Google OAuth 返回的结果超出读取上限。请稍后再试，持续失败时联系平台管理员。",
  gsc_property_out_of_scope: "Google 资源与当前站点范围不匹配",
  gsc_scope_no_intersection: "本次路径不在已验证的 Google 资源目录内",
  gsc_rate_limited: "Google Search Console 暂时限流",
  gsc_unavailable: "Google Search Console 暂不可用",
  dataforseo_rate_limited: "DataForSEO 暂时限流",
  dataforseo_access_denied: "DataForSEO 凭据或账户权限无效",
  dataforseo_quota_exceeded: "DataForSEO 账户额度不足",
  dataforseo_task_unavailable: "DataForSEO 任务暂不可用",
  dataforseo_partial_result: "DataForSEO 只返回了部分结果",
  dataforseo_delivery_unknown: "DataForSEO 未确认请求结果及可能费用",
  market_account_busy: "同一市场数据账户正在处理其他请求",
  search_source_authority_changed: "站点或数据源授权已变更",
  search_interrupted: "同步中断，正在等待原任务续接",
  public_page_unavailable: "公开页面暂不可用",
  public_page_scope_or_format: "公开页面地址或返回格式与站点范围不符",
};

function sourceDate(date?: string) {
  return date ? <time dateTime={date}>{new Date(date).toLocaleString("zh-CN", { hour12: false })}</time> : "—";
}

export function SEODataSync({ site }: { site: SEOSite }) {
  const path = sitePath(site.id) + "/autonomous";
  const [revision, setRevision] = useState(0);
  const [refreshing, setRefreshing] = useState(false);
  const permissions = useSEORequest<{ can_manage: boolean }>(path);
  const result = useSEORequest<SearchSource[]>(path + "/search-sources", revision);
  useEffect(() => setVisibleInterval(() => setRevision((n) => n + 1), 12_000), []);
  useEffect(() => { setRefreshing(false); }, [result]);

  if (!result?.value) return <Notice error={Boolean(result?.error)}>{result?.error ?? "正在读取同步状态…"}</Notice>;
  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-center justify-end gap-2">
        <Button size="sm" variant="outline" type="button" disabled={refreshing} onClick={() => {
          setRefreshing(true);
          setRevision((n) => n + 1);
        }}>刷新状态</Button>
      </div>
      <div className="grid gap-4 xl:grid-cols-3">
        {result.value.map((source) => (
          <SourcePanel key={source.source} source={source} site={site} endpoint={path + "/search-sources"}
            canManage={permissions?.value?.can_manage === true}
            onChanged={() => setRevision((n) => n + 1)} />
        ))}
      </div>
    </div>
  );
}

function SourcePanel({ source, site, endpoint, canManage, onChanged }: {
  source: SearchSource; site: SEOSite; endpoint: string; canManage: boolean; onChanged: () => void;
}) {
  const [start, setStart] = useState("");
  const [end, setEnd] = useState("");
  const [queued, setQueued] = useState("");
  const [syncing, setSyncing] = useState(false);
  const [disabling, setDisabling] = useState(false);
  const [error, setError] = useState("");
  const retryKey = useRef<{ body: string; key: string } | null>(null);
  const coverage = Array.isArray(source.coverage) ? source.coverage : [];
  const daysWithMetrics = coverage.filter((day) => day.state === "final").map((day) => day.day).sort();
  const checkedDates = coverage.filter((day) => day.state === "final" || day.state === "empty").map((day) => day.day).sort();
  const task = source.task_id || queued;
  const maySync = source.enabled && !source.active_task && source.status !== "paused" && source.status !== "revoked";

  async function synchronize(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (!maySync || syncing) return;
    setSyncing(true);
    setError("");
    const body = JSON.stringify({ source: source.source, ...(start && end ? { start_date: start, end_date: end } : {}) });
    if (retryKey.current?.body !== body) retryKey.current = { body, key: crypto.randomUUID() };
    try {
      const response = await http<{ id: string }>(endpoint + "/sync", {
        method: "POST", body, headers: { "Idempotency-Key": retryKey.current.key },
      });
      retryKey.current = null;
      setQueued(response.id);
      onChanged();
    } catch (problem) {
      setError(errorMessage(problem));
    } finally {
      setSyncing(false);
    }
  }

  async function disablePausedSource() {
    setDisabling(true);
    setError("");
    try {
      await http(endpoint + "/" + source.source, {
        method: "PUT",
        body: JSON.stringify({
          expected_revision: source.revision, enabled: false,
          interval_hours: source.interval_hours, settings: source.settings,
        }),
      });
      onChanged();
    } catch (problem) {
      setError(errorMessage(problem));
    } finally {
      setDisabling(false);
    }
  }

  return (
    <Card className="min-w-0">
      <CardHeader className="gap-2">
        <CardTitle className="flex flex-wrap items-center gap-2 text-base">
          {sourceNames[source.source]}
          <Badge variant={source.status === "failed" || source.status === "revoked" ? "destructive" : "outline"}>
            {sourceStates[source.status] ?? source.status}
          </Badge>
        </CardTitle>
        {source.reason && <p className="break-words text-muted-foreground text-sm">{reasons[source.reason] ?? source.reason}</p>}
      </CardHeader>
      <CardContent className="space-y-4">
        <dl className="grid grid-cols-[auto_minmax(0,1fr)] gap-x-3 gap-y-2 break-words text-sm">
          <dt>最近成功</dt><dd className="text-muted-foreground">{sourceDate(source.last_success_at)}</dd>
          <dt>下次计划</dt><dd className="text-muted-foreground">{sourceDate(source.next_attempt_at)}</dd>
          <dt>同步策略</dt><dd className="text-muted-foreground">
            {!source.enabled ? "未启用" : source.settings.automatic ? `每 ${source.interval_hours} 小时自动同步` : "手动同步"}
            {source.settings.required && source.enabled ? " · 工作流必需" : ""}
          </dd>
          {source.settings.property && <><dt>资源</dt><dd className="break-all text-muted-foreground">{source.settings.property}</dd></>}
          {source.source === "gsc" && checkedDates.length > 0 && <>
            <dt>定稿窗口</dt><dd>{checkedDates[0]} 至 {checkedDates.at(-1)} · {checkedDates.length} 天</dd>
            <dt>实际指标日期</dt><dd>{daysWithMetrics.length > 0
              ? `${daysWithMetrics[0]} 至 ${daysWithMetrics.at(-1)} · ${daysWithMetrics.length} 天`
              : "范围内无指标行"}</dd>
          </>}
          {source.source === "market" && source.settings.location_code && <>
            <dt>市场范围</dt><dd className="text-muted-foreground">
              地区 {source.settings.location_code} · {source.settings.language_code} · {source.settings.device === "mobile" ? "移动端" : "桌面端"}
            </dd>
            <dt>待同步数据</dt><dd className="text-muted-foreground">
              {source.settings.keywords?.length ? `${source.settings.keywords.length} 个词的指标与自然搜索结果` : ""}
              {source.settings.seeds?.length ? ` · ${source.settings.seeds.length} 个种子的扩词` : ""}
            </dd>
          </>}
          {task && <><dt>{source.active_task ? "当前共享任务" : "最近共享任务"}</dt><dd><Link href={seoTaskHref(site.id, task)} className="break-all underline">{task}</Link></dd></>}
        </dl>
        {source.items?.length ? <ul className="space-y-2 border-t pt-3">
          {source.items.map((item) => <li key={item.kind} className="space-y-1 text-sm">
            <div className="flex items-center justify-between gap-2">
              <span>{itemNames[item.kind] ?? item.kind}</span>
              <Badge variant="outline">{sourceStates[item.status] ?? item.status}</Badge>
            </div>
            {item.reason && <p className="break-words text-muted-foreground">{reasons[item.reason] ?? item.reason}</p>}
            {item.last_success_at && <p className="text-xs text-muted-foreground">最近成功 {sourceDate(item.last_success_at)}</p>}
            {item.next_attempt_at && <p className="text-xs text-muted-foreground">下次尝试 {sourceDate(item.next_attempt_at)}</p>}
            {item.task_id && item.task_id !== task && <Link href={seoTaskHref(site.id, item.task_id)} className="text-xs underline">查看对应任务</Link>}
          </li>)}
        </ul> : null}
        {canManage && site.status === "active" && <>
          <SourceConfig key={source.revision} source={source} endpoint={endpoint} onChanged={onChanged} />
          {source.enabled && <form onSubmit={(event) => void synchronize(event)} className="space-y-3 border-t pt-3">
            {source.source === "gsc" && <div className="grid gap-2 sm:grid-cols-2">
              <label className="space-y-1 text-sm">补采起始日
                <Input type="date" value={start} required={!!end} max={end || undefined} onChange={(event) => setStart(event.target.value)} />
              </label>
              <label className="space-y-1 text-sm">补采结束日
                <Input type="date" value={end} required={!!start} min={start || undefined} onChange={(event) => setEnd(event.target.value)} />
              </label>
            </div>}
            {source.source === "gsc" && <p className="text-xs text-muted-foreground">日期按 Search Console 统计日填写，留空使用默认窗口。</p>}
            <Button variant="outline" type="submit" size="sm" disabled={!maySync || syncing}>
              {syncing ? "正在提交…" : "立即同步一次"}
            </Button>
            {error && <p role="alert" className="break-words text-destructive text-sm">{error}</p>}
            {queued && source.task_id !== queued && <p role="status" className="text-sm text-muted-foreground">
              已提交共享任务 · <Link href={seoTaskHref(site.id, queued)} className="underline">查看任务</Link>
            </p>}
          </form>}
        </>}
        {canManage && site.status !== "active" && source.enabled && <div className="space-y-2 border-t pt-3">
          <Button size="sm" variant="outline" type="button" disabled={disabling} onClick={() => void disablePausedSource()}>停用数据源</Button>
          {error && <p role="alert" className="break-words text-sm text-destructive">{error}</p>}
        </div>}
      </CardContent>
    </Card>
  );
}

function SourceConfig({ source, endpoint, onChanged }: {
  source: SearchSource; endpoint: string; onChanged: () => void;
}) {
  const [enabled, setEnabled] = useState(source.revision ? source.enabled : true);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState("");
  const requiresCredentials = enabled && !source.enabled && source.source !== "pages";
  const settings = source.settings;

  async function save(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const form = event.currentTarget;
    const data = new FormData(form);
    const value = (name: string) => String(data.get(name) ?? "").trim();
    const list = (name: string) => value(name).split(/\r?\n/).map((term) => term.trim()).filter(Boolean);
    const next: SourceSettings = { automatic: data.has("automatic"), required: data.has("required") };
    let credentials: Record<string, string> | undefined;
    if (source.source === "gsc") {
      next.property = value("property");
      if (enabled) credentials = { client_id: value("client_id"), client_secret: value("client_secret"), refresh_token: value("refresh_token") };
    }
    if (source.source === "market") {
      next.location_code = Number(value("location_code"));
      next.language_code = value("language_code");
      next.device = value("device");
      next.keywords = list("keywords");
      next.seeds = list("seeds");
      if (enabled) credentials = { login: value("login"), password: value("password") };
    }
    const rotateCredentials = credentials && Object.values(credentials).some(Boolean);
    if (credentials && rotateCredentials && !Object.values(credentials).every(Boolean)) {
      setError("请完整填写本次要保存的凭据。");
      return;
    }
    if ((next.keywords?.length ?? 0) > 8 || (next.seeds?.length ?? 0) > 4) {
      setError("最多填写 8 个关键词和 4 个扩词种子。");
      return;
    }
    if (enabled && source.source === "market" && !next.keywords?.length && !next.seeds?.length) {
      setError("请填写关键词或扩词种子。");
      return;
    }
    if (next.keywords?.some((term) => Array.from(term).length > 80 || term.split(/\s+/).length > 10)) {
      setError("每个关键词最多 80 个字符、10 个词。");
      return;
    }
    setSaving(true);
    setError("");
    try {
      await http(endpoint + "/" + source.source, {
        method: "PUT",
        body: JSON.stringify({
          expected_revision: source.revision, enabled,
          interval_hours: Number(value("interval_hours")), settings: next,
          ...(rotateCredentials ? { credentials } : {}),
        }),
      });
      for (const input of Array.from(form.querySelectorAll<HTMLInputElement>("input[data-credential]"))) input.value = "";
      onChanged();
    } catch (problem) {
      setError(errorMessage(problem));
    } finally {
      setSaving(false);
    }
  }

  return (
    <details className="rounded-md border">
      <summary className="cursor-pointer px-3 py-2 font-medium text-sm">{source.revision === 0 ? "配置数据源" : "修改同步配置"}</summary>
      <form onSubmit={(event) => void save(event)} className="px-3 pb-3">
        <fieldset disabled={saving} className="space-y-3">
          <label className="flex items-center gap-2 text-sm">
            <input type="checkbox" checked={enabled} onChange={(event) => setEnabled(event.target.checked)} /> 启用数据源
          </label>
          {source.source === "gsc" && <>
            <label className="space-y-1 text-sm">Search Console 资源
              <Input required={enabled} name="property" defaultValue={settings.property ?? ""} placeholder="sc-domain:example.com 或完整 URL 前缀" maxLength={512} />
            </label>
            {enabled && <div className="space-y-1 text-xs text-muted-foreground">
              <p>使用有权读取此资源的 Google 账号授予只读权限 <code className="break-all">https://www.googleapis.com/auth/webmasters.readonly</code>。客户端 ID、密钥和刷新令牌须对应同一个 OAuth 客户端。</p>
              <p>在授权结果中填写 <code>refresh_token</code>。<code>access_token</code> 用于调用接口，授权码用于换取令牌。</p>
              <p>通过 Playground 生成时，请在客户端配置中加入回调地址 <code className="break-all">https://developers.google.com/oauthplayground</code>，再在 Playground 设置中选择使用自己的 OAuth 凭据。</p>
              <a href="https://developers.google.com/oauthplayground/" target="_blank" rel="noopener noreferrer" className="inline-block underline underline-offset-4">
                打开 Google OAuth Playground
              </a>
            </div>}
            {enabled && <CredentialFields required={requiresCredentials} fields={[
              ["client_id", "Google OAuth 客户端 ID", false], ["client_secret", "Google OAuth 客户端密钥", true],
              ["refresh_token", "Google OAuth 刷新令牌", true],
            ]} />}
          </>}
          {source.source === "market" && <>
            <div className="grid gap-2 sm:grid-cols-2">
              <label className="space-y-1 text-sm">DataForSEO 地区代码
                <Input required={enabled} name="location_code" type="number" min={1} max={99999} defaultValue={settings.location_code} />
              </label>
              <label className="space-y-1 text-sm">语言代码
                <Input required={enabled} name="language_code" defaultValue={settings.language_code ?? ""} placeholder="使用供应方支持的代码" maxLength={12} />
              </label>
            </div>
            <label className="block space-y-1 text-sm">Google 自然搜索设备
              <select name="device" className="h-9 w-full rounded-md border bg-background px-2" defaultValue={settings.device ?? "desktop"}>
                <option value="desktop">桌面端</option><option value="mobile">移动端</option>
              </select>
            </label>
            <label className="space-y-1 text-sm">关键词指标与搜索结果
              <Textarea name="keywords" defaultValue={settings.keywords?.join("\n")} placeholder="每行一个关键词，最多 8 个" />
            </label>
            <label className="space-y-1 text-sm">扩词种子
              <Textarea name="seeds" defaultValue={settings.seeds?.join("\n")} placeholder="每行一个种子，最多 4 个" />
            </label>
            {enabled && <CredentialFields required={requiresCredentials} fields={[
              ["login", "DataForSEO API 登录名", false], ["password", "DataForSEO API 密码", true],
            ]} />}
          </>}
          {source.source === "pages" && <p className="text-sm text-muted-foreground">按当前站点的已批准路径采集公开页面。</p>}
          <label className="flex items-center gap-2 text-sm">
            <input type="checkbox" name="automatic" defaultChecked={source.revision === 0 || settings.automatic} /> 按计划自动同步
          </label>
          <label className="space-y-1 text-sm">同步间隔（小时）
            <Input required type="number" name="interval_hours" min={1} max={720} defaultValue={source.interval_hours || 24} />
          </label>
          <label className="flex items-center gap-2 text-sm">
            <input type="checkbox" name="required" defaultChecked={settings.required ?? false} /> 在适用工作流中要求此项证据
          </label>
          {error && <p role="alert" className="break-words text-destructive text-sm">{error}</p>}
          <Button size="sm" type="submit" disabled={saving}>{saving ? "正在保存…" : "保存同步配置"}</Button>
        </fieldset>
      </form>
    </details>
  );
}

function CredentialFields({ fields, required }: { fields: readonly [string, string, boolean][]; required: boolean }) {
  return (
    <div className="grid gap-2">
      {!required && <p className="text-xs text-muted-foreground">全部留空可保留已保存的凭据。</p>}
      {fields.map(([name, label, secret]) => (
        <label className="space-y-1 text-sm" key={name}>{label}
          <Input data-credential type={secret ? "password" : "text"} name={name}
            required={required} maxLength={2048} autoComplete={secret ? "new-password" : "off"} />
        </label>
      ))}
    </div>
  );
}

function errorMessage(problem: unknown) {
  const message = problem instanceof Error ? problem.message : String(problem);
  return reasons[message] ?? message;
}
