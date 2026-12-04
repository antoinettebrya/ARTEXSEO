"use client";

import Link from "next/link";
import { useId, useState, type FormEvent } from "react";
import { Download } from "lucide-react";
import { CopyButton } from "@/components/copy-button";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { http } from "@/lib/api";
import { t } from "@/i18n";
import { type ConsoleRow, Notice, RecordTable } from "./records";
import { sitePath, useSEO, useSEORequest } from "./session";

interface BridgeState {
  connection: null | {
    connection_id: string;
    revision: number;
    status: string;
    origin: string;
    remote_site_identity: string;
    verified_at: string;
    profile: {
      identity: { wp_version: string; bridge_version: string; user_id: number; capability_version: string };
      capabilities?: Record<string, boolean>;
    };
  };
  can_operate: boolean;
  can_review: boolean;
  write_pilot: boolean;
}

interface RemoteObject {
  id: number;
  title: { raw?: string; rendered?: string };
  status: string;
  modified_gmt?: string;
}

interface Approval {
  id: string;
  status: string;
  version: number;
  proposal_id: string;
  proposal_revision: number;
  task_id: string;
  approver_id?: string;
  expires_at: string;
  proposed_changes?: Record<string, unknown>;
  actions: { action_id: string; action_type: string; locator: string }[];
}

interface Preflight {
  plan_hash: string;
  source_path: string;
  can_execute: boolean;
  actions: {
    action_id: string;
    action_type: string;
    remote_object_id: number;
    expected_before_hash: string;
    approved_after_hash: string;
  }[];
}

interface Execution {
  execution_id: string;
  status: string;
  version: number;
  source_path: string;
  operation: string;
  approval_id: string;
  fencing_token: number;
  lease_until?: string;
  restorable?: boolean;
  created_at: string;
  events?: { version: number; status: string; reason: string; created_at: string }[];
  receipts?: {
    version: number;
    status: string;
    reason?: string;
    remote_receipt?: { remote_object_id: number; remote_revision_id: number; payload_hash: string };
    observed_field_hashes?: Record<string, string>;
  }[];
  dispatches?: { version: number; request_started_at: string; response_status: number }[];
}

const capabilityLabels: Record<string, string> = {
  conditional_update: "Conditional update",
  content_update: "Content update",
  draft_creation: "Draft creation",
  independent_readback: "Independent readback",
  internal_links: "Internal links",
  media: "Media",
  media_alt: "Media Alt",
  pages: "Pages",
  page_draft_updates: "Page draft updates",
  posts: "Posts",
  revisions: "Revisions",
  title_update: "Title update",
};

function wpPath(site: string) {
  return sitePath(site) + "/wordpress";
}

function wpPost<T>(path: string, data: unknown, key?: string) {
  return http<T>(path, {
    method: "POST",
    body: JSON.stringify(data),
    headers: key ? { "Idempotency-Key": key } : undefined,
  });
}

function useBridgeAction() {
  const [busy, setBusy] = useState(false);
  const [failure, setFailure] = useState("");
  async function run(action: () => Promise<void>) {
    setBusy(true);
    setFailure("");
    try {
      await action();
    } catch (error) {
      setFailure(error instanceof Error ? error.message : String(error));
    } finally {
      setBusy(false);
    }
  }
  return { busy, failure, run };
}

function WordPressBridgeHeader() {
  return (
    <CardHeader className="flex flex-wrap items-center justify-between gap-2">
      <CardTitle role="heading" aria-level={2}>WordPress Bridge</CardTitle>
      <Button asChild size="sm" variant="outline">
        <a href="/downloads/artexseo-bridge.zip" download="artexseo-bridge.zip" aria-label="下载插件（ZIP），WordPress Bridge">
          <Download aria-hidden="true" data-icon="inline-start" />
          下载插件（ZIP）
        </a>
      </Button>
    </CardHeader>
  );
}

