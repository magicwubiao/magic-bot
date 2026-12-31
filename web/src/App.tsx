import { t as tr, useLang } from "./i18n";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { api } from "./api";
import type { BotInfo, Me } from "./types";
import { AppContext, type AppContextValue } from "./context";
import { TITLES } from "./nav";
import { Layout } from "./components/Layout";
import { DialogHost } from "./components/Dialog";
import { Toasts, type ToastItem } from "./components/Toasts";
import { AuthPage } from "./pages/AuthPage";
import { OverviewPage } from "./pages/OverviewPage";
import { ChatPage, resetChatCache } from "./pages/ChatPage";
import { GroupPage } from "./pages/GroupPage";
import { BotsPage } from "./pages/BotsPage";
import { KBPage } from "./pages/KBPage";
import { SkillsPage } from "./pages/SkillsPage";
import { RoutinesPage } from "./pages/RoutinesPage";
import { RemindersPage } from "./pages/RemindersPage";
import { ApprovalsPage } from "./pages/ApprovalsPage";
import { MediaPage } from "./pages/MediaPage";
import { ConnectorsPage } from "./pages/ConnectorsPage";
import { ChannelsPage } from "./pages/ChannelsPage";
import { TemplatesPage } from "./pages/TemplatesPage";
import { WorkspacePage } from "./pages/WorkspacePage";
import { SecurityPage } from "./pages/SecurityPage";
import { KeysPage } from "./pages/KeysPage";
import { UsagePage } from "./pages/UsagePage";
import { TeamPage } from "./pages/TeamPage";
import { AdminPage } from "./pages/AdminPage";

