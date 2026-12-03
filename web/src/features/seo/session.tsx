"use client";

import { createContext, type ReactNode, useContext, useEffect, useState } from "react";

import { t } from "@/i18n";
import { http } from "@/lib/api";
import { getLocalStorageValue, setLocalStorageValue } from "@/lib/local-storage.client";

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
  selectSite: (id: string) => void;
  reloadSites: () => void;
}

const SEOContext = createContext<SEOContextValue | null>(null);
const sitePreference = "artex_seo_site";

export function SEOProvider({ children }: { children: ReactNode }) {
  const [selected, setSelected] = useState("");
  const [revision, setRevision] = useState(0);
  const result = useSEORequest<WorkspaceSession>(seoPath + "/sites", revision);
  useEffect(() => {
    const linkedSite = new URLSearchParams(window.location.search).get("site");
    setSelected(linkedSite || getLocalStorageValue(sitePreference) || "");
  }, []);

  const data = result?.value;
  const site = data?.sites.find((item) => item.id === selected) ?? data?.sites[0];
  function selectSite(id: string) {
    setSelected(id);
    setLocalStorageValue(sitePreference, id);
  }
  return (
    <SEOContext.Provider
      value={{ data, error: result?.error, site, selectSite, reloadSites: () => setRevision((n) => n + 1) }}
    >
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
        disabled={!site}
        onChange={(event) => selectSite(event.target.value)}
      >
        {!site && <option value="">{t("No SEO site")}</option>}
        {data?.sites.map((item) => (
          <option key={item.id} value={item.id}>
            {item.name}
          </option>
        ))}
      </select>
    </div>
  );
}

export function sitePath(id: string) {
  return seoPath + "/sites/" + encodeURIComponent(id);
}

export function seoTaskHref(site: string, task: string) {
  return "/function/tasks/detail?" + new URLSearchParams({ site, id: task });
}
