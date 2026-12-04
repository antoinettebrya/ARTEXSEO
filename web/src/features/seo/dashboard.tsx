"use client";

import { useEffect, useState } from "react";
import Link from "next/link";
import { ActivityIcon, ArrowUpRightIcon, ClockIcon, FileTextIcon, NetworkIcon, TargetIcon, ZapIcon } from "lucide-react";
import { Bar, BarChart, CartesianGrid, Line, LineChart, XAxis, YAxis } from "recharts";

import { DashboardSectionTitle } from "@/components/dashboard-section-title";
import { StatusBadge } from "@/components/status-badge";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader } from "@/components/ui/card";
import { type ChartConfig, ChartContainer, ChartTooltip, ChartTooltipContent } from "@/components/ui/chart";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { t } from "@/i18n";
import { formatShortDateTime, formatTokens } from "@/lib/format";
import { setVisibleInterval } from "@/lib/polling";
import { cn } from "@/lib/utils";

import { Notice } from "./records";
import { seoPath, seoTaskHref, useSEO, useSEORequest } from "./session";

type OverviewStats = Record<string, number | null | undefined>;

interface OverviewSite {
  id: string;
  name: string;
  origin: string;
  status: string;
  stats: OverviewStats;
}

interface OverviewActivity {
  site_id: string;
  id: string;
  kind: string;
  task_id?: string;
  label: string;
  status: string;
  at: string;
}

interface OverviewDay {
  date: string;
  clicks: number | null;
  impressions: number | null;
  gsc_covered_sites: number;
  gsc_reported_sites: number;
  gsc_complete_sites: number;
  input_tokens: number;
  output_tokens: number;
  cache_read_tokens: number;
}

interface Overview {
  sites: OverviewSite[];
  totals: OverviewStats;
  recent: OverviewActivity[];
  trend: OverviewDay[];
}

const periods = [[7, "7 天"], [30, "30 天"], [90, "90 天"], [180, "180 天"], [365, "365 天"]] as const;
const countFormat = new Intl.NumberFormat("zh-CN");
const compactCount = new Intl.NumberFormat("zh-CN", { notation: "compact", maximumFractionDigits: 1 });
const searchSeries = {
  clicks: { label: "点击", color: "hsl(217 91% 60%)" },
  impressions: { label: "展示", color: "hsl(160 60% 45%)" },
} satisfies ChartConfig;
const tokenSeries = {
  input_uncached: { label: "未缓存输入", color: "hsl(217 91% 60%)" },
  cache_read_tokens: { label: "缓存读取", color: "hsl(160 60% 45%)" },
  output_tokens: { label: "输出", color: "hsl(263 70% 60%)" },
} satisfies ChartConfig;

function count(value: number | null | undefined) {
  return value == null ? "—" : countFormat.format(value);
}

function rangeMetrics(stats: OverviewStats) {
  const covered = (stats.gsc_covered_days ?? 0) > 0;
  return {
    clicks: covered ? stats.gsc_clicks : null,
    impressions: covered ? stats.gsc_impressions : null,
    inputTokens: stats.llm_input_tokens ?? 0,
    outputTokens: stats.llm_output_tokens ?? 0,
    cacheTokens: stats.llm_cache_read_tokens ?? 0,
    cacheWrites: stats.llm_cache_write_tokens ?? 0,
    calls: stats.llm_calls ?? 0,
  };
}

type RangeMetrics = ReturnType<typeof rangeMetrics>;

