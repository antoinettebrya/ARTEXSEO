"use client";

import { type ReactNode } from "react";
import Link from "next/link";
import { usePathname } from "next/navigation";

import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { t } from "@/i18n";
import type { Settings } from "@/lib/types";
import { sidebarItems } from "@/navigation/sidebar/sidebar-items";

import { type ConsoleRow, Notice, SEOCollection } from "./records";
import { AutonomousContent } from "./autonomous-content";
import { AutonomousRelease } from "./autonomous-release";
import { MCPPanel, RegistryPanel } from "./registry";
import { SEOPageCatalog } from "./page-catalog";
import { SEODataSync } from "./search-sources";
import { useSEO, useSEORequest, sitePath } from "./session";
import { GoalForm, SEOSitesPanel, SEOTasksPanel } from "./tasks";
import { SEOGrowthPolicy, SEOTopicFindings } from "./topics";
import { SEOTemplateSources } from "./template-sources";
import { WordPressApprovals, WordPressAssetsSlot, WordPressExecutions } from "./wordpress";

const siteCollections: Record<string, string> = {
  traffic: "traffic",
  commands: "commands",
  "llm-records": "models",
  workspace: "workspace",
  approvals: "approvals",
  "asset-intercept": "cms",
};
const operatorSlots = new Set(["llm", "agents", "mcp", "skills", "tools", "notify", "chat-bridge", "logs", "settings"]);
const sharedPages = new Set(["llm", "logs"]);

export function SEOPage({ children }: { children: ReactNode }) {
  const path = usePathname().replace(/\/+$/, "");
  const { data, error, site } = useSEO();
  const root = path.endsWith("/detail") ? path.slice(0, -"/detail".length) : path;
  const nav = sidebarItems.flatMap((group) => group.items).find((item) => "url" in item && item.url === root);
  if (!nav) {
    return <Notice>{t("This workspace route is unavailable.")}</Notice>;
  }
  const id = nav.id;
  const operatorOnly = operatorSlots.has(id);
  if (data && !data.member && sharedPages.has(id)) {
    return (
      <div data-seo-slot={id} className="min-w-0">
        {children}
      </div>
    );
  }

  function renderSlot() {
    if (error) return <Notice error>{error}</Notice>;
    if (!data) return <Notice>{t("Loading SEO workspace…")}</Notice>;
    if (data.member && operatorOnly) return <Notice>{t("This page requires the workspace operator.")}</Notice>;
    if (id === "agents" || id === "skills" || id === "tools") return <RegistryPanel view={id} />;
    if (id === "settings") return <WorkspaceSettings runtimeEnabled={data.shared_tasks_enabled} />;
    if (id === "assets") return <><SEOSitesPanel /><WordPressAssetsSlot />{site && <><SEOPageCatalog key={site.id} site={site.id} mode="assets" /><SEOTemplateSources key={site.id + "-templates"} site={site.id} /></>}</>;
    if (id === "notify") return <Notice>{t("SEO event subscriptions are awaiting integration.")}</Notice>;
    if (id === "chat-bridge") return <Notice>{t("SEO conversation channels are awaiting integration.")}</Notice>;
    if (!site) {
      return (
        <Notice>
          <p>{t("No approved site is available for this session.")}</p>
          {!data.member && (
            <Button asChild variant="outline" className="mt-3">
              <Link href="/function/assets">{t("SEO Sites and Pages")}</Link>
            </Button>
          )}
        </Notice>
      );
    }
    if (id === "dashboard") return <Overview key={site.id} />;
    if (id === "chat")
      return <GoalForm key={site.id} site={site} enabled={data.shared_tasks_enabled} member={data.member} />;
    if (id === "tasks") return <SEOTasksPanel key={site.id} site={site} detail={root !== path} />;
    if (id === "mcp") return <MCPPanel key={site.id} site={site} />;
    if (id === "intercept") return <><SitePolicy /><SEOGrowthPolicy key={site.id} site={site} /><SEOPageCatalog key={site.id + "-policy"} site={site.id} mode="policy" /><SEOTemplateSources key={site.id + "-template-policy"} site={site.id} settings /></>;
    if (id === "sync") return <><SEODataSync key={site.id} site={site} /><SEOPageCatalog key={site.id + "-sync"} site={site.id} mode="sync" /></>;
    if (id === "findings") return <><SEOTopicFindings key={site.id} site={site} /><SEOPageCatalog key={site.id + "-findings"} site={site.id} mode="findings" /><SEOCollection kind="findings" /></>;
    if (id === "workspace") return <><AutonomousContent key={site.id} site={site} /><AutonomousRelease key={site.id} site={site} /><SEOPageCatalog key={site.id + "-workspace"} site={site.id} mode="workspace" /><SEOCollection kind="workspace" /><WordPressApprovals key={site.id} site={site.id} /></>;
    if (id === "approvals") return <WordPressApprovals key={site.id} site={site.id} />;
    if (id === "commands") return <><SEOCollection kind="commands" /><WordPressExecutions key={site.id} site={site.id} /></>;
    const collection = siteCollections[id];
    return collection ? (
      <SEOCollection kind={collection} />
    ) : (
      <Notice>{t("This workspace route is unavailable.")}</Notice>
    );
  }

  return (
    <section className="mx-auto min-w-0 max-w-screen-2xl space-y-5" data-seo-slot={id}>
      <div className="flex flex-wrap items-start justify-between gap-2 border-b pb-4">
        <h1 className="font-semibold text-2xl tracking-tight">{nav.title}</h1>
        {site && <span className="max-w-full break-all text-muted-foreground text-sm">{site.origin}</span>}
      </div>
      {renderSlot()}
    </section>
  );
}

