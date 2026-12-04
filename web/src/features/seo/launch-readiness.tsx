import { useState } from "react";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";

import { Notice } from "./records";
import { useSEORequest } from "./session";

type Status = "ready" | "blocked" | "attention" | "disabled";

interface Check {
  key: string;
  status: Status;
  reason: string;
  affects: string[];
  remediation?: string;
  version?: string;
  identity?: string;
  capabilities?: string[];
  observed_at?: string;
  next_at?: string;
  window_start?: string;
  window_end?: string;
  window_days?: number;
}

interface Readiness {
  checked_at: string;
  checks: Check[];
}

const labels: Record<string, string> = {
  runtime: "主服务", postgres: "PostgreSQL", main_migrations: "主系统迁移", seo_migrations: "SEO 迁移",
  content_policy: "内容生产策略", release_policy: "自动发布策略", seo_content: "写作模型",
  seo_qa: "独立内容审核模型", seo_repairer: "自动修复模型", seo_final_qa: "独立终审模型",
  seo_image_gen: "生图模型", seo_visual_qa: "视觉审核模型", independent_models: "内容审核独立性",
  bridge: "WordPress Bridge", pilot: "真实站点试点授权", seo_adapter: "SEO 字段适配",
  source_gsc: "Google Search Console", source_market: "市场数据", source_pages: "页面采集",
  template_authority: "模板能力与权限", template_runner: "隔离预览程序",
  theme_worker: "主题 Worker", theme_mirror: "隔离主题镜像", storage: "运行存储", backup: "备份恢复演练",
};

const statuses: Record<Status, string> = {
  ready: "已核验", blocked: "未就绪", attention: "需关注", disabled: "未启用",
};

const affects: Record<string, string> = {
  shared_runtime: "共享运行", history: "历史记录", content: "内容生产", post_release: "文章发布",
  recovery: "恢复", image_assets: "图片资产", visual_review: "视觉审核", independent_qa: "独立审核",
  media_import: "媒体导入", template_deployment: "模板发布", seo_fields: "SEO 字段更新",
  search_evidence: "搜索与页面证据", template_discovery: "模板发现", template_preview: "模板预览",
  theme_worker: "主题部署程序", theme_source: "隔离主题源码", evidence: "任务证据",
};