export function WordPressAssets({ site, member }: { site: string; member: boolean }) {
  const path = wpPath(site);
  const pairingHelpId = useId();
  const [refresh, setRefresh] = useState(0);
  const [healthy, setHealthy] = useState<number>();
  const [kind, setKind] = useState("post");
  const [object, setObject] = useState<number>();
  const state = useSEORequest<BridgeState>(path, refresh);
  const connection = state?.value?.connection;
  const active = connection?.status === "verified";
  const records = useSEORequest<{ objects: RemoteObject[] }>(active ? path + "/objects/" + kind : null, refresh);
  const revisions = useSEORequest<{ revisions: RemoteObject[] }>(
    active && object && kind !== "media" ? path + "/objects/" + kind + "/" + object + "/revisions" : null,
    refresh,
  );
  const action = useBridgeAction();

  async function connect(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const form = event.currentTarget;
    const values = new FormData(form);
    const pairingCode = values.get("pairing_code");
    const credentials = pairingCode !== null ? { pairing_code: String(pairingCode).trim() } : {
      login: values.get("login"),
      application_password: values.get("password"),
      bridge_key: values.get("signing"),
      remote_site_identity: values.get("identity"),
    };
    await action.run(async () => {
      await http(path, {
        method: "PUT",
        body: JSON.stringify({ ...credentials, expected_revision: connection?.revision || 0 }),
      });
      form.reset();
      setHealthy(undefined);
      setRefresh((v) => v + 1);
    });
  }

  return (
    <Card className="min-w-0">
      <WordPressBridgeHeader />
      <CardContent className="space-y-4">
        {state?.error && <Notice error>{state.error}</Notice>}
        {action.failure && <Notice error>{action.failure}</Notice>}
        {!member && state?.value && (
          <form onSubmit={connect} className="space-y-3 rounded border p-3">
            <p id={pairingHelpId} className="text-sm text-muted-foreground">
              在 WordPress 后台「设置 → ARTEXSEO Bridge」复制连接码，再粘贴到这里。
            </p>
            <label className="block space-y-1 text-sm">
              WordPress Bridge 连接码
              <Input name="pairing_code" type="password" required autoComplete="off" autoCapitalize="none"
                spellCheck={false} aria-describedby={pairingHelpId} />
            </label>
            <Button type="submit" disabled={action.busy}>
              {connection ? "使用连接码更新连接" : "连接 WordPress"}
            </Button>
          </form>
        )}
        {connection ? (
          <>
            <dl className="grid gap-2 break-all text-sm sm:grid-cols-[auto_1fr]">
              <dt>{t("Status")}</dt><dd><Badge variant="secondary">{t(connection.status)}</Badge></dd>
              <dt>WordPress 安装 UUID</dt><dd>{connection.remote_site_identity}</dd>
              <dt>{t("Connection ID")}</dt><dd>{connection.connection_id}</dd>
              <dt>{t("Version")}</dt><dd>WordPress {connection.profile.identity.wp_version} · Bridge {connection.profile.identity.bridge_version || "1"} · {t("Revision")} {connection.revision}</dd>
              <dt>{t("Execution user")}</dt><dd>{connection.profile.identity.user_id}</dd>
              <dt>{t("Capability version")}</dt><dd className="font-mono">{connection.profile.identity.capability_version || "—"}</dd>
              <dt>{t("Connection health")}</dt><dd>{healthy === connection.revision ? t("Verified") : "—"}</dd>
            </dl>
            {connection.profile.capabilities && (
              <ul className="grid gap-2 text-sm sm:grid-cols-2">
                {Object.entries(connection.profile.capabilities).sort(([a], [b]) => a.localeCompare(b)).map(([key, ok]) => (
                  <li key={key} className="flex items-center justify-between gap-2 rounded border px-2 py-1">
                    <span>{t(capabilityLabels[key] || key)}</span><Badge variant={ok ? "secondary" : "outline"}>{ok ? t("Verified") : t("Unsupported")}</Badge>
                  </li>
                ))}
              </ul>
            )}
            <div className="flex flex-wrap gap-2">
              <Button type="button" size="sm" variant="outline" disabled={action.busy || !active}
                onClick={() => void action.run(async () => {
                  setHealthy(undefined);
                  const result = await wpPost<{ connection_revision: number }>(path + "/health", {});
                  setHealthy(result.connection_revision);
                })}>{t("Check connection")}</Button>
              {!member && active && <Button type="button" size="sm" variant="outline" disabled={action.busy}
                onClick={() => void action.run(async () => {
                  await wpPost(path + "/discover", { expected_revision: connection.revision });
                  setHealthy(undefined);
                  setRefresh((v) => v + 1);
                })}>{t("Refresh capabilities")}</Button>}
              {!member && active && <Button type="button" size="sm" variant="outline" disabled={action.busy}
                onClick={() => void action.run(async () => {
                  await wpPost(path + "/disable", {});
                  setHealthy(undefined);
                  setRefresh((v) => v + 1);
                })}>{t("Disable connection")}</Button>}
              {!member && active && <Button asChild size="sm" variant="outline">
                <Link href={{ pathname: "/function/sync", query: { site } }}>前往 SEO 数据同步</Link>
              </Button>}
            </div>
          </>
        ) : state?.value && <p className="text-sm text-muted-foreground">{t("No verified WordPress connection.")}</p>}
        {!member && state?.value && (
          <details className="rounded border p-3 text-sm">
            <summary className="cursor-pointer font-medium">旧版插件手动连接</summary>
            <div className="mt-3 space-y-3">
              <div className="flex flex-wrap items-center gap-2">
                <span className="font-medium">平台站点 ID</span>
                <code className="select-all break-all">{site}</code>
                <CopyButton text={site} label="复制站点 ID" successMessage="已复制站点 ID" />
              </div>
              <p className="text-muted-foreground">
                已有旧版连接可沿用 WordPress 私有配置中的 <code className="break-all">ARTEXSEO_BRIDGE_SITE_ID</code> 和原凭据。
              </p>
              <form onSubmit={connect} className="grid gap-3 sm:grid-cols-2">
                <label className="space-y-1 text-sm">
                  WordPress 安装 UUID
                  <Input name="identity" defaultValue={connection?.remote_site_identity} required autoCapitalize="none" spellCheck={false} />
                </label>
                <label className="space-y-1 text-sm">{t("Username")}<Input name="login" required autoComplete="off" /></label>
                <label className="space-y-1 text-sm">{t("Application Password")}<Input name="password" type="password" required autoComplete="new-password" /></label>
                <label className="space-y-1 text-sm">{t("Bridge signing key")}<Input name="signing" type="password" required autoComplete="new-password" /></label>
                <Button type="submit" variant="outline" className="w-fit" disabled={action.busy}>
                  {connection ? t("Verify and rotate credentials") : t("Connect WordPress")}
                </Button>
              </form>
            </div>
          </details>
        )}
        {active && (
          <div className="space-y-3 border-t pt-4">
            <label className="flex items-center gap-2 text-sm">
              {t("Content objects")}
              <select className="h-8 rounded border bg-background px-2" value={kind}
                onChange={(event) => { setKind(event.target.value); setObject(undefined); }}>
                <option value="post">{t("Posts")}</option><option value="page">{t("Pages")}</option><option value="media">{t("Media")}</option>
              </select>
            </label>
            {records?.error && <Notice error>{records.error}</Notice>}
            {records?.value && (
              <RecordTable rows={records.value.objects.map((item) => ({
                id: String(item.id), label: item.title.raw || item.title.rendered || String(item.id), state: item.status,
                detail: String(item.id), at: item.modified_gmt,
              }))} choose={kind === "media" ? undefined : (row) => setObject(Number(row.id))} />
            )}
            {object && <h3 className="font-medium">{t("Revisions")} · {object}</h3>}
            {revisions?.error && <Notice error>{revisions.error}</Notice>}
            {revisions?.value && <RecordTable rows={revisions.value.revisions.map((item) => ({
              id: String(item.id), label: item.title.raw || String(item.id), state: item.status || "",
              detail: String(item.id), at: item.modified_gmt,
            }))} />}
          </div>
        )}
      </CardContent>
    </Card>
  );
}

