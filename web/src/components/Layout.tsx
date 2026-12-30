import { getLang, t as tr, toggleLang, useLang } from "../i18n";
import { useEffect, useState } from "react";
import type { ReactNode } from "react";
import {
  Languages,
  LogOut,
  Menu,
  Moon,
  PanelLeftClose,
  PanelLeftOpen,
  Plus,
  Search,
  Sun,
} from "lucide-react";
import { GROUP_LABELS, GROUP_ORDER, NAV, titleFor } from "../nav";
import { useApp } from "../context";
import { LogoMark } from "./Logo";
import { NotificationBell } from "./NotificationBell";
import { CommandPalette } from "./CommandPalette";
import { beginNewChat } from "../pages/ChatPage";

interface LayoutProps {
  view: string;
  children: ReactNode;
}

type Theme = "dark" | "light";

function readTheme(): Theme {
  try {
    return localStorage.getItem("mb-theme") === "light" ? "light" : "dark";
  } catch {
    return "dark";
  }
}

function readCollapsed(): boolean {
  try {
    return localStorage.getItem("mb-side") === "1";
  } catch {
    return false;
  }
}

function useIsMobile(): boolean {
  const [mobile, setMobile] = useState<boolean>(() =>
    typeof window !== "undefined" ? window.matchMedia("(max-width: 960px)").matches : false,
  );
  useEffect(() => {
    const mq = window.matchMedia("(max-width: 960px)");
    const onChange = () => setMobile(mq.matches);
    mq.addEventListener("change", onChange);
    return () => mq.removeEventListener("change", onChange);
  }, []);
  return mobile;
}

