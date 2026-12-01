"use client";

import { type FormEvent, useState } from "react";
import Link from "next/link";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { t } from "@/i18n";
import { http } from "@/lib/api";

import { Notice } from "./records";
import { seoPath, type SEOSite, sitePath, useSEORequest } from "./session";

interface Registry {
  agents: {
    key: string;
    name: string;
    description: string;
    skills: string[];
    tools: string[];
    enabled: boolean;
    model_bound: boolean;
  }[];
  skills: { name: string; description: string; agents: string[] }[];
  tools: {
    key: string;
    description: string;
    output: string;
    permission: string;
    cost: string;
    input_schema: Record<string, unknown>;
    source: string;
    timeout_seconds: number;
    failure: string;
    idempotent: boolean;
  }[];
}

export function RegistryPanel({ view }: { view: "agents" | "skills" | "tools" }) {
  const registry = useSEORequest<Registry>(seoPath + "/registry");
  if (registry?.error) return <Notice error>{registry.error}</Notice>;
  if (!registry?.value) return <Notice>{t("Loading SEO records…")}</Notice>;
  const { agents, skills, tools } = registry.value;
  if (view === "agents") {
    return (
      <div className="space-y-4">
        <Button asChild variant="outline">
          <Link href="/system/llm">{t("Manage model bindings")}</Link>
        </Button>
        <div className="grid gap-3 lg:grid-cols-2">
          {agents.map((agent) => (
            <Card key={agent.key} className="gap-3">
              <CardHeader>
                <CardTitle className="flex flex-wrap items-center gap-2">
                  {agent.name}
                  <Badge variant={agent.enabled ? "default" : "secondary"}>
                    {agent.enabled ? t("Enabled") : t("Registered")}
                  </Badge>
                </CardTitle>
              </CardHeader>
              <CardContent className="space-y-2 text-sm">
                <code className="text-xs">{agent.key}</code>
                <p className="text-muted-foreground">{agent.description}</p>
                <p>{agent.model_bound ? t("Model binding configured") : t("Model binding missing")}</p>
                <ul className="flex flex-wrap gap-1">
                  {[...agent.skills, ...agent.tools].map((name) => (
                    <li key={name}>
                      <Badge variant="outline">{name}</Badge>
                    </li>
                  ))}
                </ul>
              </CardContent>
            </Card>
          ))}
        </div>
      </div>
    );
  }
  if (view === "skills") {
    return (
      <div className="grid gap-3 lg:grid-cols-2">
        {skills.map((item) => (
          <Card className="gap-3" key={item.name}>
            <CardHeader>
              <CardTitle className="break-words font-mono text-sm">{item.name}</CardTitle>
            </CardHeader>
            <CardContent className="space-y-2 text-sm">
              <p>{item.description}</p>
              <ul className="flex flex-wrap gap-1">
                {item.agents.map((name) => (
                  <li key={name}>
                    <Badge variant="outline">{name}</Badge>
                  </li>
                ))}
              </ul>
            </CardContent>
          </Card>
        ))}
      </div>
    );
  }
  return (
    <div className="grid gap-3 lg:grid-cols-2">
      {tools.map((item) => (
        <Card className="gap-3" key={item.key}>
          <CardHeader>
            <CardTitle className="break-words font-mono text-sm">{item.key}</CardTitle>
          </CardHeader>
          <CardContent className="space-y-3 text-sm">
            <p>{item.description}</p>
            <dl className="grid grid-cols-[auto_1fr] gap-x-3 gap-y-2">
              <dt>{t("Source")}</dt>
              <dd>{item.source}</dd>
              <dt>{t("Permission")}</dt>
              <dd>{item.permission}</dd>
              <dt>{t("Timeout")}</dt>
              <dd>{item.timeout_seconds}s</dd>
              <dt>{t("Output")}</dt>
              <dd>{item.output}</dd>
              <dt>{t("Cost")}</dt>
              <dd>{item.cost}</dd>
            </dl>
            <details className="text-muted-foreground">
              <summary>{t("Input schema and failure handling")}</summary>
              <pre className="my-2 overflow-x-auto rounded bg-muted p-2 text-xs">
                {JSON.stringify(item.input_schema, null, 2)}
              </pre>
              <p>{item.failure}</p>
            </details>
          </CardContent>
        </Card>
      ))}
    </div>
  );
}

