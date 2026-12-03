"use client";

import Link from "next/link";
import { useState, type FormEvent } from "react";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Textarea } from "@/components/ui/textarea";
import { http } from "@/lib/api";

import { CreateRouteFields, type SEOCreateRule } from "./create-route-fields";
import { Notice } from "./records";
import { seoTaskHref, sitePath, useSEORequest, type SEOSite } from "./session";

const evidenceKinds = [
  ["public_page", "站点页面目录"],
  ["keyword_suggestions", "市场扩词"],
  ["keyword_metrics", "关键词指标"],
  ["serp", "Google 自然搜索结果"],
  ["search_analytics", "Search Console 查询"],
] as const;
const studyLimits = [
  ["interval_hours", "主题研究间隔（小时）", 720],
  ["evidence_max_age_hours", "证据有效期（小时）", 720],
] as const;
const admissionLimits = [
  ["max_daily_new_topics", "每日新主题上限", 30],
  ["backlog_limit", "待生产积压上限", 100],
] as const;

interface GrowthSettings {
  auto_discover_topics: boolean;
  auto_admit_topics: boolean;
  business_scope: string;
  seeds: string[];
  language: string;
  market: string;
  content_type: "article";
  create_rules: SEOCreateRule[];
  max_daily_new_topics: number;
  backlog_limit: number;
  interval_hours: number;
  evidence_max_age_hours: number;
  required_evidence: string[];
  timezone: string;
}

interface GrowthPolicy {
  revision: number;
  settings: GrowthSettings;
}

interface TopicCandidate {
  keyword: string;
  long_tail_cluster: string[] | null;
  title: string;
  intent: string;
  relevance: string;
  recommendation: string;
  suggested_path?: string;
  evidence_ids: string[] | null;
  coverage_paths: string[] | null;
  score_basis: string;
  assumptions: string[] | null;
}

interface TopicQA {
  outcome: string;
  recommendation: string;
  coverage_paths: string[] | null;
  duplicate_topic_id?: string;
  reason: string;
}

interface TopicVersion {
  topic_id: string;
  revision: number;
  policy_revision: number;
  research_task_id: string;
  admitted_task_id?: string;
  admission_reason?: string;
  admission_next_attempt_at?: string;
  admission_decision?: TopicQA;
  created_at: string;
  language: string;
  market: string;
  state: string;
  candidate: TopicCandidate;
  qa: TopicQA;
}

const policyDefaults: GrowthSettings = {
  auto_discover_topics: false,
  auto_admit_topics: false,
  business_scope: "",
  seeds: [],
  language: "zh-cn",
  market: "cn",
  content_type: "article",
  create_rules: [],
  max_daily_new_topics: 1,
  backlog_limit: 5,
  interval_hours: 24,
  evidence_max_age_hours: 72,
  required_evidence: ["public_page", "keyword_suggestions"],
  timezone: "Asia/Shanghai",
};

const topicLabels: Record<string, string> = {
  informational: "信息型", commercial: "商业调研型", transactional: "交易型", navigational: "导航型",
  create_new: "建议新建", update_existing: "建议更新现有文章", defer: "延期", dismiss: "排除",
  approved: "审核通过", deferred: "审核延期", rejected: "审核拒绝",
  new: "待准入", accepted: "已准入", admitted: "已准入", queued: "已排队", dismissed: "已排除",
  covered: "已有内容覆盖", completed: "已完成", failed: "任务失败",
};

function topicLabel(value: string) { return topicLabels[value] ?? value; }