const reasons: Record<string, string> = {
  process_serving: "当前版本正在提供服务。",
  postgres_reachable: "当前数据库可读取。",
  postgres_unavailable: "无法读取 PostgreSQL 状态。",
  migration_checksums_match: "迁移条目和校验值与当前版本一致。",
  migration_ledger_unavailable: "无法读取当前版本所需的迁移账本。",
  migration_ledger_mismatch: "迁移账本存在缺失或不一致。",
  policy_unavailable: "无法读取当前站点策略。",
  site_inactive: "站点当前未启用。",
  content_policy_enabled: "内容生产策略已启用。",
  content_policy_disabled: "站点尚未启用内容生产策略。",
  release_policy_enabled: "当前发布策略和所有者授权有效。",
  release_policy_disabled: "站点尚未启用自动发布。",
  policy_owner_changed: "策略绑定的所有者授权已变更。",
  capability_disabled: "当前站点策略未启用此能力。",
  model_status_unavailable: "无法读取对应模型配置。",
  model_binding_missing: "此角色尚未绑定 Model Profile。",
  model_no_eligible_profile: "当前绑定中没有可执行的候选。请检查凭据、能力、撤销状态和费用模式。",
  model_candidates_configured: "当前候选满足配置检查。此检查未调用模型供应方。",
  models_cooling_down: "所有可用候选均处于模型池冷却期。",
  models_independent: "写作、审核、修复和终审满足独立模型规则。",
  models_not_independent: "内容角色绑定重叠、缺失或不符合允许的审核范围。",
  bridge_identity_verified: "实时签名身份与已登记连接一致。",
  bridge_connection_missing: "未找到当前站点的 WordPress 连接。",
  bridge_connection_unverified: "当前连接尚未完成验证或已停用。",
  bridge_ledger_unavailable: "无法读取连接账本。",
  bridge_identity_changed: "Bridge 连接身份、版本或能力与登记记录不一致。",
  bridge_credentials_unavailable: "应用密码、签名验证或本地凭据读取失败。",
  bridge_probe_unavailable: "当前无法读取签名身份或发布能力。",
  bridge_release_scope_missing: "Bridge 未授权当前策略所需的发布动作。",
  bridge_media_scope_missing: "策略允许配图，但 Bridge 未提供媒体导入能力。",
  pilot_missing_or_expired: "未找到有效的 WRT-30 试点授权。",
  pilot_scope_changed: "试点授权与当前连接或安装身份不匹配。",
  pilot_bridge_not_verified: "试点已配置，尚无法实时核验对应 Bridge。",
  pilot_capability_changed: "当前 Bridge 能力版本与试点授权不一致。",
  pilot_verified: "当前签名身份、能力版本和试点授权一致。",
  seo_adapter_unavailable: "尚未实时核验 SEO 字段适配。",
  seo_plugin_conflict: "站点的 SEO 插件正在接管标题或描述。",
  title_renderer_unsupported: "当前主题的标题输出方式暂未适配。",
  disabled_by_config: "站点尚未启用 Bridge 原生 SEO 字段。",
  metadata_configuration_unsupported: "当前 Bridge SEO 字段配置与首发合同不兼容。",
  seo_adapter_capability_changed: "SEO 字段适配器、字段能力或声明版本与策略不同。",
  seo_adapter_verified: "Bridge SEO 字段能力与发布策略已绑定的版本一致。",
  source_status_unavailable: "无法读取该数据源状态。",
  source_unconfigured: "尚未配置此数据源。",
  source_disabled: "当前策略未启用此数据源。",
  source_ready: "当前配置已有有效的成功归档。",
  source_empty: "同步成功，当前窗口未返回数据行。",
  source_stale: "最近一次成功归档已过当前配置的有效期。",
  source_partial: "部分已配置的数据类型尚未就绪。",
  source_unverified: "当前配置尚未形成验证成功的归档。",
  source_queued: "已安排同步，正在等待执行。",
  source_dispatching: "当前正在执行同步。",
  source_running: "当前正在执行同步。",
  source_waiting: "正在等待下次同步或供应方数据。",
  source_paused: "当前同步已暂停。",
  source_failed: "最近一次同步失败。",
  source_denied: "当前同步授权已失效。",
  source_unknown: "最近一次同步结果仍待核对。",
  template_discovery_configured: "当前 Bridge 支持选定的模板能力。",
  template_bridge_unverified: "尚无法核验当前模板所用的 Bridge。",
  template_discovery_unsupported: "Bridge 当前未声明模板发现能力。",
  template_adapter_unavailable: "策略选定的原生模板适配器未在 Bridge 能力中声明。",
  template_runner_unavailable: "站点配置的隔离预览可执行文件不可用。",
  template_runner_executable_present: "已找到可执行的隔离预览程序。实际渲染由预览阶段验证。",
  theme_worker_unavailable: "无法验证配置的主题 Worker。",
  theme_worker_configuration_missing: "主题 Worker 的本地密钥引用、套接字或 mTLS 配置无效。",
  theme_worker_socket_unavailable: "无法连接主题 Worker 的 Unix 套接字。",
  theme_worker_socket_reachable: "本地套接字可连接，部署时仍会验证已签名操作。",
  theme_worker_theme_scope_ambiguous: "当前策略配置了多个主题，无法确认此 Worker 的主题范围。",
  theme_worker_installation_changed: "Worker 绑定的安装身份与 WordPress 连接不同。",
  theme_worker_identity_changed: "Worker 身份、主题、策略版本或合同不匹配。",
  theme_worker_generation_conflict: "已配置的 Worker 当前版本不一致。",
  theme_worker_identity_verified: "各 Worker 已通过 mTLS 签名身份检查，当前版本一致。",
  theme_worker_generation_unconfirmed: "无法确认可用于镜像核验的 Worker 当前版本。",
  theme_mirror_unavailable: "无法读取并校验隔离主题镜像。",
  theme_mirror_version_missing: "隔离镜像缺少 Worker 对应的版本或内容校验失败。",
  theme_mirror_version_verified: "隔离镜像中的版本已通过内容校验。",
  storage_unavailable: "当前运行数据目录不可读。",
  storage_readable: "当前运行数据目录可读取。生产写入空间和系统权限由部署验收确认。",
  backup_evidence_missing: "尚未登记隔离备份恢复演练。",
  backup_evidence_unreadable: "恢复证据文件无法读取或文件权限不符合要求。",
  backup_evidence_invalid: "恢复证据格式无效或缺少必需的验收项。",
  backup_evidence_scope_changed: "恢复证据对应的站点或安装身份与当前连接不同。",
  backup_evidence_expired: "恢复证据对应的备份已超过 7 天。",
  backup_rehearsal_recorded: "已登记当前站点的隔离恢复演练。",
};