function viewFromHash(isAdmin: boolean): string {
  const raw = (window.location.hash || "").replace(/^#\/?/, "");
  const base = raw.split("?")[0];
  if (base === "accept-invite") return "team";
  let v = TITLES[base] ? base : "overview";
  if (v === "admin" && !isAdmin) v = "overview";
  return v;
}

export function App() {
  // Re-render the whole console tree whenever the interface language changes.
  useLang();
  const [me, setMe] = useState<Me | null>(null);
  const [view, setView] = useState<string>("overview");
  const [bots, setBots] = useState<BotInfo[]>([]);
  const [toasts, setToasts] = useState<ToastItem[]>([]);

  const botsRef = useRef<BotInfo[]>([]);
  const loadedRef = useRef(false);
  const authReadyRef = useRef(false);
  const toastIdRef = useRef(1);
  const toastTimers = useRef<Map<number, number>>(new Map());
  const unauthorizedAtRef = useRef(0);

  const dismissToast = useCallback((id: number) => {
    const timer = toastTimers.current.get(id);
    if (timer) {
      window.clearTimeout(timer);
      toastTimers.current.delete(id);
    }
    setToasts((prev) => prev.filter((t) => t.id !== id));
  }, []);

  const toast = useCallback(
    (msg: string, isErr = false) => {
      const id = toastIdRef.current++;
      setToasts((prev) => [...prev.slice(-3), { id, msg, kind: isErr ? "err" : "ok" }]);
      const timer = window.setTimeout(
        () => {
          toastTimers.current.delete(id);
          setToasts((prev) => prev.filter((t) => t.id !== id));
        },
        isErr ? 5200 : 3200,
      );
      toastTimers.current.set(id, timer);
    },
    [],
  );

  useEffect(() => {
    const timers = toastTimers.current;
    return () => {
      timers.forEach((t) => window.clearTimeout(t));
      timers.clear();
    };
  }, []);

  const refreshMe = useCallback(async () => {
    try {
      const data = await api<Me>("/api/auth/me");
      setMe(data);
    } catch {
      setMe({ authenticated: false, has_users: false });
    }
  }, []);

  const loadBots = useCallback(async (force = false): Promise<BotInfo[]> => {
    if (loadedRef.current && !force) return botsRef.current;
    try {
      const data = await api<{ bots?: BotInfo[] }>("/api/bots");
      botsRef.current = data.bots || [];
      loadedRef.current = true;
      setBots(botsRef.current);
    } catch {
      /* keep previous list */
    }
    return botsRef.current;
  }, []);

  const navigate = useCallback((next: string) => {
    if (!TITLES[next]) return;
    if (window.location.hash !== "#" + next) {
      window.location.hash = next;
    }
    setView(next);
  }, []);

  const logout = useCallback(async () => {
    try {
      await api("/api/auth/logout", { method: "POST", body: {} });
    } catch {
      /* ignore */
    }
    loadedRef.current = false;
    botsRef.current = [];
    setBots([]);
    resetChatCache();
    setMe((prev) => ({
      authenticated: false,
      has_users: true,
      open_registration: prev ? prev.open_registration : false,
      version: prev ? prev.version : undefined,
    }));
  }, []);

  useEffect(() => {
    void refreshMe();
  }, [refreshMe]);

  // Expired session: drop back to the login screen instead of leaving every
  // page stuck on "未授权" errors. Debounced so parallel 401s toast once.
  useEffect(() => {
    const onUnauthorized = () => {
      const now = Date.now();
      if (now - unauthorizedAtRef.current < 1500) return;
      unauthorizedAtRef.current = now;
      loadedRef.current = false;
      botsRef.current = [];
      setBots([]);
      resetChatCache();
      setMe((prev) => ({
        authenticated: false,
        has_users: prev ? prev.has_users : true,
        open_registration: prev ? prev.open_registration : false,
        version: prev ? prev.version : undefined,
      }));
      toast(tr("登录已过期，请重新登录"), true);
    };
    window.addEventListener("mb:unauthorized", onUnauthorized);
    return () => window.removeEventListener("mb:unauthorized", onUnauthorized);
  }, [toast]);

  // Drop cached chat messages whenever the signed-in account changes (logout,
  // expiry, or switching accounts without a full page reload).
  const lastUserKey = useRef<string>("");
  useEffect(() => {
    const key = me?.authenticated && me.user ? String(me.user.id ?? me.user.email ?? "") : "";
    if (lastUserKey.current && lastUserKey.current !== key) {
      resetChatCache();
    }
    lastUserKey.current = key;
  }, [me]);

  useEffect(() => {
    const onHash = () => {
      const admin = me?.user?.role === "admin";
      setView(viewFromHash(admin));
    };
    window.addEventListener("hashchange", onHash);
    return () => window.removeEventListener("hashchange", onHash);
  }, [me]);

  useEffect(() => {
    if (me?.authenticated) {
      if (!authReadyRef.current) {
        authReadyRef.current = true;
        const v = viewFromHash(me.user?.role === "admin");
        setView(v);
        if (window.location.hash !== "#" + v) {
          try {
            window.history.replaceState(null, "", "#" + v);
          } catch {
            window.location.hash = v;
          }
        }
      }
      void loadBots();
    } else if (me) {
      authReadyRef.current = false;
    }
  }, [me, loadBots]);

  const user = me?.user || null;
  const isAdmin = !!user && user.role === "admin";

  const ctxValue = useMemo<AppContextValue | null>(() => {
    if (!me) return null;
    return { me, user, isAdmin, toast, navigate, bots, loadBots, refreshMe, logout };
  }, [me, user, isAdmin, toast, navigate, bots, loadBots, refreshMe, logout]);

  if (!me || !ctxValue) {
    return <div className="splash">{tr("加载中…")}</div>;
  }

  if (!me.authenticated) {
    return (
      <>
        <AuthPage me={me} onAuthenticated={refreshMe} />
        <DialogHost />
        <Toasts items={toasts} onDismiss={dismissToast} />
      </>
    );
  }

  let page;
  switch (view) {
    case "chat":
      page = <ChatPage />;
      break;
    case "group":
      page = <GroupPage />;
      break;
    case "bots":
      page = <BotsPage />;
      break;
    case "kb":
      page = <KBPage />;
      break;
    case "skills":
      page = <SkillsPage />;
      break;
    case "routines":
      page = <RoutinesPage />;
      break;
    case "reminders":
      page = <RemindersPage />;
      break;
    case "approvals":
      page = <ApprovalsPage />;
      break;
    case "media":
      page = <MediaPage />;
      break;
    case "connectors":
      page = <ConnectorsPage />;
      break;
    case "channels":
      page = <ChannelsPage />;
      break;
    case "templates":
      page = <TemplatesPage />;
      break;
    case "workspace":
      page = <WorkspacePage />;
      break;
    case "security":
      page = <SecurityPage />;
      break;
    case "keys":
      page = <KeysPage />;
      break;
    case "usage":
      page = <UsagePage />;
      break;
    case "team":
      page = <TeamPage />;
      break;
    case "admin":
      page = isAdmin ? <AdminPage /> : <OverviewPage />;
      break;
    default:
      page = <OverviewPage />;
  }

  return (
    <AppContext.Provider value={ctxValue}>
      <Layout view={view === "admin" && !isAdmin ? "overview" : view}>{page}</Layout>
      <DialogHost />
      <Toasts items={toasts} onDismiss={dismissToast} />
    </AppContext.Provider>
  );
}