export function SEOGrowthPolicy({ site }: { site: SEOSite }) {
  const base = sitePath(site.id);
  const [revision, setRevision] = useState(0);
  const result = useSEORequest<GrowthPolicy | null>(base + "/topics/policy", revision);
  const permission = useSEORequest<{ can_manage: boolean }>(base + "/autonomous");
  const canManage = permission?.value?.can_manage === true && site.status === "active";

  if (result?.error) return <Notice error>{result.error}</Notice>;
  if (!result || !permission) return <Notice>正在读取增长策略…</Notice>;
  const policy = result.value ?? null;
  return (
    <Card>
      <CardHeader><CardTitle className="text-base">站点增长策略</CardTitle></CardHeader>
      <CardContent className="space-y-3">
        {policy && <>
          <div className="flex flex-wrap gap-2">
            <Badge variant="outline">版本 {policy.revision}</Badge>
            <Badge variant="outline">{policy.settings.auto_discover_topics ? "自动发现已启用" : "自动发现已停用"}</Badge>
            {policy.settings.auto_admit_topics && <Badge variant="outline">自动准入已启用</Badge>}
          </div>
          <p className="break-words text-muted-foreground text-sm">{policy.settings.business_scope}</p>
        </>}
        {canManage ? <GrowthForm key={policy?.revision ?? 0} policy={policy} endpoint={base + "/topics/policy"}
          onSaved={() => setRevision((n) => n + 1)} /> :
          !policy && <p className="text-muted-foreground text-sm">当前站点尚未配置增长策略。</p>}
      </CardContent>
    </Card>
  );
}

function GrowthForm({ policy, endpoint, onSaved }: {
  policy: GrowthPolicy | null; endpoint: string; onSaved: () => void;
}) {
  const [settings, setSettings] = useState(() => ({ ...policyDefaults, ...policy?.settings }));
  const [seeds, setSeeds] = useState(settings.seeds?.join("\n") ?? "");
  const [working, setWorking] = useState(false);
  const [error, setError] = useState("");
  const rules = settings.create_rules ?? [];
  const evidence = settings.required_evidence ?? [];
  const setField = <K extends keyof GrowthSettings>(name: K, value: GrowthSettings[K]) =>
    setSettings((current) => ({ ...current, [name]: value }));

  async function save(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const topics = seeds.split(/\r?\n/).map((seed) => seed.trim()).filter(Boolean);
    if (settings.auto_discover_topics && (topics.length < 1 || topics.length > 8 || !evidence.length)) {
      setError("请填写 1 至 8 个业务种子，并选择至少一项必需证据。");
      return;
    }
    if (settings.auto_discover_topics && settings.auto_admit_topics && !rules.length) {
      setError("自动准入需要至少一条新文章目录规则。");
      return;
    }
    setWorking(true);
    setError("");
    try {
      await http(endpoint, {
        method: "PUT",
        body: JSON.stringify({ expected_revision: policy?.revision ?? 0, settings: {
          ...settings, business_scope: settings.business_scope.trim(), seeds: topics,
          language: settings.language.toLowerCase().trim(), market: settings.market.toLowerCase().trim(),
          timezone: settings.timezone.trim(), create_rules: rules, required_evidence: evidence,
          auto_admit_topics: settings.auto_discover_topics && settings.auto_admit_topics,
        } }),
      });
      onSaved();
    } catch (problem) {
      setError(problem instanceof Error ? problem.message : String(problem));
    } finally {
      setWorking(false);
    }
  }

  return (
    <form onSubmit={(event) => void save(event)}>
      <fieldset className="space-y-4" disabled={working}>
        <label className="flex items-center gap-2 text-sm">
          <input type="checkbox" checked={settings.auto_discover_topics}
            onChange={(event) => setField("auto_discover_topics", event.target.checked)} /> 自动发现主题
        </label>
        {settings.auto_discover_topics && <>
          <label className="flex items-center gap-2 text-sm">
            <input type="checkbox" checked={settings.auto_admit_topics}
              onChange={(event) => setField("auto_admit_topics", event.target.checked)} /> 自动准入通过独立主题审核的候选
          </label>
          <div className="grid gap-3 md:grid-cols-2">
            <label className="space-y-1 text-sm">业务范围
              <Textarea required maxLength={900} value={settings.business_scope}
                onChange={(event) => setField("business_scope", event.target.value)} />
            </label>
            <label className="space-y-1 text-sm">业务种子
              <Textarea required value={seeds} placeholder="每行一个主题或产品，最多 8 个" onChange={(event) => setSeeds(event.target.value)} />
            </label>
          </div>
          <div className="grid gap-3 sm:grid-cols-3">
            <label className="space-y-1 text-sm">内容语言
              <Input required maxLength={32} value={settings.language} onChange={(event) => setField("language", event.target.value)} />
            </label>
            <label className="space-y-1 text-sm">市场
              <Input required maxLength={32} value={settings.market} onChange={(event) => setField("market", event.target.value)} />
            </label>
            <label className="space-y-1 text-sm">配额时区
              <Input required maxLength={64} value={settings.timezone} onChange={(event) => setField("timezone", event.target.value)} />
            </label>
            {[...studyLimits, ...(settings.auto_admit_topics ? admissionLimits : [])].map(([key, label, max]) => (
              <label className="space-y-1 text-sm" key={key}>{label}
                <Input type="number" required min={1} max={max} value={settings[key]}
                  onChange={(event) => setField(key, Number(event.target.value))} />
              </label>
            ))}
          </div>
          <fieldset className="space-y-2">
            <legend className="font-medium text-sm">必需证据</legend>
            <div className="flex flex-wrap gap-3">
              {evidenceKinds.map(([kind, label]) => <label className="flex items-center gap-2 text-sm" key={kind}>
                <input type="checkbox" checked={evidence.includes(kind)}
                  onChange={(event) => setField("required_evidence",
                    event.target.checked ? [...evidence, kind] : evidence.filter((item) => item !== kind))} /> {label}
              </label>)}
            </div>
          </fieldset>
          <CreateRouteFields rules={rules} maximum={16} onChange={(value) => setField("create_rules", value)} />
          {settings.auto_admit_topics && <p className="text-muted-foreground text-sm">准入后创建文章任务。自动发布仍按当前发布策略执行。</p>}
        </>}
        {error && <p role="alert" className="break-words text-destructive text-sm">{error}</p>}
        <Button size="sm" type="submit" disabled={working}>{working ? "正在保存…" : "保存增长策略"}</Button>
      </fieldset>
    </form>
  );
}

