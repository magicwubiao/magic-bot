import { t as tr, toggleLang, useLang } from "../i18n";
import { useEffect, useMemo, useRef, useState } from "react";
import type { ComponentType, KeyboardEvent as ReactKeyboardEvent } from "react";
import { CornerDownLeft, Languages, LogOut, MessageSquarePlus, Moon, Search, Sun } from "lucide-react";
import { GROUP_LABELS, GROUP_ORDER, NAV } from "../nav";
import type { NavGroup } from "../nav";

interface PaletteProps {
  open: boolean;
  onClose: () => void;
  onNavigate: (view: string) => void;
  onNewChat: () => void;
  onToggleTheme: () => void;
  onLogout: () => void;
  isAdmin: boolean;
  theme: "dark" | "light";
}

interface Command {
  id: string;
  label: string;
  group: string;
  icon: ComponentType<{ size?: number | string }>;
  keywords?: string;
  hint?: string;
  run: () => void;
}

export function CommandPalette({
  open,
  onClose,
  onNavigate,
  onNewChat,
  onToggleTheme,
  onLogout,
  isAdmin,
  theme,
}: PaletteProps) {
  const lang = useLang();
  const [query, setQuery] = useState("");
  const [activeIdx, setActiveIdx] = useState(0);
  const inputRef = useRef<HTMLInputElement | null>(null);
  const listRef = useRef<HTMLDivElement | null>(null);

  const commands = useMemo<Command[]>(() => {
    const navCommands: Command[] = NAV.filter((n) => !n.adminOnly || isAdmin).map((n) => ({
      id: "nav:" + n.id,
      label: tr(n.label),
      group: tr(GROUP_LABELS[n.group as NavGroup] || "页面"),
      icon: n.icon,
      keywords: n.id,
      run: () => onNavigate(n.id),
    }));
    const actions: Command[] = [
      {
        id: "action:new-chat",
        label: tr("新对话"),
        group: tr("操作"),
        icon: MessageSquarePlus,
        keywords: "new chat 新建 聊天",
        hint: tr("清空当前对话并开始新会话"),
        run: onNewChat,
      },
      {
        id: "action:theme",
        label: theme === "dark" ? tr("切换到浅色主题") : tr("切换到深色主题"),
        group: tr("操作"),
        icon: theme === "dark" ? Sun : Moon,
        keywords: "theme dark light 主题 明暗",
        run: onToggleTheme,
      },
      {
        id: "action:lang",
        label: tr("切换语言（中文 / English）"),
        group: tr("操作"),
        icon: Languages,
        keywords: "language lang english chinese 语言 英文 中文",
        run: () => {
          toggleLang();
        },
      },
      {
        id: "action:logout",
        label: tr("退出登录"),
        group: tr("操作"),
        icon: LogOut,
        keywords: "logout sign out 退出",
        run: onLogout,
      },
    ];
    return [...actions, ...navCommands];
  }, [isAdmin, theme, lang, onNavigate, onNewChat, onToggleTheme, onLogout]);

  const filtered = useMemo(() => {
    const q = query.trim().toLowerCase();
    if (!q) return commands;
    const tokens = q.split(/\s+/);
    return commands.filter((c) => {
      const hay = (c.label + " " + c.group + " " + (c.keywords || "")).toLowerCase();
      return tokens.every((t) => hay.includes(t));
    });
  }, [commands, query]);

  const grouped = useMemo(() => {
    const order: string[] = [];
    const map = new Map<string, Command[]>();
    for (const c of filtered) {
      if (!map.has(c.group)) {
        map.set(c.group, []);
        order.push(c.group);
      }
      map.get(c.group)!.push(c);
    }
    return order.map((g) => ({ group: g, items: map.get(g)! }));
  }, [filtered]);

  const flat = useMemo(() => grouped.flatMap((g) => g.items), [grouped]);

  useEffect(() => {
    if (!open) return;
    setQuery("");
    setActiveIdx(0);
    const t = window.setTimeout(() => inputRef.current?.focus(), 0);
    return () => window.clearTimeout(t);
  }, [open]);

  useEffect(() => {
    if (!open) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") onClose();
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [open, onClose]);

  useEffect(() => {
    setActiveIdx(0);
  }, [query]);

  useEffect(() => {
    if (!open) return;
    const el = listRef.current?.querySelector<HTMLElement>(".palette-item.active");
    el?.scrollIntoView({ block: "nearest" });
  }, [activeIdx, open]);

  if (!open) return null;

  function runCommand(cmd: Command | undefined) {
    if (!cmd) return;
    onClose();
    // Let the palette unmount before triggering navigation/actions.
    window.setTimeout(() => cmd.run(), 0);
  }

  function onKeyDown(e: ReactKeyboardEvent<HTMLInputElement>) {
    if (e.key === "Escape") {
      e.preventDefault();
      onClose();
    } else if (e.key === "ArrowDown") {
      e.preventDefault();
      setActiveIdx((i) => (flat.length ? (i + 1) % flat.length : 0));
    } else if (e.key === "ArrowUp") {
      e.preventDefault();
      setActiveIdx((i) => (flat.length ? (i - 1 + flat.length) % flat.length : 0));
    } else if (e.key === "Enter") {
      e.preventDefault();
      runCommand(flat[activeIdx]);
    }
  }

  let running = -1;

  return (
    <div
      className="palette-backdrop"
      onMouseDown={(e) => {
        if (e.target === e.currentTarget) onClose();
      }}
    >
      <div className="palette" role="dialog" aria-modal="true" aria-label={tr("命令面板")}>
        <div className="palette-input-wrap">
          <Search size={16} aria-hidden="true" />
          <input
            ref={inputRef}
            className="palette-input"
            placeholder={tr("搜索页面或操作…")}
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            onKeyDown={onKeyDown}
            aria-label={tr("搜索页面或操作")}
          />
          <kbd className="palette-kbd">Esc</kbd>
        </div>
        <div className="palette-list" ref={listRef}>
          {flat.length === 0 ? (
            <div className="palette-empty">{tr("没有匹配的结果")}</div>
          ) : (
            grouped.map((g) => (
              <div key={g.group}>
                <div className="palette-group">{g.group}</div>
                {g.items.map((c) => {
                  running++;
                  const idx = running;
                  const Icon = c.icon;
                  return (
                    <button
                      key={c.id}
                      type="button"
                      className={"palette-item" + (idx === activeIdx ? " active" : "")}
                      onMouseMove={() => setActiveIdx(idx)}
                      onClick={() => runCommand(c)}
                    >
                      <span className="palette-ico">
                        <Icon size={15} />
                      </span>
                      <span>{c.label}</span>
                      {c.hint ? <span className="palette-hint">{c.hint}</span> : null}
                      {idx === activeIdx ? (
                        <span className="palette-enter">
                          <CornerDownLeft size={12} aria-hidden="true" />
                        </span>
                      ) : null}
                    </button>
                  );
                })}
              </div>
            ))
          )}
        </div>
        <div className="palette-foot">
          <span>
            <kbd>↑</kbd>
            <kbd>↓</kbd> {tr("选择")}</span>
          <span>
            <kbd>Enter</kbd> {tr("执行")}</span>
          <span>
            <kbd>Esc</kbd> {tr("关闭")}</span>
        </div>
      </div>
    </div>
  );
}
