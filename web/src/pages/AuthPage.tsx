import { useEffect, useState } from "react";
import type { FormEvent } from "react";
import { ArrowRight } from "lucide-react";
import { api, errMsg } from "../api";
import type { AuthProviders, Me } from "../types";
import { LogoMark } from "../components/Logo";

interface AuthPageProps {
  me: Me;
  onAuthenticated: () => Promise<void>;
}

type Mode = "login" | "register" | "forgot" | "reset" | "verify";

function hashFlow(): { mode: Mode; token: string } | null {
  const hash = (window.location.hash || "").replace(/^#\/?/, "");
  const [base, query] = hash.split("?");
  if (base !== "reset-password" && base !== "verify-email") return null;
  const token = new URLSearchParams(query || "").get("token") || "";
  if (!token) return null;
  return { mode: base === "reset-password" ? "reset" : "verify", token };
}

export function AuthPage({ me, onAuthenticated }: AuthPageProps) {
  const first = !me.has_users;
  const flow = hashFlow();
  const [mode, setMode] = useState<Mode>(flow ? flow.mode : first ? "register" : "login");
  const [token, setToken] = useState(flow ? flow.token : "");
  const [email, setEmail] = useState("");
  const [password, setPassword] = useState("");
  const [confirm, setConfirm] = useState("");
  const [name, setName] = useState("");
  const [totp, setTotp] = useState("");
  const [needTotp, setNeedTotp] = useState(false);
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");
  const [busy, setBusy] = useState(false);
  const [verifyState, setVerifyState] = useState<"pending" | "ok" | "fail">("pending");
  const [verifyMsg, setVerifyMsg] = useState("");
  const [providers, setProviders] = useState<AuthProviders | null>(null);

  useEffect(() => {
    let alive = true;
    api<AuthProviders>("/api/auth/providers")
      .then((data) => {
        if (alive) setProviders(data);
      })
      .catch(() => {
        if (alive) setProviders(null);
      });
    return () => {
      alive = false;
    };
  }, []);

  useEffect(() => {
    if (flow && !first) return;
    setMode(first ? "register" : "login");
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [first]);

  // Verify email link: consume token once on mount.
  useEffect(() => {
    if (mode !== "verify" || !token) return;
    let alive = true;
    api("/api/auth/verify-email", { method: "POST", body: { token } })
      .then(() => {
        if (!alive) return;
        setVerifyState("ok");
      })
      .catch((e) => {
        if (!alive) return;
        setVerifyState("fail");
        setVerifyMsg(errMsg(e));
      });
    return () => {
      alive = false;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  function backToLogin(msg = "") {
    setMode("login");
    setError("");
    setNotice(msg);
    setPassword("");
    setConfirm("");
    setToken("");
    try {
      window.history.replaceState(null, "", window.location.pathname);
    } catch {
      /* ignore */
    }
  }

  async function onSubmit(ev: FormEvent) {
    ev.preventDefault();
    setError("");
    setNotice("");
    setBusy(true);
    try {
      if (mode === "login") {
        const body: Record<string, unknown> = { email: email.trim(), password };
        if (needTotp && totp.trim()) body.totp = totp.trim();
        try {
          await api("/api/auth/login", { method: "POST", body });
        } catch (e) {
          const msg = errMsg(e);
          if (msg.toLowerCase().includes("totp")) {
            setNeedTotp(true);
            setError(msg);
            return;
          }
          throw e;
        }
        setPassword("");
        setTotp("");
        await onAuthenticated();
      } else if (mode === "register") {
        const data = await api<{ verification_required?: boolean }>("/api/auth/register", {
          method: "POST",
          body: { email: email.trim(), password, name: name.trim() },
        });
        setPassword("");
        if (data && data.verification_required) {
          setMode("login");
          setNotice("验证邮件已发送到 " + email.trim() + "，请先完成邮箱验证再登录。");
          await onAuthenticated();
          return;
        }
        await onAuthenticated();
      } else if (mode === "forgot") {
        await api("/api/auth/forgot-password", { method: "POST", body: { email: email.trim() } });
        setNotice("如果该邮箱已注册，我们已发送重置密码链接（30 分钟内有效），请查收邮件。");
      } else if (mode === "reset") {
        if (password !== confirm) {
          setError("两次输入的密码不一致");
          return;
        }
        await api("/api/auth/reset-password", { method: "POST", body: { token, password } });
        backToLogin("密码已重置，请使用新密码登录。");
      }
    } catch (e) {
      setError(errMsg(e));
    } finally {
      setBusy(false);
    }
  }

  const registering = mode === "register";

  const title =
    mode === "register"
      ? first
        ? "创建管理员账户"
        : "创建账户"
      : mode === "forgot"
        ? "找回密码"
        : mode === "reset"
          ? "重置密码"
          : mode === "verify"
            ? "验证邮箱"
            : "登录 Magic Bot";

  const sub =
    mode === "register"
      ? first
        ? "首次启动：第一个账户将成为系统管理员，可管理用户、计费与知识库。"
        : "开放注册已开启，注册后为普通用户。"
      : mode === "forgot"
        ? "输入注册时使用的邮箱，我们会发送重置密码链接。"
        : mode === "reset"
          ? "为新账户设置一个新密码（至少 8 位）。"
          : mode === "verify"
            ? "正在确认你的邮箱验证链接。"
            : "使用邮箱与密码继续，或选择企业账号登录。";

  return (
    <div className="auth-screen">
      <div className="auth-card">
        <div className="brand">
          <span className="brand-mark">
            <LogoMark />
          </span>
          Magic Bot
        </div>
        <h1>{title}</h1>
        <p className="sub">{sub}</p>
        {error ? <div className="auth-error">{error}</div> : null}
        {notice ? (
          <div className="panel-sub" style={{ marginBottom: 12 }}>
            {notice}
          </div>
        ) : null}

        {mode === "verify" ? (
          <div>
            {verifyState === "pending" ? (
              <p className="panel-sub">验证中…</p>
            ) : verifyState === "ok" ? (
              <p className="panel-sub">邮箱验证成功！现在可以登录了。</p>
            ) : (
              <div className="auth-error">验证失败：{verifyMsg || "链接无效或已过期"}</div>
            )}
            <button className="btn block" type="button" onClick={() => backToLogin()}>
              返回登录
            </button>
          </div>
        ) : (
          <form onSubmit={onSubmit} autoComplete="on">
            {registering ? (
              <div className="field">
                <label htmlFor="authName">名称（可选）</label>
                <input
                  id="authName"
                  name="name"
                  maxLength={80}
                  placeholder="你的称呼"
                  value={name}
                  onChange={(e) => setName(e.target.value)}
                />
              </div>
            ) : null}
            {mode !== "reset" ? (
              <div className="field">
                <label htmlFor="authEmail">邮箱</label>
                <input
                  id="authEmail"
                  name="email"
                  type="email"
                  required
                  autoComplete="username"
                  placeholder="you@example.com"
                  value={email}
                  onChange={(e) => setEmail(e.target.value)}
                />
              </div>
            ) : null}
            {mode !== "forgot" ? (
              <div className="field">
                <label htmlFor="authPassword">{mode === "reset" ? "新密码（至少 8 位）" : "密码（至少 8 位）"}</label>
                <input
                  id="authPassword"
                  name="password"
                  type="password"
                  required
                  minLength={8}
                  autoComplete={registering || mode === "reset" ? "new-password" : "current-password"}
                  placeholder="••••••••"
                  value={password}
                  onChange={(e) => setPassword(e.target.value)}
                />
              </div>
            ) : null}
            {mode === "reset" ? (
              <div className="field">
                <label htmlFor="authConfirm">确认新密码</label>
                <input
                  id="authConfirm"
                  name="confirm"
                  type="password"
                  required
                  minLength={8}
                  autoComplete="new-password"
                  placeholder="••••••••"
                  value={confirm}
                  onChange={(e) => setConfirm(e.target.value)}
                />
              </div>
            ) : null}
            {mode === "login" && needTotp ? (
              <div className="field">
                <label htmlFor="authTotp">两步验证码（6 位）</label>
                <input
                  id="authTotp"
                  name="totp"
                  inputMode="numeric"
                  maxLength={8}
                  placeholder="123456"
                  value={totp}
                  onChange={(e) => setTotp(e.target.value)}
                />
              </div>
            ) : null}
            <button className="btn block" type="submit" disabled={busy}>
              {busy
                ? "请稍候…"
                : mode === "register"
                  ? first
                    ? "创建并进入"
                    : "注册"
                  : mode === "forgot"
                    ? "发送重置邮件"
                    : mode === "reset"
                      ? "重置密码"
                      : "登录"}
              {!busy ? <ArrowRight size={15} /> : null}
            </button>
          </form>
        )}

        {mode === "login" && providers?.sso?.enabled ? (
          <div>
            <div className="auth-or">
              <span>或使用企业账号</span>
            </div>
            <a className="sso-btn" href={providers.sso.login_url || "/api/auth/oidc/start"}>
              使用 {providers.sso.label || "SSO"} 登录
            </a>
          </div>
        ) : null}

        <div className="auth-switch">
          {mode === "login" ? (
            <>
              {me.open_registration ? (
                <>
                  还没有账户？{" "}
                  <button type="button" className="link-btn" onClick={() => setMode("register")}>
                    注册新账户
                  </button>
                  {" · "}
                </>
              ) : null}
              <button type="button" className="link-btn" onClick={() => setMode("forgot")}>
                忘记密码？
              </button>
            </>
          ) : mode === "register" ? (
            <>
              已有账户？{" "}
              <button type="button" className="link-btn" onClick={() => backToLogin()}>
                返回登录
              </button>
            </>
          ) : mode !== "verify" ? (
            <button type="button" className="link-btn" onClick={() => backToLogin()}>
              返回登录
            </button>
          ) : null}
        </div>
        <div className="auth-foot">
          <span>Magic Bot 控制台</span>
          <span>{me.version ? `· v${me.version}` : ""}</span>
        </div>
      </div>
    </div>
  );
}
