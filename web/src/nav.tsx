import type { ComponentType } from "react";
import {
  Activity,
  Bell,
  Bot,
  BookOpen,
  Clock,
  FolderOpen,
  KeyRound,
  LayoutDashboard,
  LayoutTemplate,
  MessageSquare,
  Music,
  Radio,
  Plug,
  Settings,
  ShieldAlert,
  ShieldCheck,
  Sparkles,
  Users,
  UsersRound,
} from "lucide-react";

export type NavGroup = "workspace" | "assistant" | "platform" | "system";

export interface NavItem {
  id: string;
  label: string;
  icon: ComponentType<{ size?: number | string }>;
  group: NavGroup;
  adminOnly?: boolean;
}

export const GROUP_LABELS: Record<NavGroup, string> = {
  workspace: "工作台",
  assistant: "智能",
  platform: "平台",
  system: "系统",
};

export const GROUP_ORDER: NavGroup[] = ["workspace", "assistant", "platform", "system"];

export const NAV: NavItem[] = [
  { id: "overview", label: "概览", icon: LayoutDashboard, group: "workspace" },
  { id: "workspace", label: "工作区", icon: FolderOpen, group: "workspace" },
  { id: "chat", label: "对话", icon: MessageSquare, group: "workspace" },
  { id: "group", label: "群聊", icon: Users, group: "workspace" },
  { id: "bots", label: "机器人", icon: Bot, group: "workspace" },
  { id: "kb", label: "知识库", icon: BookOpen, group: "assistant" },
  { id: "skills", label: "技能", icon: Sparkles, group: "assistant" },
  { id: "routines", label: "例行任务", icon: Clock, group: "assistant" },
  { id: "reminders", label: "提醒", icon: Bell, group: "assistant" },
  { id: "media", label: "媒体", icon: Music, group: "assistant" },
  { id: "approvals", label: "人工审批", icon: ShieldAlert, group: "platform" },
  { id: "channels", label: "消息渠道", icon: Radio, group: "platform" },
  { id: "connectors", label: "连接器", icon: Plug, group: "platform" },
  { id: "templates", label: "模板市场", icon: LayoutTemplate, group: "platform" },
  { id: "keys", label: "API Keys", icon: KeyRound, group: "platform" },
  { id: "usage", label: "用量与计费", icon: Activity, group: "platform" },
  { id: "team", label: "团队与套餐", icon: UsersRound, group: "platform" },
  { id: "security", label: "账号安全", icon: ShieldCheck, group: "system" },
  { id: "admin", label: "系统管理", icon: Settings, group: "system", adminOnly: true },
];

export const TITLES: Record<string, string> = Object.fromEntries(NAV.map((n) => [n.id, n.label]));

export function titleFor(view: string): string {
  if (view === "media") return "媒体与语音";
  return TITLES[view] || view;
}
