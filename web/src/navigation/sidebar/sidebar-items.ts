import {
  Activity,
  Ban,
  BellRing,
  Bot,
  Brain,
  Bug,
  ClipboardList,
  FolderOpen,
  FolderSync,
  LayoutDashboard,
  type LucideIcon,
  MessageSquare,
  Network,
  Plug,
  Radio,
  ScrollText,
  Send,
  Settings2,
  ShieldAlert,
  Sparkles,
  Target,
  Terminal,
  Wrench,
} from "lucide-react";

import { t } from "@/i18n";

export type NavBadge = "new" | "soon";

export interface NavSubItem {
  id: string;
  title: string;
  url: string;
  icon?: LucideIcon;
  badge?: NavBadge;
  disabled?: boolean;
  newTab?: boolean;
}

interface NavItemBase {
  id: string;
  title: string;
  icon?: LucideIcon;
  badge?: NavBadge;
  disabled?: boolean;
  newTab?: boolean;
}

export interface NavMainLinkItem extends NavItemBase {
  url: string;
  subItems?: never;
}

export interface NavMainParentItem extends NavItemBase {
  subItems: NavSubItem[];
}

export type NavMainItem = NavMainLinkItem | NavMainParentItem;

export interface NavGroup {
  id: number;
  label?: string;
  items: NavMainItem[];
}

export const sidebarItems: NavGroup[] = [
  {
    id: 1,
    label: t("Functions"),
    items: [
      { id: "dashboard", title: t("SEO Overview"), url: "/dashboard", icon: LayoutDashboard },
      { id: "chat", title: t("SEO Goals"), url: "/chat", icon: MessageSquare },
      { id: "tasks", title: t("SEO Tasks"), url: "/function/tasks", icon: Target },
      { id: "findings", title: t("SEO Findings"), url: "/function/findings", icon: Bug },
      { id: "traffic", title: t("Search Performance"), url: "/function/traffic", icon: Activity },
      { id: "commands", title: t("SEO Tool Calls"), url: "/function/commands", icon: Terminal },
      { id: "llm-records", title: t("SEO Model Usage"), url: "/function/llm-records", icon: Radio },
      { id: "assets", title: t("SEO Sites and Pages"), url: "/function/assets", icon: Network },
      { id: "sync", title: t("SEO Data Sync"), url: "/function/sync", icon: FolderSync },
      { id: "workspace", title: t("SEO Workspace"), url: "/function/workspace", icon: FolderOpen },
    ],
  },
  {
    id: 2,
    label: t("System"),
    items: [
      { id: "llm", title: t("LLM"), url: "/system/llm", icon: Brain },
      { id: "agents", title: t("SEO Agents"), url: "/system/agents", icon: Bot },
      { id: "mcp", title: t("MCP"), url: "/system/mcp", icon: Plug },
      { id: "skills", title: t("SEO Skills"), url: "/system/skills", icon: Sparkles },
      { id: "tools", title: t("SEO Tools"), url: "/system/tools", icon: Wrench },
      { id: "notify", title: t("Notifications"), url: "/system/notify", icon: BellRing },
      { id: "chat-bridge", title: t("Chat bot"), url: "/system/chat-bridge", icon: Send },
      { id: "intercept", title: t("SEO Execution Policy"), url: "/system/intercept", icon: ShieldAlert },
      { id: "asset-intercept", title: t("Site Capabilities"), url: "/system/intercept/assets", icon: Ban },
      { id: "approvals", title: t("SEO Approvals"), url: "/system/intercept/approvals", icon: ClipboardList },
      { id: "logs", title: t("Logs"), url: "/system/logs", icon: ScrollText },
      { id: "settings", title: t("System Settings"), url: "/system/settings", icon: Settings2 },
    ],
  },
];