export function SEOTopicFindings({ site }: { site: SEOSite }) {
  const [cursors, setCursors] = useState([""]);
  const [revision, setRevision] = useState(0);
  const after = cursors.at(-1) ?? "";
  const url = sitePath(site.id) + "/topics?" + new URLSearchParams({ limit: "30", ...(after ? { after } : {}) });
  const result = useSEORequest<{ topics: TopicVersion[] | null; next_after?: string }>(url, revision);
  const topics = result?.value?.topics ?? [];
  const next = result?.value?.next_after;
  return (
    <Card>
      <CardHeader className="flex flex-wrap items-center justify-between gap-2">
        <CardTitle className="text-base">主题机会</CardTitle>
        <div className="flex flex-wrap gap-2">
          <Button asChild variant="outline" size="sm"><Link href="/function/intercept">增长策略</Link></Button>
          <Button variant="outline" size="sm" type="button" onClick={() => setRevision((n) => n + 1)}>刷新</Button>
        </div>
      </CardHeader>
      <CardContent className="space-y-4">
        {result?.error ? <p role="alert" className="text-destructive text-sm">{result.error}</p> :
          !result ? <p role="status" className="text-muted-foreground text-sm">正在读取主题候选…</p> :
          !topics.length ? <p className="text-muted-foreground text-sm">当前站点暂无已审核的主题候选。</p> :
          <ul className="grid gap-3 lg:grid-cols-2">
            {topics.map((topic) => <TopicDetails key={topic.topic_id} topic={topic} site={site.id} />)}
          </ul>}
        {(cursors.length > 1 || next) && <div className="flex flex-wrap justify-end gap-2">
          <Button variant="outline" size="sm" type="button" disabled={cursors.length < 2}
            onClick={() => setCursors((all) => all.slice(0, -1))}>上一页</Button>
          <Button variant="outline" size="sm" type="button" disabled={!next}
            onClick={() => { if (next) setCursors((all) => [...all, next]); }}>下一页</Button>
        </div>}
      </CardContent>
    </Card>
  );
}