function OverviewKPIs({ stats, range }: { stats: OverviewStats; range: RangeMetrics }) {
  const indicators = [
    { label: "运行中任务", icon: TargetIcon, value: count(stats.tasks_running), detail: `任务总数 ${count(stats.tasks)}` },
    { label: "已核验发布", icon: FileTextIcon, value: count(stats.wordpress_verified), detail: `发布操作 ${count(stats.wordpress_releases)}` },
    { label: "页面资产", icon: NetworkIcon, value: count(stats.assets), detail: `已纳入管理 ${count(stats.managed_assets)}` },
    { label: "搜索点击", icon: ActivityIcon, value: count(range.clicks), detail: `所选时段展示 ${count(range.impressions)}` },
    { label: "Token 用量", icon: ZapIcon, value: formatTokens(range.inputTokens + range.outputTokens), detail: `所选时段缓存读取 ${count(range.cacheTokens)}` },
  ];
  return (
    <div className="grid grid-cols-2 gap-3 sm:grid-cols-3 lg:grid-cols-5">
      {indicators.map(({ label, icon: Icon, value, detail }) => (
        <Card key={label} className="min-w-0 gap-1">
          <CardHeader className="pb-0">
            <div className="flex items-center gap-1.5 text-[10px] text-muted-foreground">
              <Icon className="size-3 shrink-0" aria-hidden="true" /> {label}
            </div>
            <div className="break-all text-2xl font-semibold tabular-nums" title={value}>{value}</div>
          </CardHeader>
          <CardContent className="text-[10px] text-muted-foreground">{detail}</CardContent>
        </Card>
      ))}
    </div>
  );
}

function TrendLegend({ config }: { config: ChartConfig }) {
  return (
    <div className="flex flex-wrap gap-x-3 gap-y-1 text-[10px] text-muted-foreground">
      {Object.entries(config).map(([key, item]) => (
        <span className="flex items-center gap-1" key={key}>
          <span className="size-2 rounded-sm" style={{ background: item.color }} aria-hidden="true" />{item.label}
        </span>
      ))}
    </div>
  );
}

function SearchTrend({ rows, range, siteCount }: { rows: OverviewDay[]; range: RangeMetrics; siteCount: number }) {
  const observed = rows.filter((day) => day.gsc_covered_sites > 0);
  const partial = observed.some((day) => day.gsc_covered_sites < siteCount || day.gsc_complete_sites < day.gsc_covered_sites);
  const allEmpty = observed.length > 0 && observed.every((day) => day.gsc_reported_sites === 0);
  return (
    <Card className="min-w-0 gap-0 p-4" aria-labelledby="seo-dashboard-search">
      <DashboardSectionTitle icon={ActivityIcon} sub={observed.length ? `${observed.length} 个已归档统计日` : undefined}>
        <h2 id="seo-dashboard-search">Google 搜索表现</h2>
      </DashboardSectionTitle>
      {observed.length > 0 ? (
        <div className="space-y-2">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <TrendLegend config={searchSeries} />
            <p className="text-xs tabular-nums text-muted-foreground">{count(range.clicks)} 点击 · {count(range.impressions)} 展示</p>
          </div>
          <ChartContainer config={searchSeries} className="aspect-auto h-52 w-full">
            <LineChart data={rows} margin={{ left: 0, right: 0 }} accessibilityLayer>
              <CartesianGrid vertical={false} />
              <XAxis dataKey="date" tickFormatter={(value: string) => value.slice(5)} tickMargin={8} minTickGap={32} tickLine={false} axisLine={false} />
              <YAxis yAxisId="clicks" tickFormatter={compactCount.format} width={36} tickLine={false} axisLine={false} allowDecimals={false} />
              <YAxis yAxisId="impressions" orientation="right" tickFormatter={compactCount.format} width={36} tickLine={false} axisLine={false} allowDecimals={false} />
              <ChartTooltip content={<ChartTooltipContent />} />
              <Line yAxisId="clicks" dataKey="clicks" stroke="var(--color-clicks)" strokeWidth={2} dot={{ r: 2 }} isAnimationActive={false} />
              <Line yAxisId="impressions" dataKey="impressions" stroke="var(--color-impressions)" strokeWidth={2} dot={{ r: 2 }} isAnimationActive={false} />
            </LineChart>
          </ChartContainer>
          {partial && <p className="text-xs text-muted-foreground">部分站点或页面未覆盖，汇总只计入已归档范围。</p>}
          {allEmpty && <p className="text-xs text-muted-foreground">已采集日期均返回有效空结果。</p>}
        </div>
      ) : <p className="py-6 text-center text-sm text-muted-foreground">所选时段暂无搜索统计。</p>}
    </Card>
  );
}