export function Layout({ view, children }: LayoutProps) {
  const { me, user, isAdmin, navigate, logout } = useApp();
  const lang = useLang();
  const [collapsed, setCollapsed] = useState(readCollapsed);
  const [mobileOpen, setMobileOpen] = useState(false);
  const [theme, setTheme] = useState<Theme>(readTheme);
  const [paletteOpen, setPaletteOpen] = useState(false);
  const isMobile = useIsMobile();

  useEffect(() => {
    document.documentElement.dataset.theme = theme;
    try {
      localStorage.setItem("mb-theme", theme);
    } catch {
      /* storage may be unavailable */
    }
  }, [theme]);

  useEffect(() => {
    try {
      localStorage.setItem("mb-side", collapsed ? "1" : "0");
    } catch {
      /* ignore */
    }
  }, [collapsed]);

  useEffect(() => {
    setMobileOpen(false);
  }, [view]);

  useEffect(() => {
    document.title = `${tr(titleFor(view))} · Magic Bot`;
  }, [view, lang]);

  // Global Ctrl/Cmd+K opens the command palette.
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if ((e.ctrlKey || e.metaKey) && !e.altKey && e.key.toLowerCase() === "k") {
        e.preventDefault();
        setPaletteOpen((v) => !v);
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, []);

  // Esc closes the mobile drawer.
  useEffect(() => {
    if (!mobileOpen || !isMobile) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") setMobileOpen(false);
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [mobileOpen, isMobile]);

  // "New chat" may be triggered from any view: reset the shared cache first so
  // a freshly mounted ChatPage starts clean, then notify a mounted ChatPage.
  function startNewChat() {
    beginNewChat();
    navigate("chat");
    setMobileOpen(false);
    window.dispatchEvent(new Event("mb:new-chat"));
  }

  const items = NAV.filter((n) => !n.adminOnly || isAdmin);
  const groups = GROUP_ORDER.map((g) => ({
    id: g,
    label: tr(GROUP_LABELS[g]),
    items: items.filter((n) => n.group === g),
  })).filter((g) => g.items.length > 0);

  const sidebarClass =
    "sidebar" + (isMobile ? (mobileOpen ? " mobile-open" : "") : collapsed ? " collapsed" : "");
  const showTopToggle = isMobile || collapsed;
  const displayName = user?.name || user?.email || (me.source === "static" ? tr("静态密钥会话") : tr("匿名会话"));
  const initial = (user?.name || user?.email || "M").slice(0, 1);

  return (
    <div className="layout">
      <aside className={sidebarClass} aria-label={tr("主导航")}>
        <div className="side-head">
          <div className="brand">
            <span className="brand-mark">
              <LogoMark />
            </span>
            <span>Magic Bot</span>
          </div>
          {!isMobile ? (
            <button
              type="button"
              className="icon-btn"
              title={tr("收起侧边栏")}
              aria-label={tr("收起侧边栏")}
              onClick={() => setCollapsed(true)}
            >
              <PanelLeftClose size={16} />
            </button>
          ) : null}
        </div>

        <button type="button" className="side-new" onClick={startNewChat}>
          <Plus size={16} />
          {tr("新对话")}</button>

        <nav className="nav">
          {groups.map((g) => (
            <div key={g.id}>
              <div className="side-group">{g.label}</div>
              {g.items.map((n) => {
                const Icon = n.icon;
                const active = view === n.id;
                return (
                  <button
                    key={n.id}
                    type="button"
                    className={"nav-item" + (active ? " active" : "")}
                    aria-current={active ? "page" : undefined}
                    onClick={() => {
                      navigate(n.id);
                      setMobileOpen(false);
                    }}
                  >
                    <span className="nav-ico">
                      <Icon size={16} />
                    </span>
                    {tr(n.label)}
                  </button>
                );
              })}
            </div>
          ))}
        </nav>

        <div className="side-foot">
          <div className="side-user-card">
            <span className="avatar">{initial}</span>
            <div className="side-user-meta">
              <div className="side-user-name">{displayName}</div>
              <div className="side-user-mail">{user?.email || `role: ${user?.role || "guest"}`}</div>
            </div>
            <button
              type="button"
              className="icon-btn"
              title={tr("退出登录")}
              aria-label={tr("退出登录")}
              onClick={() => void logout()}
            >
              <LogOut size={15} />
            </button>
          </div>
          <div className="side-version">Magic Bot {me.version ? `v${me.version}` : ""}</div>
        </div>
      </aside>

      {isMobile && mobileOpen ? (
        <div className="side-backdrop" onClick={() => setMobileOpen(false)} />
      ) : null}

      <main className="main">
        <header className="topbar">
          <div className="topbar-left">
            {showTopToggle ? (
              <button
                type="button"
                className="icon-btn"
                title={isMobile ? tr("打开导航") : tr("展开侧边栏")}
                aria-label={isMobile ? tr("打开导航") : tr("展开侧边栏")}
                onClick={() => {
                  if (isMobile) {
                    setMobileOpen((v) => !v);
                  } else {
                    setCollapsed(false);
                  }
                }}
              >
                {isMobile ? <Menu size={17} /> : <PanelLeftOpen size={16} />}
              </button>
            ) : null}
            <h1>{tr(titleFor(view))}</h1>
          </div>
          <div className="topbar-right">
            <button
              type="button"
              className="topbar-search"
              title={tr("搜索页面或操作（Ctrl+K）")}
              aria-label={tr("搜索页面或操作")}
              onClick={() => setPaletteOpen(true)}
            >
              <Search size={14} aria-hidden="true" />
              <span>{tr("搜索…")}</span>
              <kbd>Ctrl K</kbd>
            </button>
            <button
              type="button"
              className="icon-btn lang-btn"
              title={getLang() === "zh" ? "Switch to English" : "切换到中文"}
              aria-label={getLang() === "zh" ? "Switch to English" : "切换到中文"}
              onClick={() => toggleLang()}
            >
              <Languages size={16} />
            </button>
            <NotificationBell />
            <button
              type="button"
              className="icon-btn"
              title={theme === "dark" ? tr("切换到浅色") : tr("切换到深色")}
              aria-label={tr("切换主题")}
              onClick={() => setTheme(theme === "dark" ? "light" : "dark")}
            >
              {theme === "dark" ? <Sun size={16} /> : <Moon size={16} />}
            </button>
            <div className="who">
              {user?.name ? `${user.name} · ` : ""}
              <span className={"badge" + (user?.role === "admin" ? " accent" : "")}>
                {user?.role || "guest"}
              </span>
            </div>
          </div>
        </header>
        <section className={"view" + (view === "chat" ? " view-chat" : "")}>
          {view === "chat" ? children : <div className="view-inner">{children}</div>}
        </section>
      </main>

      <CommandPalette
        open={paletteOpen}
        onClose={() => setPaletteOpen(false)}
        onNavigate={navigate}
        onNewChat={startNewChat}
        onToggleTheme={() => setTheme((t) => (t === "dark" ? "light" : "dark"))}
        onLogout={() => void logout()}
        isAdmin={isAdmin}
        theme={theme}
      />
    </div>
  );
}
