"use client";

import { useEffect, useRef, useState, type FormEvent } from "react";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Textarea } from "@/components/ui/textarea";
import { t } from "@/i18n";
import { http } from "@/lib/api";
import { AutomationPolicyForm, type AutomationPolicy, type PolicyChange } from "./autonomous-policy";
import { Notice } from "./records";
import { sitePath, useSEORequest, type SEOSite } from "./session";

interface ProposalRow {
  proposal_id: string;
  target_path: string;
  mode: "create" | "update";
  state: string;
  end_reason?: string;
}

interface Workspace {
  policy: AutomationPolicy | null;
  can_manage: boolean;
  proposals: ProposalRow[];
  profiles: { role: string; profile_id: number; name: string; model: string; provider: string }[];
}

interface Article {
  proposal_revision: number;
  content_hash: string;
  source_hash: string;
  created_at: string;
  draft: {
    brief: string; title: string; description: string; h1: string;
    sections: { level: number; heading: string; paragraphs: string[] }[];
    faq: { question: string; answer: string }[];
    citations: { claim: string; evidence_id: string }[];
    links: { path: string; anchor: string }[];
    keyword_cluster: string[];
    search_intent: string;
    schema_suggestions: string[];
    image_brief: { purpose: string; alt: string };
    page_issues: string[]; intent_gaps: string[]; preserved: string[];
    repair_targets: string[]; expected_benefits: string[]; risks: string[];
  };
  diff: { added?: string[]; removed?: string[]; title_changed: boolean; description_changed: boolean };
}

interface QA {
  qa_id: string;
  proposal_revision: number;
  reviewed_at: string;
  report: {
    overall_status: string;
    dimension_results: Record<string, string>;
    blocking_issues: { dimension: string; location: string; problem: string }[];
    warnings: string[];
    unsupported_claims: string[];
    source_gaps: string[];
    repair_instructions: string[];
    verified_facts: { claim: string; evidence_id: string }[];
  };
}

interface ProposalDetail {
  task: ProposalRow;
  run: { target_url: string; source_page_version?: string; original?: { title: string; description: string; blocks: { text: string }[] } };
  approval?: {
    approval_id: string; approval_version: number; actor_type: string;
    proposal_revision: number; policy_revision: number; qa_hash: string;
    allowed_actions: string[]; expires_at: string; revoked_at?: string; revocation_reason?: string;
  };
  stages?: { id: string; role: string; type: string; output?: { result?: { article?: Article; qa?: QA }; error?: string } }[];
  usage: { input_tokens: number; output_tokens: number; cost_eur?: number };
  sources?: { id: string; kind: string; paths: string[]; data: unknown }[];
}

const fieldClass = "h-9 max-w-full rounded-md border bg-background px-2 text-sm";
const roleKeys = [
  ["seo_content", "Writer Profile"], ["seo_qa", "Reviewer Profile"],
  ["seo_repairer", "Repairer Profile"], ["seo_final_qa", "Final QA Profile"],
] as const;