function ModelTrend({ rows, range }: { rows: OverviewDay[]; range: RangeMetrics }) {
  const input = range.inputTokens;
  const total = input + range.outputTokens;
  const cached = Math.min(input, range.cacheTokens);
  const daily = rows.map((day) => ({ ...day, input_uncached: Math.max(0, day.input_tokens - day.cache_read_tokens) }));
  return (
    <Card className="min-w-0 gap-0 p-4" aria-labelledby="seo-dashboard-models">
      <DashboardSectionTitle icon={ZapIcon} sub={total > 0 ? "按日统计 · UTC" : undefined}>
        <h2 id="seo-dashboard-models">模型 Token 用量</h2>
      </DashboardSectionTitle>
      {total > 0 ? (
        <div className="grid gap-3 sm:grid-cols-[9rem_minmax(0,1fr)] xl:grid-cols-1 2xl:grid-cols-[9rem_minmax(0,1fr)]">
          <dl className="grid grid-cols-2 gap-2 content-start text-xs sm:grid-cols-1 xl:grid-cols-2 2xl:grid-cols-1">
            <div><dt className="text-muted-foreground">输入与输出合计</dt><dd className="text-xl font-semibold tabular-nums" title={count(total)}>{formatTokens(total)}</dd></div>
            <div><dt className="text-muted-foreground">输入缓存比例</dt><dd className="text-xl font-semibold tabular-nums">
              {input > 0 ? `${(100 * cached / input).toLocaleString("zh-CN", { maximumFractionDigits: 1 })}%` : "—"}
            </dd></div>
            <div><dt className="text-muted-foreground">模型调用</dt><dd className="font-semibold tabular-nums">{count(range.calls)} 次</dd></div>
            <div><dt className="text-muted-foreground">缓存写入</dt><dd className="font-semibold tabular-nums">{count(range.cacheWrites)} Token</dd></div>
          </dl>
          <div className="min-w-0 space-y-2">
            <TrendLegend config={tokenSeries} />
            <ChartContainer config={tokenSeries} className="aspect-auto h-52 w-full">
              <BarChart data={daily} margin={{ left: 0, right: 0 }} accessibilityLayer>
                <CartesianGrid vertical={false} />
                <XAxis dataKey="date" tickFormatter={(value: string) => value.slice(5)} tickMargin={8} minTickGap={32} tickLine={false} axisLine={false} />
                <YAxis tickFormatter={formatTokens} width={36} tickLine={false} axisLine={false} allowDecimals={false} />
                <ChartTooltip content={<ChartTooltipContent />} />
                <Bar dataKey="input_uncached" fill="var(--color-input_uncached)" stackId="day" isAnimationActive={false} />
                <Bar dataKey="cache_read_tokens" fill="var(--color-cache_read_tokens)" stackId="day" isAnimationActive={false} />
                <Bar dataKey="output_tokens" fill="var(--color-output_tokens)" stackId="day" isAnimationActive={false} />
              </BarChart>
            </ChartContainer>
          </div>
        </div>
      ) : <p className="py-6 text-center text-sm text-muted-foreground">
        {range.calls > 0 ? `已记录 ${count(range.calls)} 次模型调用，暂无输入或输出 Token 用量。` : "所选时段暂无模型调用记录。"}
      </p>}
    </Card>
  );
}