function Overview() {
  const { site } = useSEO();
  const result = useSEORequest<{ rows: ConsoleRow[] }>(site ? sitePath(site.id) + "/collections/summary" : null);
  if (result?.error) return <Notice error>{result.error}</Notice>;
  if (!result?.value) return <Notice>{t("Loading SEO records…")}</Notice>;
  return (
    <>
      <div className="grid gap-3 sm:grid-cols-2 xl:grid-cols-4">
        {result.value.rows.map((row) => (
          <Card key={row.id} className="gap-2">
            <CardHeader>
              <CardTitle className="text-muted-foreground text-sm">{t(row.label)}</CardTitle>
            </CardHeader>
            <CardContent className="font-semibold text-2xl tabular-nums">{row.detail}</CardContent>
          </Card>
        ))}
      </div>
      <div className="flex items-center justify-between gap-3">
        <h2 className="font-medium">{t("SEO Tasks")}</h2>
        <Button asChild size="sm" variant="outline">
          <Link href="/function/tasks">{t("View tasks")}</Link>
        </Button>
      </div>
      <SEOCollection kind="tasks" />
    </>
  );
}

function SitePolicy() {
  const { site, data } = useSEO();
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("Approved paths")}</CardTitle>
      </CardHeader>
      <CardContent className="space-y-3">
        <p className="text-muted-foreground text-sm">
          {data?.member
            ? t("Site member access is read-only.")
            : t("SEO planning can read the approved paths. External writes require an approved execution.")}
        </p>
        <ul className="space-y-1">
          {site?.paths.map((path) => (
            <li key={path}>
              <code className="break-all text-sm">{path}</code>
            </li>
          ))}
        </ul>
      </CardContent>
    </Card>
  );
}

function WorkspaceSettings({ runtimeEnabled }: { runtimeEnabled: boolean }) {
  const settings = useSEORequest<Settings>("/settings");
  if (settings?.error) return <Notice error>{settings.error}</Notice>;
  if (!settings?.value) return <Notice>{t("Loading SEO records…")}</Notice>;
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("SEO runtime and access")}</CardTitle>
      </CardHeader>
      <CardContent>
        <dl className="grid gap-3 text-sm sm:grid-cols-[minmax(12rem,1fr)_1fr]">
          <dt>{t("Shared task runtime")}</dt>
          <dd>{runtimeEnabled ? t("Enabled") : t("Disabled")}</dd>
          <dt>{t("Task concurrency")}</dt>
          <dd>{settings.value.task_concurrency_enabled ? settings.value.task_concurrency_limit : t("Unlimited")}</dd>
          <dt>{t("Model Pool")}</dt>
          <dd>{settings.value.llm_pool_enabled ? t("Enabled") : t("Disabled")}</dd>
          <dt>{t("Site member access")}</dt>
          <dd>{t("Read-only")}</dd>
        </dl>
      </CardContent>
    </Card>
  );
}