export function AutonomousContent({ site }: { site: SEOSite }) {
  const url = sitePath(site.id) + "/autonomous";
  const [requestVersion, setRequestVersion] = useState(0);
  const result = useSEORequest<Workspace>(url, requestVersion);
  const [selected, setSelected] = useState("");
  const [working, setWorking] = useState(false);
  const [error, setError] = useState("");
  const workspace = result?.value;
  const proposalID = selected || workspace?.proposals[0]?.proposal_id || "";
  const detail = useSEORequest<ProposalDetail>(proposalID ? url + "/proposals/" + proposalID : null, requestVersion);
  const running = workspace?.proposals.some((row) => row.state === "running" || row.state === "queued");
  useEffect(() => {
    if (!running) return;
    const timer = window.setInterval(() => setRequestVersion((version) => version + 1), 3500);
    return () => window.clearInterval(timer);
  }, [running]);

  async function apply(path: string, method: string, body: string, key?: string): Promise<boolean> {
    setWorking(true);
    setError("");
    try {
      await http(url + path, { method, body, headers: key ? { "Idempotency-Key": key } : undefined });
      setRequestVersion((version) => version + 1);
      return true;
    } catch (problem) {
      setError(problem instanceof Error ? problem.message : String(problem));
      return false;
    } finally {
      setWorking(false);
    }
  }

  if (!workspace) return <Notice error={Boolean(result?.error)}>{result?.error ?? t("Loading SEO records…")}</Notice>;
  const policy = workspace.policy;
  return (
    <Card>
      <CardHeader><CardTitle>{t("Autonomous content")}</CardTitle></CardHeader>
      <CardContent className="space-y-5">
        {error && <Notice error>{t(error)}</Notice>}
        <section className="space-y-2">
          <h3 className="font-medium">{t("Content automation policy")}</h3>
          {policy && <Badge variant="outline">{t("Policy revision {revision}", { revision: policy.revision })} · {t(policy.enabled ? "Enabled" : "Disabled")}</Badge>}
          {workspace.can_manage ? (
            <AutomationPolicyForm key={policy?.revision ?? 0} policy={policy} paths={site.paths} working={working}
              onSave={(change: PolicyChange) => void apply("/policy", "PUT", JSON.stringify(change))} />
          ) : policy ? (
            <p className="text-sm text-muted-foreground">{policy.settings.allowed_paths.join(" · ")}</p>
          ) : <p className="text-sm text-muted-foreground">{t("No content automation policy.")}</p>}
        </section>
        {(workspace.can_manage || workspace.profiles.length > 0) && (
          <dl className="grid grid-cols-[auto_1fr] gap-x-4 gap-y-1 text-sm">
            {roleKeys.map(([role, label]) => {
              const profile = workspace.profiles.find((item) => item.role === role);
              return <div className="contents" key={role}>
                <dt>{t(label)}</dt>
                <dd className="break-words text-muted-foreground">{profile ? `${profile.name} · ${profile.provider}/${profile.model} (#${profile.profile_id})` : t("Unavailable profile")}</dd>
              </div>;
            })}
          </dl>
        )}
        {policy?.enabled && workspace.can_manage && (
          <ProductionForm key={policy.revision} policy={policy} disabled={working || site.status !== "active"}
            onSubmit={async (body, key) => {
              const accepted = await apply("/tasks", "POST", body, key);
              if (accepted) setSelected("");
              return accepted;
            }} />
        )}
        {workspace.proposals.length > 0 && (
          <label className="flex flex-wrap items-center gap-2 text-sm">
            {t("Content proposal")}
            <select className={fieldClass} value={proposalID} onChange={(event) => setSelected(event.target.value)}>
              {workspace.proposals.map((row) => <option value={row.proposal_id} key={row.proposal_id}>{row.target_path} · {t(row.state)}</option>)}
            </select>
          </label>
        )}
        {detail?.error && <Notice error>{detail.error}</Notice>}
        {detail?.value && <ProposalView key={proposalID} proposal={detail.value} canManage={workspace.can_manage && !working}
          onRevoke={(id) => void apply("/approvals/" + id + "/revoke", "POST", JSON.stringify({ reason: "owner_revoked" }))} />}
      </CardContent>
    </Card>
  );
}

function ProductionForm({
  policy, disabled, onSubmit,
}: {
  policy: AutomationPolicy;
  disabled: boolean;
  onSubmit: (body: string, key: string) => Promise<boolean>;
}) {
  const [target, setTarget] = useState(policy.settings.allowed_paths[0] ?? "");
  const [language, setLanguage] = useState(policy.settings.allowed_languages[0] ?? "");
  const [mode, setMode] = useState(policy.settings.allowed_actions.includes("create_body_draft") ? "create" : "update");
  const [goal, setGoal] = useState("");
  const request = useRef<{ body: string; key: string } | null>(null);
  async function submit(event: FormEvent) {
    event.preventDefault();
    const body = JSON.stringify({ goal: goal.trim(), content: { mode, target_path: target, language } });
    if (request.current?.body !== body) request.current = { body, key: crypto.randomUUID() };
    if (await onSubmit(body, request.current.key)) {
      setGoal("");
      request.current = null;
    }
  }
  return (
    <form className="space-y-3 border-t pt-4" onSubmit={submit}>
      <div className="flex flex-wrap gap-3">
        <label className="space-x-2 text-sm">
          {t("Task type")}
          <select className={fieldClass} value={mode} onChange={(event) => setMode(event.target.value)}>
            {policy.settings.allowed_actions.includes("create_body_draft") && <option value="create">{t("New article")}</option>}
            {policy.settings.allowed_actions.includes("update_body_blocks") && <option value="update">{t("Optimize existing article")}</option>}
          </select>
        </label>
        <label className="space-x-2 text-sm">
          {t("Destination path")}
          <select className={fieldClass} value={target} onChange={(event) => setTarget(event.target.value)}>
            {policy.settings.allowed_paths.map((path) => <option key={path}>{path}</option>)}
          </select>
        </label>
        <label className="space-x-2 text-sm">
          {t("Language")}
          <select className={fieldClass} value={language} onChange={(event) => setLanguage(event.target.value)}>
            {policy.settings.allowed_languages.map((code) => <option key={code}>{code}</option>)}
          </select>
        </label>
      </div>
      <label className="block space-y-1 text-sm">{t("Goal")}
        <Textarea value={goal} onChange={(event) => setGoal(event.target.value)} required maxLength={2400} />
      </label>
      <Button disabled={disabled || !target || !goal.trim()}>{t("Start content workflow")}</Button>
    </form>
  );
}