interface MCPStatus {
  endpoint?: string;
  enabled: boolean;
  available: boolean;
  checked_at?: string;
  tool?: string;
}

export function MCPPanel({ site }: { site: SEOSite }) {
  const path = sitePath(site.id) + "/mcp";
  const [revision, setRevision] = useState(0);
  const [working, setWorking] = useState(false);
  const [error, setError] = useState("");
  const result = useSEORequest<MCPStatus>(path, revision);
  const status = result?.value;

  async function update(method: string, suffix = "", body?: object) {
    setError("");
    setWorking(true);
    try {
      await http<MCPStatus>(path + suffix, { method, body: body ? JSON.stringify(body) : undefined });
    } catch (problem) {
      setError(problem instanceof Error ? problem.message : String(problem));
    } finally {
      setWorking(false);
      setRevision((n) => n + 1);
    }
  }

  function save(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const values = new FormData(event.currentTarget);
    const token = String(values.get("token") ?? "");
    void update("PUT", "", {
      endpoint: String(values.get("endpoint") ?? "").trim(),
      token: values.has("clearToken") ? "" : token || undefined,
      enabled: values.has("enabled"),
    });
  }

  if (result?.error) return <Notice error>{result.error}</Notice>;
  if (!status) return <Notice>{t("Loading SEO records…")}</Notice>;
  const paused = site.status !== "active";

  return (
    <Card>
      <CardHeader>
        <CardTitle className="flex flex-wrap items-center gap-2">
          {t("Site MCP connection")}
          <Badge variant={status.available ? "default" : "secondary"}>
            {status.available ? t("Verified") : status.endpoint ? t("Unverified") : t("Not configured")}
          </Badge>
        </CardTitle>
      </CardHeader>
      <CardContent className="space-y-4">
        <p className="text-muted-foreground text-sm">
          {t(
            "Use an approved HTTPS endpoint on this site's origin. Discovery verifies the read-only summary capability.",
          )}
        </p>
        {status.tool && <p className="break-all font-mono text-sm">{status.tool}</p>}
        {status.checked_at && (
          <p className="text-muted-foreground text-xs">{new Date(status.checked_at).toLocaleString()}</p>
        )}
        {error && (
          <p role="alert" className="text-destructive text-sm">
            {error}
          </p>
        )}
        <form
          key={[revision, status.endpoint, status.enabled].join("|")}
          className="max-w-xl space-y-3"
          onSubmit={save}
        >
          <label className="block space-y-2 text-sm">
            {t("MCP endpoint")}
            <Input
              type="url"
              name="endpoint"
              defaultValue={status.endpoint}
              placeholder={site.origin + "/mcp"}
              required
            />
          </label>
          <label className="block space-y-2 text-sm">
            {t("Optional bearer token")}
            <Input type="password" name="token" autoComplete="off" />
          </label>
          {status.endpoint && (
            <label className="flex gap-2 text-sm">
              <input type="checkbox" name="clearToken" />
              {t("Clear saved token")}
            </label>
          )}
          <label className="flex gap-2 text-sm">
            <input type="checkbox" name="enabled" defaultChecked={status.endpoint ? status.enabled : true} />
            {t("Enabled")}
          </label>
          <div className="flex flex-wrap gap-2">
            <Button type="submit" disabled={working || paused}>
              {t("Save")}
            </Button>
            <Button
              type="button"
              variant="outline"
              disabled={working || paused || !status.enabled}
              onClick={() => update("POST", "/discover")}
            >
              {t("Discover approved tool")}
            </Button>
          </div>
        </form>
      </CardContent>
    </Card>
  );
}