export function WordPressApprovals({ site }: { site: string }) {
  const root = wpPath(site);
  const [selection, setSelection] = useState("");
  const [preview, setPreview] = useState<Preflight>();
  const [confirm, setConfirm] = useState(false);
  const [reviewed, setReviewed] = useState(false);
  const [execution, setExecution] = useState<Execution>();
  const [revision, setRevision] = useState(0);
  const state = useSEORequest<BridgeState>(root);
  const rows = useSEORequest<{ rows: ConsoleRow[] }>(sitePath(site) + "/collections/approvals", revision);
  const approval = useSEORequest<Approval>(selection ? root + "/approvals/" + selection : null, revision);
  const info = approval?.value;
  const action = useBridgeAction();

  return (
    <Card>
      <CardHeader><CardTitle>{t("WordPress approvals")}</CardTitle></CardHeader>
      <CardContent className="space-y-3">
        {action.failure && <Notice error>{action.failure}</Notice>}
        {rows?.error && <Notice error>{rows.error}</Notice>}
        {rows?.value && <RecordTable rows={rows.value.rows} choose={(row) => {
          setSelection(row.id); setPreview(undefined); setConfirm(false); setExecution(undefined); setReviewed(false);
        }} />}
        {approval?.error && <Notice error>{approval.error}</Notice>}
        {info && (
          <div className="space-y-3 rounded border p-3 text-sm">
            <div className="break-all">{info.proposal_id} · {t("Revision")} {info.proposal_revision} · {t(info.status)}</div>
            <div className="break-all">{t("Approval version")} {info.version} · {t("Expires")} {new Date(info.expires_at).toLocaleString()}</div>
            <div className="break-all">{t("SEO Tasks")} · {info.task_id}</div>
            {info.approver_id && <div className="break-all">{t("Approver")} · {info.approver_id}</div>}
            <ul className="space-y-1">{info.actions.map((item) => <li className="break-all" key={item.action_id}>{t(item.action_type)} · {item.locator}</li>)}</ul>
            {info.proposed_changes && (
              <details className="rounded border p-2">
                <summary className="cursor-pointer font-medium">{t("Review proposed changes")}</summary>
                <pre className="mt-2 max-h-64 overflow-auto whitespace-pre-wrap break-all text-xs">{JSON.stringify(info.proposed_changes, null, 2)}</pre>
              </details>
            )}
            {info.status === "pending" && info.proposed_changes && state?.value?.can_review && (
              <div className="flex flex-wrap items-center gap-2">
                <label className="flex items-center gap-2">
                  <input type="checkbox" checked={reviewed} onChange={(event) => setReviewed(event.target.checked)} />
                  {t("I reviewed this proposal version")}
                </label>
                {(["approved", "rejected"] as const).map((decision) => (
                  <Button key={decision} variant="outline" disabled={action.busy || !reviewed} onClick={() => void action.run(async () => {
                    await wpPost(root + "/approvals/" + selection + "/decision", { expected_version: info.version, decision }, crypto.randomUUID());
                    setReviewed(false);
                    setRevision((v) => v + 1);
                  })}>{decision === "approved" ? t("Approve") : t("Reject")}</Button>
                ))}
              </div>
            )}
            {info.status === "approved" && state?.value?.can_operate && (
              <Button variant="outline" disabled={action.busy} onClick={() => void action.run(async () => {
                setPreview(undefined);
                setConfirm(false);
                setPreview(await wpPost<Preflight>(root + "/approvals/" + selection + "/preflight", { expected_version: info.version }));
              })}>{t("Run preflight")}</Button>
            )}
            {info.status === "approved" && state?.value?.can_review && (
              <Button className="ml-2" variant="outline" disabled={action.busy} onClick={() => void action.run(async () => {
                await wpPost(root + "/approvals/" + selection + "/decision", { expected_version: info.version, decision: "revoked" }, crypto.randomUUID());
                setPreview(undefined);
                setRevision((v) => v + 1);
              })}>{t("Revoke approval")}</Button>
            )}
            {preview && (
              <div className="space-y-2 border-t pt-3">
                <p className="break-all">{preview.source_path}</p>
                <ul className="space-y-2">{preview.actions.map((item) => (
                  <li key={item.action_id} className="space-y-1 break-all">
                    <div>{t(item.action_type)}{item.remote_object_id ? " · " + item.remote_object_id : ""}</div>
                    <code className="block text-xs">{item.expected_before_hash} → {item.approved_after_hash}</code>
                  </li>
                ))}</ul>
                {preview.can_execute && !execution ? (
                  <div className="flex flex-wrap items-center gap-3">
                    <label className="flex items-center gap-2"><input type="checkbox" checked={confirm} onChange={(e) => setConfirm(e.target.checked)} />{t("Confirm this WordPress execution")}</label>
                    <Button disabled={!confirm || action.busy} onClick={() => void action.run(async () => {
                      const key = preview.plan_hash;
                      setExecution(await wpPost<Execution>(root + "/approvals/" + selection + "/execute",
                        { expected_version: info.version, plan_hash: preview.plan_hash }, key));
                    })}>{t("Execute approved changes")}</Button>
                  </div>
                ) : !execution && <p className="text-muted-foreground">{t("WordPress writes are disabled for this connection.")}</p>}
                {execution && <a className="underline" href={"/function/commands/?site=" + encodeURIComponent(site) + "&execution=" + execution.execution_id}>
                  {t("Execution receipt")} · {t(execution.status)}
                </a>}
              </div>
            )}
          </div>
        )}
      </CardContent>
    </Card>
  );
}