const remediation: Record<string, string> = {
  verify_postgres_service: "检查 PostgreSQL 服务和连接配置。",
  verify_migration_ledger: "核对应用版本与数据库升级记录，先在隔离库验证恢复。",
  review_site_policy: "核对当前站点及工作区中的内容和发布策略。",
  rebind_policy_owner: "由站点当前所有者重新保存策略授权。",
  verify_model_binding: "在原模型设置中检查角色绑定、凭据和所需能力。",
  verify_model_health: "查看原模型池健康状态和备用候选。",
  bind_independent_models: "为写作、审核、修复和终审绑定符合策略的独立候选。",
  verify_bridge_connection: "在 WordPress 连接中重新核对安装身份与凭据。",
  verify_bridge_scope: "核对 Bridge 本站允许的动作和已启用合同。",
  complete_wrt30_pilot: "按 WRT-30 试点流程核验授权范围和签名证据。",
  verify_seo_adapter: "核对 Bridge SEO 适配器和实际渲染，重新验证后保存发布策略。",
  review_search_sync: "在同步页查看归档覆盖范围和重试原因。",
  verify_template_policy: "在模板来源中核对站点策略和启用的适配器。",
  configure_template_runner: "配置并独立验证隔离预览程序。",
  verify_theme_worker: "核对 Worker 服务、可信证书、站点范围和当前版本。",
  restore_theme_mirror: "从受信任的备份恢复匹配版本的隔离镜像。",
  verify_storage_mounts: "检查运行数据挂载、权限和可用容量。",
  rehearse_isolated_restore: "在隔离环境恢复最新备份，完成验证后登记证据。",
};

export function SEOLaunchReadiness({ path, revision }: { path: string; revision: number }) {
  const [refresh, setRefresh] = useState(0);
  const result = useSEORequest<Readiness>(path, revision + refresh);
  const view = result?.value;
  const pending = view?.checks.filter((item) => item.status === "blocked").length ?? 0;
  return (
    <section className="space-y-3 rounded-md border p-4" aria-labelledby="seo-launch-readiness">
      <div className="flex flex-wrap items-center gap-3">
        <h3 id="seo-launch-readiness" className="font-medium">单站上线就绪检查</h3>
        {view && <Badge variant={pending ? "destructive" : "outline"}>{pending ? `${pending} 项未就绪` : "必要配置已核验"}</Badge>}
        <Button variant="outline" size="sm" onClick={() => setRefresh((count) => count + 1)}>重新检查</Button>
        {view && <time className="text-xs text-muted-foreground" dateTime={view.checked_at}>
          {new Date(view.checked_at).toLocaleString("zh-CN")}
        </time>}
      </div>
      {!view && <Notice error={Boolean(result?.error)}>{result?.error ? "暂时无法检查当前站点状态。" : "正在检查当前站点…"}</Notice>}
      {view && <ul className="divide-y">
        {view.checks.map((item) => <li key={item.key} className="space-y-1 py-2">
          <div className="flex flex-wrap items-center gap-2 text-sm">
            <span className="font-medium">{labels[item.key] ?? item.key}</span>
            <Badge variant={item.status === "blocked" ? "destructive" : "outline"}>{statuses[item.status]}</Badge>
            <span className="text-muted-foreground">{reasons[item.reason] ?? "请在相关页面查看当前状态。"}</span>
          </div>
          {item.remediation && <p className="text-sm">{remediation[item.remediation]}</p>}
          <details className="text-xs text-muted-foreground">
            <summary className="cursor-pointer">影响范围与技术信息</summary>
            <p className="break-all">{item.affects.map((key) => affects[key] ?? key).join("、")}</p>
            {[item.version, item.identity, ...(item.capabilities ?? [])].filter(Boolean).length > 0 &&
              <p className="break-all">{[item.version, item.identity, ...(item.capabilities ?? [])].filter(Boolean).join(" · ")}</p>}
            {item.observed_at && <p>最近验证 <time dateTime={item.observed_at}>{new Date(item.observed_at).toLocaleString("zh-CN")}</time></p>}
            {item.window_days && <p>已核对统计日期 {item.window_start} 至 {item.window_end}（{item.window_days} 天）</p>}
            {item.next_at && <p>{item.key === "pilot" || item.key === "backup" ? "有效期至" : "下次计划"}
              {" "}<time dateTime={item.next_at}>{new Date(item.next_at).toLocaleString("zh-CN")}</time></p>}
          </details>
        </li>)}
      </ul>}
    </section>
  );
}