function SiteTable({ sites, selected, onSelect }: { sites: OverviewSite[]; selected: string; onSelect: (id: string) => void }) {
  const { selectSite } = useSEO();
  return (
    <Card className="min-w-0 gap-0 p-4" aria-labelledby="seo-dashboard-sites">
      <DashboardSectionTitle icon={NetworkIcon} sub={`${sites.length} 个站点`}>
        <h2 id="seo-dashboard-sites">站点运营</h2>
      </DashboardSectionTitle>
      <Table>
        <TableHeader><TableRow>
          <TableHead scope="col">站点</TableHead>
          <TableHead scope="col" className="hidden sm:table-cell">运行中任务</TableHead>
          <TableHead scope="col" className="hidden md:table-cell">页面资产</TableHead>
          <TableHead scope="col" className="hidden md:table-cell">已核验发布</TableHead>
          <TableHead scope="col" className="hidden lg:table-cell">搜索点击</TableHead>
          <TableHead scope="col">详情</TableHead>
        </TableRow></TableHeader>
        <TableBody>{sites.map((site) => (
          <TableRow key={site.id} data-state={selected === site.id ? "selected" : undefined}>
            <TableCell className="max-w-64 whitespace-normal">
              <button type="button" onClick={() => onSelect(site.id)} aria-pressed={selected === site.id}
                className="break-words text-left font-medium underline-offset-4 hover:underline">
                {site.name}
              </button>
              <div className="mt-1 flex flex-wrap items-center gap-x-2 gap-y-1 text-xs text-muted-foreground">
                <span className="break-all">{site.origin}</span>
                <Badge variant={site.status === "active" ? "secondary" : "outline"}>{site.status === "active" ? "已启用" : "已暂停"}</Badge>
              </div>
              <p className="mt-1 text-xs text-muted-foreground sm:hidden">
                {count(site.stats.tasks_running)} 项运行中 · {count(site.stats.wordpress_verified)} 次发布已核验
              </p>
            </TableCell>
            <TableCell className="hidden tabular-nums sm:table-cell">{count(site.stats.tasks_running)}</TableCell>
            <TableCell className="hidden tabular-nums md:table-cell">{count(site.stats.assets)}</TableCell>
            <TableCell className="hidden tabular-nums md:table-cell">{count(site.stats.wordpress_verified)}</TableCell>
            <TableCell className="hidden tabular-nums lg:table-cell">{count(rangeMetrics(site.stats).clicks)}</TableCell>
            <TableCell><Link href={{ pathname: "/function/tasks", query: { site: site.id } }} onNavigate={() => selectSite(site.id)}
              aria-label={`查看${site.name}任务`} className="inline-flex items-center gap-1 text-xs underline-offset-4 hover:underline">
              任务 <ArrowUpRightIcon className="size-3" aria-hidden="true" />
            </Link></TableCell>
          </TableRow>
        ))}</TableBody>
      </Table>
    </Card>
  );
}

function RecentActivity({ recent, sites }: { recent: OverviewActivity[]; sites: OverviewSite[] }) {
  const { selectSite } = useSEO();
  const names = new Map(sites.map((site) => [site.id, site.name]));
  return (
    <Card className="min-w-0 gap-0 p-4" aria-labelledby="seo-dashboard-activity">
      <DashboardSectionTitle icon={ClockIcon}><h2 id="seo-dashboard-activity">最近活动</h2></DashboardSectionTitle>
      {recent.length === 0 ? <p className="py-4 text-sm text-muted-foreground">暂无活动。</p> : (
        <ul className="divide-y">
          {recent.map((row) => {
            const task = row.task_id || (row.kind === "task" ? row.id : "");
            const href = task ? seoTaskHref(row.site_id, task) : {
              pathname: row.kind === "sync" ? "/function/sync" : row.kind === "wordpress_execution" ? "/function/commands" : "/function/workspace",
              query: { site: row.site_id },
            };
            return (
              <li key={`${row.site_id}:${row.kind}:${row.id}`} className="flex items-start justify-between gap-3 py-2 text-xs">
                <div className="min-w-0 space-y-1">
                  <Link href={href} onNavigate={() => selectSite(row.site_id)} className="block break-words font-medium underline-offset-4 hover:underline">
                    {t(row.label)}
                  </Link>
                  <p className="break-words text-[10px] text-muted-foreground">
                    {activityTypes[row.kind as keyof typeof activityTypes] ?? "SEO 记录"} · {names.get(row.site_id) || row.site_id}
                    {" · "}<time dateTime={row.at}>{formatShortDateTime(row.at, { seconds: false })}</time>
                  </p>
                </div>
                {row.status === "verified" ? <Badge variant="secondary">已核验</Badge> :
                  row.status === "partial" ? <Badge variant="outline">部分完成</Badge> :
                  row.status === "cancelled" ? <Badge variant="outline">已取消</Badge> :
                  <StatusBadge domain="task" value={row.status === "completed" ? "done" : row.status} />}
              </li>
            );
          })}
        </ul>
      )}
    </Card>
  );
}