export function WordPressExecutions({ site }: { site: string }) {
  const root = wpPath(site);
  const [selected, setSelected] = useState(() => typeof window === "undefined" ? "" : new URLSearchParams(window.location.search).get("execution") || "");
  const [refresh, setRefresh] = useState(0);
  const state = useSEORequest<BridgeState>(root);
  const rows = useSEORequest<{ rows: ConsoleRow[] }>(sitePath(site) + "/collections/wordpress-executions", refresh);
  const detail = useSEORequest<Execution>(selected ? root + "/executions/" + encodeURIComponent(selected) : null, refresh);
  const execution = detail?.value;
  const action = useBridgeAction();
  const mayReconcile = execution && (["unknown", "partial"].includes(execution.status) ||
    (execution.status === "dispatching" && execution.lease_until && Date.parse(execution.lease_until) < Date.now()));
  const mayRestore = execution?.restorable;
  function update(operation: string) {
    if (!execution) return;
    void action.run(async () => {
      const result = await wpPost<Execution>(root + "/executions/" + execution.execution_id + "/" + operation,
        { expected_version: execution.version }, operation === "restore" ? execution.execution_id + "_restore" : undefined);
      setSelected(result.execution_id);
      setRefresh((v) => v + 1);
    });
  }
  return (
    <Card>
      <CardHeader><CardTitle>{t("WordPress executions")}</CardTitle></CardHeader>
      <CardContent className="space-y-3">
        {(action.failure || rows?.error || detail?.error) && <Notice error>{action.failure || rows?.error || detail?.error}</Notice>}
        {rows?.value && <RecordTable rows={rows.value.rows} choose={(row) => setSelected(row.id)} />}
        {execution && (
          <div className="space-y-3 rounded border p-3 text-sm">
            <div className="break-all">{execution.execution_id} · {t(execution.status)} · {execution.source_path}</div>
            <div className="break-all">{t("Version")} {execution.version} · {t("Fencing token")} {execution.fencing_token}</div>
            <div className="flex flex-wrap gap-2">
              <Button variant="outline" onClick={() => setRefresh((v) => v + 1)}>{t("Refresh")}</Button>
              {state?.value?.can_operate && mayReconcile && <Button variant="outline" disabled={action.busy} onClick={() => update("reconcile")}>{t("Reconcile execution")}</Button>}
              {state?.value?.can_operate && state.value.write_pilot && mayRestore && <Button variant="outline" disabled={action.busy} onClick={() => update("restore")}>{t("Restore approved values")}</Button>}
              {state?.value?.can_operate && execution.status === "claimed" && <Button variant="outline" disabled={action.busy} onClick={() => update("cancel")}>{t("Cancel execution")}</Button>}
            </div>
            {execution.events?.length ? <RecordTable rows={execution.events.map((item) => ({
              id: String(item.version), label: t("Version") + " " + item.version, state: item.status, detail: item.reason, at: item.created_at,
            }))} /> : null}
            {execution.receipts?.length ? <div className="space-y-3">
              <h3 className="font-medium">{t("Execution receipt")}</h3>
              {execution.receipts.map((item) => <div key={item.version} className="space-y-1 break-all rounded border p-2">
                <p>{t(item.status)} · {item.reason}</p>
                {item.remote_receipt && <p>{t("Remote object")} {item.remote_receipt.remote_object_id} · {t("Revision")} {item.remote_receipt.remote_revision_id}</p>}
                {item.observed_field_hashes && Object.entries(item.observed_field_hashes).map(([field, hash]) => <code key={field} className="block text-xs">{field} {hash}</code>)}
              </div>)}
            </div> : null}
          </div>
        )}
      </CardContent>
    </Card>
  );
}

export function WordPressAssetsSlot() {
  const { site, data } = useSEO();
  if (!data) return null;
  if (site) return <WordPressAssets key={site.id} site={site.id} member={data.member} />;

  return (
    <Card className="min-w-0">
      <WordPressBridgeHeader />
      <CardContent>
        <p className="text-sm text-muted-foreground">
          {data.member ? "请联系站点管理员授权访问并完成绑定。" : "添加或选择站点后，即可绑定 WordPress Bridge。"}
        </p>
      </CardContent>
    </Card>
  );
}