function TopicDetails({ topic, site }: { topic: TopicVersion; site: string }) {
  const { candidate, qa } = topic;
  const decision = topic.admission_decision ?? qa;
  const covered = [...new Set([...(candidate.coverage_paths ?? []), ...(decision.coverage_paths ?? [])])];
  return (
    <li className="min-w-0 space-y-2 rounded-md border p-3 text-sm">
      <div className="flex flex-wrap items-center gap-2">
        <h3 className="min-w-0 break-words font-medium">{candidate.title}</h3>
        <Badge variant="outline">{topicLabel(topic.state || "new")}</Badge>
        <Badge variant={qa.outcome === "rejected" ? "destructive" : "outline"}>{topicLabel(qa.outcome)}</Badge>
      </div>
      <dl className="grid grid-cols-[auto_minmax(0,1fr)] gap-x-3 gap-y-1 break-words">
        <dt>主词</dt><dd>{candidate.keyword}</dd>
        <dt>搜索意图</dt><dd>{topicLabel(candidate.intent)} · {topic.language} · {topic.market}</dd>
        <dt>准入建议</dt><dd>{topicLabel(decision.recommendation || candidate.recommendation)}</dd>
        <dt>独立审核</dt><dd>{qa.reason}</dd>
        {topic.admission_decision && <><dt>准入判定</dt><dd>{decision.reason}</dd></>}
        {topic.admission_reason && <><dt>准入状态原因</dt><dd>{topicLabel(topic.admission_reason)}</dd></>}
        {topic.admission_next_attempt_at && <><dt>下次准入检查</dt><dd><time dateTime={topic.admission_next_attempt_at}>
          {new Date(topic.admission_next_attempt_at).toLocaleString("zh-CN")}
        </time></dd></>}
        {candidate.suggested_path && <><dt>建议路径</dt><dd className="break-all font-mono">{candidate.suggested_path}</dd></>}
        {covered.length > 0 && <><dt>已有覆盖</dt><dd className="break-all">{covered.join(" · ")}</dd></>}
        {decision.duplicate_topic_id && <><dt>重复主题</dt><dd className="break-all">{decision.duplicate_topic_id}</dd></>}
      </dl>
      <details className="rounded-md bg-muted/40 p-2">
        <summary className="cursor-pointer font-medium">研究证据与版本</summary>
        <dl className="mt-2 grid grid-cols-[auto_minmax(0,1fr)] gap-x-3 gap-y-1 break-words text-xs">
          <dt>主题版本</dt><dd className="break-all">{topic.topic_id} · 第 {topic.revision} 版</dd>
          <dt>生成时间</dt><dd><time dateTime={topic.created_at}>{new Date(topic.created_at).toLocaleString("zh-CN")}</time></dd>
          <dt>策略版本</dt><dd>{topic.policy_revision}</dd>
          <dt>业务相关性</dt><dd>{candidate.relevance}</dd>
          <dt>评分依据</dt><dd>{candidate.score_basis}</dd>
          <dt>长尾词</dt><dd>{candidate.long_tail_cluster?.join(" · ") || "—"}</dd>
          {candidate.assumptions?.length ? <><dt>估算假设</dt><dd>{candidate.assumptions.join(" · ")}</dd></> : null}
          <dt>证据版本</dt><dd className="break-all">{candidate.evidence_ids?.join(" · ") || "—"}</dd>
        </dl>
      </details>
      <div className="flex flex-wrap gap-3 text-xs">
        {topic.research_task_id && <Link className="underline" href={seoTaskHref(site, topic.research_task_id)}>查看研究任务</Link>}
        {topic.admitted_task_id && <Link className="underline" href={seoTaskHref(site, topic.admitted_task_id)}>查看生产任务</Link>}
      </div>
    </li>
  );
}