const activityTypes = { task: "任务", sync: "数据同步", release: "发布", wordpress_execution: "WordPress 执行", template: "主题模板" };

function OperationsSummary({ stats, selected }: { stats: OverviewStats; selected: string }) {
  const { selectSite } = useSEO();
  const areas = [
    { heading: "待处理机会", value: stats.open_opportunities, pathname: "/function/findings" },
    { heading: "内容提案", value: stats.proposals, pathname: "/function/workspace" },
    { heading: "SEO 报告", value: stats.reports, pathname: "/function/workspace" },
    { heading: "待审批", value: stats.pending_approvals, pathname: "/system/intercept/approvals" },
  ];
  return (
    <Card className="gap-0 p-4" aria-labelledby="seo-dashboard-operations">
      <DashboardSectionTitle icon={FileTextIcon}><h2 id="seo-dashboard-operations">运营记录</h2></DashboardSectionTitle>
      <dl className="grid grid-cols-2 gap-3 sm:grid-cols-4">
        {areas.map(({ heading, value, pathname }) => (
          <div className="min-w-0" key={heading}>
            <dt className="text-xs text-muted-foreground">
              {selected ? <Link href={{ pathname, query: { site: selected } }} onNavigate={() => selectSite(selected)}
                className="inline-flex items-center gap-1 underline-offset-4 hover:underline">
                {heading} <ArrowUpRightIcon className="size-3" aria-hidden="true" />
              </Link> : heading}
            </dt>
            <dd className="text-xl font-semibold tabular-nums">{count(value)}</dd>
          </div>
        ))}
      </dl>
      <div className="mt-4 grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
        {operationsDetails.map(({ heading, metrics }) => (
          <details className="rounded-md border p-2.5" key={heading}>
            <summary className="cursor-pointer text-xs font-medium">{heading}</summary>
            <dl className="mt-2 space-y-1.5 text-xs">
              {metrics.map(([label, key]) => (
                <div key={key} className="flex justify-between gap-2">
                  <dt className="text-muted-foreground">{label}</dt>
                  <dd className="font-medium tabular-nums">{count(stats[key] ?? 0)}</dd>
                </div>
              ))}
            </dl>
          </details>
        ))}
      </div>
    </Card>
  );
}

const operationsDetails = [
  { heading: "任务与内容", metrics: [
    ["排队任务", "tasks_queued"], ["暂停任务", "tasks_paused"], ["已完成任务", "tasks_completed"],
    ["部分完成任务", "tasks_partial"], ["失败任务", "tasks_failed"], ["取消任务", "tasks_cancelled"],
    ["待处理问题", "open_issues"], ["主题候选", "topics"], ["已准入主题", "admitted_topics"], ["审批记录", "approvals"],
    ["工具调用", "tool_invocations"], ["净化图片", "image_assets"],
  ] },
  { heading: "同步与归档", metrics: [
    ["已启用数据源", "search_sources_enabled"], ["就绪数据源", "search_sources_ready"],
    ["过期数据源", "search_sources_stale"], ["待续接数据源", "search_sources_waiting"], ["失败数据源", "search_sources_failed"],
    ["运行中同步任务", "sync_tasks_active"], ["同步任务总数", "sync_tasks"], ["已采集页面", "pages"],
    ["Search Console 归档", "gsc_archives"], ["市场数据归档", "market_archives"], ["页面采集归档", "page_archives"],
  ] },
  { heading: "WordPress 与监控", metrics: [
    ["已验证站点连接", "wordpress_connected"], ["草稿操作", "wordpress_drafts"], ["人工授权执行记录", "wordpress_executions"],
    ["恢复操作", "wordpress_recoveries"], ["监控计划", "monitors"], ["监控运行", "monitor_runs"], ["监控观察", "monitor_observations"],
  ] },
  { heading: "WordPress 主题模板", metrics: [
    ["目录对象", "template_objects"], ["部署操作", "template_deployments"], ["已核验部署", "template_verified"], ["已核验恢复", "template_recoveries"],
  ] },
] as const;