function ArticleView({ article }: { article: Article }) {
  const draft = article.draft;
  const notes = [
    ["Page issues", draft.page_issues], ["Search intent gaps", draft.intent_gaps],
    ["Preserved content", draft.preserved], ["Changes to make", draft.repair_targets],
    ["Expected benefits", draft.expected_benefits], ["Risks", draft.risks],
  ] as const;
  return (
    <div className="space-y-3 break-words">
      <p className="font-medium">{draft.title}</p>
      <p>{draft.description}</p>
      <p>{t("Content brief")} · {draft.brief}</p>
      <p>{t("Search intent")} · {draft.search_intent} · {draft.keyword_cluster.join(", ")}</p>
      <p className="font-medium">{draft.h1}</p>
      {draft.sections.map((section, index) => <section className="space-y-1" key={index}>
        <p className="font-medium">H{section.level} · {section.heading}</p>
        {section.paragraphs.map((paragraph, i) => <p className="whitespace-pre-wrap" key={i}>{paragraph}</p>)}
      </section>)}
      {draft.faq.map((item, index) => <div key={index}><p className="font-medium">{item.question}</p><p>{item.answer}</p></div>)}
      <p>{t("Image brief")} · {draft.image_brief.purpose} · {draft.image_brief.alt}</p>
      <p>{t("Schema suggestions")} · {draft.schema_suggestions.join(", ")}</p>
      <ul>{draft.links.map((link) => <li key={link.path}>{link.anchor} · <code>{link.path}</code></li>)}</ul>
      <ul>{draft.citations.map((citation, index) => <li key={index}>{citation.claim} · <code>{citation.evidence_id}</code></li>)}</ul>
      {notes.map(([label, entries]) => entries.length > 0 && <div key={label}>
        <p className="font-medium">{t(label)}</p><ul className="ml-5 list-disc">{entries.map((entry, index) => <li key={index}>{entry}</li>)}</ul>
      </div>)}
      <p className="break-all text-xs text-muted-foreground">{article.content_hash}</p>
    </div>
  );
}

