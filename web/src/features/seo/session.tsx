"use client";

import { createContext, type ReactNode, Suspense, useCallback, useContext, useEffect, useState } from "react";
import { useSearchParams } from "next/navigation";

import { t } from "@/i18n";
import { http } from "@/lib/api";

export const seoPath = "/seo/v1";

export interface SEOSite {
  id: string;
  name: string;
  origin: string;
  status: string;
  profile_version: number;
  paths: string[];
}

interface WorkspaceSession {
  sites: SEOSite[];
  member: boolean;
  shared_tasks_enabled: boolean;
}

export function useSEORequest<T>(path: string | null, revision = 0) {
  const [result, setResult] = useState<{ path: string; value?: T; error?: string }>();
  useEffect(() => {
    if (!path) return;
    const request = new AbortController();
    http<T>(path, { signal: request.signal }).then(
      (value) => {
        if (!request.signal.aborted) setResult({ path, value });
      },
      (error: unknown) => {
        if (!request.signal.aborted) setResult({ path, error: error instanceof Error ? error.message : String(error) });
      },
    );
    return () => request.abort();
  }, [path, revision]);
  return result?.path === path ? result : undefined;
}

interface SEOContextValue {
  data: WorkspaceSession | undefined;
  error: string | undefined;
  site: SEOSite | undefined;
  linkedTask: string;
  selectSite: (id: string) => void;
  reloadSites: () => void;
}

const SEOContext = createContext<SEOContextValue | null>(null);

function SEOURLScope({ update }: { update: (id: string | null, task: string) => void }) {
  const query = useSearchParams();
  useEffect(() => {
    update(query.get("site"), query.get("id") ?? query.get("task") ?? "");
  }, [query, update]);
  return null;
}

export function SEOProvider({ children }: { children: ReactNode }) {
  const [selected, setSelected] = useState("");
  const [linkedTask, setLinkedTask] = useState("");
  const [revision, setRevision] = useState(0);
  const result = useSEORequest<WorkspaceSession>(seoPath + "/sites", revision);
  const updateURLScope = useCallback((id: string | null, task: string) => {
    if (id !== null) setSelected(id);
    setLinkedTask(task);
  }, []);

  const data = result?.value;
  const site = data?.sites.find((item) => item.id === selected);
  function selectSite(id: string) {
    if (id === selected) return;
    setSelected(id);
    const url = new URL(window.location.href);
    if (id) url.searchParams.set("site", id);
    else url.searchParams.delete("site");
    if (url.pathname.replace(/\/+$/, "") === "/function/tasks/detail") {
      url.searchParams.delete("id");
      url.searchParams.delete("task");
      setLinkedTask("");
    }
    window.history.replaceState(null, "", url);
  }
  return (
    <SEOContext.Provider
      value={{ data, error: result?.error, site, linkedTask, selectSite, reloadSites: () => setRevision((n) => n + 1) }}
    >
      <Suspense><SEOURLScope update={updateURLScope} /></Suspense>
      {children}
    </SEOContext.Provider>
  );
}

export function useSEO() {
  const value = useContext(SEOContext);
  if (!value) throw new Error("SEO workspace is unavailable");
  return value;
}

export function SEOSiteSwitcher() {
  const { data, site, selectSite } = useSEO();
  return (
    <div className="px-2 pb-1 group-data-[collapsible=icon]:hidden">
      <label className="sr-only" htmlFor="seo-site-selection">
        {t("SEO site")}
      </label>
      <select
        className="h-8 w-full truncate rounded-md border bg-background px-2 text-sm"
        id="seo-site-selection"
        value={site?.id ?? ""}
        disabled={!data?.sites.length}
        onChange={(event) => selectSite(event.target.value)}
      >
        <option value="">全部站点</option>
        {data?.sites.map((item) => (
          <option key={item.id} value={item.id}>
            {item.name}
          </option>
        ))}
      </select>
    </div>
  );
}

export function SEOSiteChooser() {
  const { data, site, selectSite } = useSEO();
  return (
    <label className="flex flex-wrap items-center gap-2 text-sm">
      选择站点
      <select value={site?.id ?? ""} onChange={(event) => selectSite(event.target.value)}
        className="h-8 max-w-full rounded-md border bg-background px-2 text-sm">
        <option value="">请从授权站点中选择</option>
        {data?.sites.map((item) => <option key={item.id} value={item.id}>{item.name}</option>)}
      </select>
    </label>
  );
}

export function sitePath(id: string) {
  return seoPath + "/sites/" + encodeURIComponent(id);
}

export function seoTaskHref(site: string, task: string) {
  return "/function/tasks/detail?" + new URLSearchParams({ site, id: task });
}