export function SEODashboard() {
  const { data: session } = useSEO();
  const [selected, setSelected] = useState("");
  const [days, setDays] = useState(30);
  const [revision, setRevision] = useState(0);
  const query = new URLSearchParams({ days: String(days), ...(selected ? { site: selected } : {}) });
  const result = useSEORequest<Overview>(`${seoPath}/overview?${query}`, revision);
  const view = result?.value;
  const sites = view?.sites ?? session?.sites ?? [];
  const range = rangeMetrics(view?.totals ?? {});
  useEffect(() => setVisibleInterval(() => setRevision((n) => n + 1), 30_000), []);

  return (
    <div className="flex min-w-0 flex-1 flex-col gap-4 pb-6" data-seo-slot="dashboard">
      <header className="flex flex-wrap items-start justify-between gap-3">
        <div>
          <h1 className="text-lg font-semibold tracking-tight">{t("SEO Overview")}</h1>
          <p className="mt-0.5 text-xs text-muted-foreground">{selected ? sites.find((site) => site.id === selected)?.name ?? "所选站点" : "全部授权站点"}</p>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <select aria-label="总览站点" value={selected} onChange={(event) => setSelected(event.target.value)}
            className="h-8 max-w-48 rounded-md border bg-background px-2 text-xs">
            <option value="">全部站点</option>
            {sites.map((site) => <option key={site.id} value={site.id}>{site.name}</option>)}
          </select>
          <fieldset className="flex gap-0.5 rounded-md border bg-muted/30 p-0.5">
            <legend className="sr-only">趋势时段</legend>
            {periods.map(([period, label]) => (
              <button type="button" aria-pressed={days === period} key={period} onClick={() => setDays(period)}
                className={cn("whitespace-nowrap rounded px-2 py-1 text-[10px] font-medium transition-colors", days === period
                  ? "bg-background text-foreground shadow-sm" : "text-muted-foreground hover:text-foreground")}>
                {label}
              </button>
            ))}
          </fieldset>
          <Button size="sm" variant="outline" onClick={() => setRevision((n) => n + 1)}>刷新</Button>
        </div>
      </header>
      {!view && <Notice error={Boolean(result?.error)}>{result?.error ? "暂时无法读取总览，请重试。" : "正在读取运营数据…"}</Notice>}
      {view && (view.sites.length === 0 ? (
        <Notice>
          <p>当前没有可查看的站点。</p>
          {session?.member === false && <Button asChild size="sm" variant="outline" className="mt-3">
            <Link href="/function/assets">前往站点与页面</Link>
          </Button>}
        </Notice>
      ) : <>
        <OverviewKPIs stats={view.totals} range={range} />
        <div className="grid min-w-0 gap-3 xl:grid-cols-2">
          <SearchTrend rows={view.trend} range={range} siteCount={selected ? 1 : view.sites.length} />
          <ModelTrend rows={view.trend} range={range} />
        </div>
        <div className="grid min-w-0 gap-3 xl:grid-cols-[minmax(0,1.4fr)_minmax(0,1fr)]">
          <SiteTable sites={view.sites} selected={selected} onSelect={setSelected} />
          <RecentActivity recent={view.recent} sites={view.sites} />
        </div>
        <OperationsSummary stats={view.totals} selected={selected} />
      </>)}
    </div>
  );
}