function ProposalView({
  proposal, canManage, onRevoke,
}: {
  proposal: ProposalDetail;
  canManage: boolean;
  onRevoke: (id: string) => void;
}) {
  const [left, setLeft] = useState<number | null>(null);
  const [right, setRight] = useState<number | null>(null);
  const stages = proposal.stages ?? [];
  const articles = stages.flatMap((stage) => stage.output?.result?.article ? [stage.output.result.article] : []);
  const latest = articles.at(-1)?.proposal_revision;
  const earliest = proposal.run.original ? 0 : articles[0]?.proposal_revision;
  const approval = proposal.approval;
  const active = approval && !approval.revoked_at && new Date(approval.expires_at).getTime() > Date.now();
  function comparison(value: number | undefined, choose: (version: number) => void) {
    const article = articles.find((item) => item.proposal_revision === value);
    const original = value === 0 ? proposal.run.original : undefined;
    return (
      <div className="min-w-0 space-y-3 rounded-md border p-3 text-sm">
        <select aria-label={t("Proposal revision")} className={fieldClass} value={value ?? ""} onChange={(event) => choose(Number(event.target.value))}>
          {proposal.run.original && <option value={0}>{t("Original content")}</option>}
          {articles.map((item) => <option key={item.proposal_revision} value={item.proposal_revision}>
            {t("Revision {revision}", { revision: item.proposal_revision })}
          </option>)}
        </select>
        {original && <div className="space-y-2 break-words"><p className="font-medium">{original.title}</p><p>{original.description}</p>
          {original.blocks.map((block, index) => <p key={index}>{block.text}</p>)}
        </div>}
        {article && <ArticleView article={article} />}
      </div>
    );
  }
  return (
    <section className="space-y-4 border-t pt-4">
      <div className="flex flex-wrap items-center gap-2">
        <code className="break-all">{proposal.run.target_url}</code>
        <Badge variant="outline">{t(proposal.task.state)}</Badge>
        {proposal.task.end_reason && <span className="text-sm">{t(proposal.task.end_reason)}</span>}
      </div>
      <p className="text-sm">{t("{count} reported tokens", { count: proposal.usage.input_tokens + proposal.usage.output_tokens })}
        {typeof proposal.usage.cost_eur === "number" && <> · {t("Recorded model cost")} €{proposal.usage.cost_eur.toFixed(4)}</>}
      </p>
      {articles.length > 0 && (
        <div className="space-y-2">
          <h4 className="font-medium">{t("Compare content revisions")}</h4>
          <div className="grid gap-2 lg:grid-cols-2">{comparison(left ?? earliest, setLeft)}{comparison(right ?? latest, setRight)}</div>
        </div>
      )}
      {proposal.sources?.length ? (
        <details className="space-y-2 rounded-md border p-3 text-sm">
          <summary className="cursor-pointer">{t("Frozen content sources")}</summary>
          {proposal.sources.map((source) => (
            <div className="space-y-1" key={source.id}>
              <p className="break-all">{t(source.kind)} · {source.paths.join(" · ")} · <code>{source.id}</code></p>
              <pre className="whitespace-pre-wrap break-all text-xs">{JSON.stringify(source.data, null, 2)}</pre>
            </div>
          ))}
        </details>
      ) : null}
      {stages.map((stage) => {
        const qa = stage.output?.result?.qa;
        const article = stage.output?.result?.article;
        return (
          <details className="space-y-2 rounded-md border p-2 text-sm" key={stage.id}>
            <summary className="cursor-pointer">
              {t(stage.role)}
              {qa && <> · {t(qa.report.overall_status)} · {t("Revision {revision}", { revision: qa.proposal_revision })}</>}
              {article && <> · {t("Revision {revision}", { revision: article.proposal_revision })}</>}
              {stage.output?.error && <> · {t(stage.output.error)}</>}
            </summary>
            {qa && <>
              <dl className="grid grid-cols-2 gap-1">
                {Object.entries(qa.report.dimension_results).map(([dimension, status]) =>
                  <div className="contents" key={dimension}><dt>{t(dimension)}</dt><dd>{t(status)}</dd></div>)}
              </dl>
              <ul>{qa.report.blocking_issues.map((issue, index) => <li key={index}>{t(issue.dimension)} · {issue.location} · {issue.problem}</li>)}</ul>
              <ul>{[...qa.report.warnings, ...qa.report.unsupported_claims, ...qa.report.source_gaps, ...qa.report.repair_instructions]
                .map((entry, index) => <li key={index}>{entry}</li>)}</ul>
              <ul>{qa.report.verified_facts.map((fact, index) => <li key={index}>{fact.claim} · <code>{fact.evidence_id}</code></li>)}</ul>
            </>}
            {article && <dl className="space-y-1">
              <dt>{t("Added text")}</dt><dd>{article.diff.added?.join(" · ")}</dd>
              <dt>{t("Removed text")}</dt><dd>{article.diff.removed?.join(" · ")}</dd>
            </dl>}
          </details>
        );
      })}
      {approval && (
        <div className="space-y-2 rounded-md border p-3 text-sm">
          <h4 className="font-medium">{t("Machine approval")} · {t(approval.revoked_at ? "Revoked" : active ? "Approved" : "Expired")}</h4>
          <p className="break-all">{approval.approval_id} · {t("Revision {revision}", { revision: approval.proposal_revision })}</p>
          <p>{approval.allowed_actions.map((action) => t(action)).join(" · ")} · {new Date(approval.expires_at).toLocaleString()}</p>
          {approval.revocation_reason && <p>{t(approval.revocation_reason)}</p>}
          {active && canManage && <Button variant="destructive" size="sm" onClick={() => onRevoke(approval.approval_id)}>{t("Revoke authorization")}</Button>}
        </div>
      )}
    </section>
  );
}
