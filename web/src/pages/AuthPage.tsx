import { getLang, t as tr, toggleLang, useLang } from "../i18n";
import { useEffect, useState } from "react";
import type { FormEvent } from "react";
import { ArrowRight, Languages } from "lucide-react";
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
  const lang = useLang();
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
    document.title = `${tr("登录")} · Magic Bot`;
  }, [lang]);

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
          setNotice(tr("验证邮件已发送到 {email}，请先完成邮箱验证再登录。", { email: email.trim() }));
          await onAuthenticated();
          return;
        }
        await onAuthenticated();
      } else if (mode === "forgot") {
        await api("/api/auth/forgot-password", { method: "POST", body: { email: email.trim() } });
        setNotice(tr("如果该邮箱已注册，我们已发送重置密码链接（30 分钟内有效），请查收邮件。"));
      } else if (mode === "reset") {
        if (password !== confirm) {
          setError(tr("两次输入的密码不一致"));
          return;
        }
        await api("/api/auth/reset-password", { method: "POST", body: { token, password } });
        backToLogin(tr("密码已重置，请使用新密码登录。"));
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
        ? tr("创建管理员账户")
        : tr("创建账户")
      : mode === "forgot"
        ? tr("找回密码")
        : mode === "reset"
          ? tr("重置密码")
          : mode === "verify"
            ? tr("验证邮箱")
            : tr("登录 Magic Bot");

  const sub =
    mode === "register"
      ? first
        ? tr("首次启动：第一个账户将成为系统管理员，可管理用户、计费与知识库。")
        : tr("开放注册已开启，注册后为普通用户。")
      : mode === "forgot"
        ? tr("输入注册时使用的邮箱，我们会发送重置密码链接。")
        : mode === "reset"
          ? tr("为新账户设置一个新密码（至少 8 位）。")
          : mode === "verify"
            ? tr("正在确认你的邮箱验证链接。")
            : tr("使用邮箱与密码继续，或选择企业账号登录。");

  return (
    <div className="auth-screen">
      <button
        type="button"
        className="auth-lang"
        onClick={() => toggleLang()}
        title={getLang() === "zh" ? "Switch to English" : "切换到中文"}
        aria-label={getLang() === "zh" ? "Switch to English" : "切换到中文"}
      >
        <Languages size={14} aria-hidden="true" />
        {getLang() === "zh" ? "English" : "中文"}
      </button>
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
              <p className="panel-sub">{tr("验证中…")}</p>
            ) : verifyState === "ok" ? (
              <p className="panel-sub">{tr("邮箱验证成功！现在可以登录了。")}</p>
            ) : (
              <div className="auth-error">{tr("验证失败：{error}", { error: verifyMsg || tr("链接无效或已过期") })}</div>
            )}
            <button className="btn block" type="button" onClick={() => backToLogin()}>
              {tr("返回登录")}</button>
          </div>
        ) : (
          <form onSubmit={onSubmit} autoComplete="on">
            {registering ? (
              <div className="field">
                <label htmlFor="authName">{tr("名称（可选）")}</label>
                <input
                  id="authName"
                  name="name"
                  maxLength={80}
                  placeholder={tr("你的称呼")}
                  value={name}
                  onChange={(e) => setName(e.target.value)}
                />
              </div>
            ) : null}
            {mode !== "reset" ? (
              <div className="field">
                <label htmlFor="authEmail">{tr("邮箱")}</label>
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
                <label htmlFor="authPassword">{mode === "reset" ? tr("新密码（至少 8 位）") : tr("密码（至少 8 位）")}</label>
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
                <label htmlFor="authConfirm">{tr("确认新密码")}</label>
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
                <label htmlFor="authTotp">{tr("两步验证码（6 位）")}</label>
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
                ? tr("请稍候…")
                : mode === "register"
                  ? first
                    ? tr("创建并进入")
                    : tr("注册")
                  : mode === "forgot"
                    ? tr("发送重置邮件")
                    : mode === "reset"
                      ? tr("重置密码")
                      : tr("登录")}
              {!busy ? <ArrowRight size={15} /> : null}
            </button>
          </form>
        )}

        {mode === "login" && providers?.sso?.enabled ? (
          <div>
            <div className="auth-or">
              <span>{tr("或使用企业账号")}</span>
            </div>
            <a className="sso-btn" href={providers.sso.login_url || "/api/auth/oidc/start"}>
              {tr("使用 {provider} 登录", { provider: providers.sso.label || "SSO" })}
            </a>
          </div>
        ) : null}

        <div className="auth-switch">
          {mode === "login" ? (
            <>
              {me.open_registration ? (
                <>
                  {tr("还没有账户？")}{" "}
                  <button type="button" className="link-btn" onClick={() => setMode("register")}>
                    {tr("注册新账户")}</button>
                  {" · "}
                </>
              ) : null}
              <button type="button" className="link-btn" onClick={() => setMode("forgot")}>
                {tr("忘记密码？")}</button>
            </>
          ) : mode === "register" ? (
            <>
              {tr("已有账户？")}{" "}
              <button type="button" className="link-btn" onClick={() => backToLogin()}>
                {tr("返回登录")}</button>
            </>
          ) : mode !== "verify" ? (
            <button type="button" className="link-btn" onClick={() => backToLogin()}>
              {tr("返回登录")}</button>
          ) : null}
        </div>
        <div className="auth-foot">
          <span>{tr("Magic Bot 控制台")}</span>
          <span>{me.version ? `· v${me.version}` : ""}</span>
        </div>
      </div>
    </div>
  );
}
