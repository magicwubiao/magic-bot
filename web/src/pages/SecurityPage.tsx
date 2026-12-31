import { t as tr } from "../i18n";
import { useCallback, useEffect, useState } from "react";
import { api, errMsg } from "../api";
import { useApp } from "../context";
import { fmtTime } from "../utils";
import { confirmDialog } from "../components/Dialog";

interface AuthSession {
  id: string;
  created_at?: string;
  expires_at?: string;
  current?: boolean;
}

interface TwoFactorSetup {
  secret: string;
  otpauth_url: string;
  issuer?: string;
  account?: string;
}

export function SecurityPage() {
  const { toast, me, user, refreshMe, navigate, logout } = useApp();

  const [curPw, setCurPw] = useState("");
  const [newPw, setNewPw] = useState("");
  const [confirmPw, setConfirmPw] = useState("");
  const [pwBusy, setPwBusy] = useState(false);

  const [sessions, setSessions] = useState<AuthSession[]>([]);
  const [sessionsLoading, setSessionsLoading] = useState(true);

  const [totpEnabled, setTotpEnabled] = useState(false);
  const [totpPending, setTotpPending] = useState(false);
  const [setup, setSetup] = useState<TwoFactorSetup | null>(null);
  const [totpCode, setTotpCode] = useState("");
  const [disablePw, setDisablePw] = useState("");
  const [disableCode, setDisableCode] = useState("");
  const [totpBusy, setTotpBusy] = useState(false);

  const [inviteToken, setInviteToken] = useState("");
  const [accepting, setAccepting] = useState(false);

  const [profileName, setProfileName] = useState(user?.name || "");
  const [profileBusy, setProfileBusy] = useState(false);

  const loadSessions = useCallback(async () => {
    try {
      const data = await api<{ sessions?: AuthSession[] }>("/api/auth/sessions");
      setSessions(data.sessions || []);
    } catch (e) {
      toast(tr("加载会话失败：{error}", { error: errMsg(e) }), true);
    } finally {
      setSessionsLoading(false);
    }
  }, [toast]);

  const loadTwoFactor = useCallback(async () => {
    try {
      const data = await api<{ enabled?: boolean; pending?: boolean }>("/api/auth/2fa");
      setTotpEnabled(!!data.enabled);
      setTotpPending(!!data.pending);
    } catch {
      /* ignore */
    }
  }, []);

  useEffect(() => {
    void loadSessions();
    void loadTwoFactor();
  }, [loadSessions, loadTwoFactor]);

  useEffect(() => {
    setProfileName(user?.name || "");
  }, [user?.name]);

  async function saveProfile() {
    const nm = profileName.trim();
    if (!nm) {
      toast(tr("请填写显示名称"), true);
      return;
    }
    setProfileBusy(true);
    try {
      await api("/api/auth/me", { method: "PATCH", body: { name: nm } });
      toast(tr("个人资料已更新"));
      await refreshMe();
    } catch (e) {
      toast(tr("保存失败：{error}", { error: errMsg(e) }), true);
    } finally {
      setProfileBusy(false);
    }
  }

  useEffect(() => {
    const hash = window.location.hash || "";
    const m = /accept-invite\?token=([A-Za-z0-9_-]+)/.exec(hash);
    if (m) setInviteToken(m[1]);
  }, []);

  async function changePassword() {
    if (!curPw || !newPw) {
      toast(tr("请填写当前密码和新密码"), true);
      return;
    }
    if (newPw !== confirmPw) {
      toast(tr("两次输入的新密码不一致"), true);
      return;
    }
    setPwBusy(true);
    try {
      await api("/api/auth/change-password", {
        method: "POST",
        body: { current_password: curPw, new_password: newPw },
      });
      toast(tr("密码已修改，其他会话已退出"));
      setCurPw("");
      setNewPw("");
      setConfirmPw("");
      await loadSessions();
    } catch (e) {
      toast(tr("修改失败：{error}", { error: errMsg(e) }), true);
    } finally {
      setPwBusy(false);
    }
  }

  async function revokeSession(s: AuthSession) {
    const ok = await confirmDialog({
      title: tr("撤销会话"),
      message: s.current ? tr("撤销当前会话会让你退出登录，继续？") : tr("撤销这个会话？"),
      confirmText: tr("撤销"),
      danger: true,
    });
    if (!ok) return;
    try {
      await api("/api/auth/sessions/" + encodeURIComponent(s.id), { method: "DELETE" });
      if (s.current) {
        window.location.reload();
        return;
      }
      toast(tr("会话已撤销"));
      await loadSessions();
    } catch (e) {
      toast(tr("撤销失败：{error}", { error: errMsg(e) }), true);
    }
  }

  async function revokeOthers() {
    if (
      !(await confirmDialog({
        title: tr("撤销其他会话"),
        message: tr("撤销除当前会话外的其他所有会话？"),
        confirmText: tr("全部撤销"),
        danger: true,
      }))
    )
      return;
    try {
      await api("/api/auth/sessions/others", { method: "DELETE" });
      toast(tr("其他会话已撤销"));
      await loadSessions();
    } catch (e) {
      toast(tr("撤销失败：{error}", { error: errMsg(e) }), true);
    }
  }

  async function logoutAll() {
    if (
      !(await confirmDialog({
        title: tr("退出所有设备"),
        message: tr("退出所有设备（包括当前会话）？"),
        confirmText: tr("全部退出"),
        danger: true,
      }))
    )
      return;
    try {
      await api("/api/auth/logout-all", { method: "POST", body: {} });
      await logout();
    } catch (e) {
      toast(tr("操作失败：{error}", { error: errMsg(e) }), true);
    }
  }

  async function resendVerification() {
    try {
      await api("/api/auth/resend-verification", { method: "POST", body: {} });
      toast(tr("验证邮件已发送，请查收"));
    } catch (e) {
      toast(tr("发送失败：{error}", { error: errMsg(e) }), true);
    }
  }

  async function startTotpSetup() {
    setTotpBusy(true);
    try {
      const data = await api<TwoFactorSetup>("/api/auth/2fa/setup", { method: "POST", body: {} });
      setSetup(data);
      setTotpCode("");
      setTotpPending(true);
      toast(tr("已生成密钥，请在验证器中添加后输入验证码启用"));
    } catch (e) {
      toast(tr("初始化失败：{error}", { error: errMsg(e) }), true);
    } finally {
      setTotpBusy(false);
    }
  }

  async function enableTotp() {
    if (!totpCode.trim()) {
      toast(tr("请输入 6 位验证码"), true);
      return;
    }
    setTotpBusy(true);
    try {
      await api("/api/auth/2fa/enable", { method: "POST", body: { code: totpCode.trim() } });
      toast(tr("两步验证已启用"));
      setSetup(null);
      setTotpCode("");
      await loadTwoFactor();
      await refreshMe();
    } catch (e) {
      toast(tr("启用失败：{error}", { error: errMsg(e) }), true);
    } finally {
      setTotpBusy(false);
    }
  }

  async function disableTotp() {
    if (!disablePw) {
      toast(tr("请输入当前密码"), true);
      return;
    }
    setTotpBusy(true);
    try {
      await api("/api/auth/2fa/disable", {
        method: "POST",
        body: { password: disablePw, code: disableCode.trim() },
      });
      toast(tr("两步验证已关闭"));
      setDisablePw("");
      setDisableCode("");
      setSetup(null);
      await loadTwoFactor();
      await refreshMe();
    } catch (e) {
      toast(tr("关闭失败：{error}", { error: errMsg(e) }), true);
    } finally {
      setTotpBusy(false);
    }
  }

  async function acceptInvite() {
    if (!inviteToken) return;
    setAccepting(true);
    try {
      await api("/api/team/invites/accept", { method: "POST", body: { token: inviteToken } });
      toast(tr("已加入团队"));
      setInviteToken("");
      if (window.location.hash.startsWith("#accept-invite")) {
        window.location.hash = "team";
      }
      navigate("team");
    } catch (e) {
      toast(tr("接受邀请失败：{error}", { error: errMsg(e) }), true);
    } finally {
      setAccepting(false);
    }
  }

  const needsVerify = !!user && me.email_verification_required === true && me.email_verified === false;

  return (
    <>
      {inviteToken ? (
        <div className="panel" style={{ marginBottom: 16 }}>
          <div className="panel-head">
            <h2>{tr("团队邀请")}</h2>
          </div>
          <p className="panel-sub">{tr("你收到了一份团队邀请，接受后将加入对方团队并共享团队套餐。")}</p>
          <button type="button" className="btn" disabled={accepting} onClick={() => void acceptInvite()}>
            {accepting ? tr("处理中…") : tr("接受团队邀请")}
          </button>
        </div>
      ) : null}

      {needsVerify ? (
        <div className="panel" style={{ marginBottom: 16 }}>
          <div className="panel-head">
            <h2>{tr("邮箱验证")}</h2>
            <span className="badge accent">{tr("待验证")}</span>
          </div>
          <p className="panel-sub">{tr("你的邮箱尚未验证，请查收验证邮件或重新发送。")}</p>
          <button type="button" className="btn" onClick={() => void resendVerification()}>
            {tr("重新发送验证邮件")}</button>
        </div>
      ) : null}

      {user && user.id ? (
        <div className="panel" style={{ marginBottom: 16 }}>
          <div className="panel-head">
            <h2>{tr("个人资料")}</h2>
          </div>
          <p className="panel-sub">{tr("修改登录后显示的名称。")}</p>
          <div className="inline-form">
            <div className="field">
              <label>{tr("邮箱")}</label>
              <input value={user.email || ""} disabled />
            </div>
            <div className="field">
              <label>{tr("显示名称")}</label>
              <input
                value={profileName}
                maxLength={80}
                onChange={(e) => setProfileName(e.target.value)}
              />
            </div>
            <button type="button" className="btn" disabled={profileBusy} onClick={() => void saveProfile()}>
              {profileBusy ? tr("保存中…") : tr("保存修改")}
            </button>
          </div>
        </div>
      ) : null}

      <div className="two-col">
        <div className="panel">
          <div className="panel-head">
            <h2>{tr("修改密码")}</h2>
          </div>
          <div className="field">
            <label>{tr("当前密码")}</label>
            <input
              type="password"
              autoComplete="current-password"
              value={curPw}
              onChange={(e) => setCurPw(e.target.value)}
            />
          </div>
          <div className="field">
            <label>{tr("新密码（至少 8 位）")}</label>
            <input
              type="password"
              autoComplete="new-password"
              value={newPw}
              onChange={(e) => setNewPw(e.target.value)}
            />
          </div>
          <div className="field">
            <label>{tr("确认新密码")}</label>
            <input
              type="password"
              autoComplete="new-password"
              value={confirmPw}
              onChange={(e) => setConfirmPw(e.target.value)}
            />
          </div>
          <button type="button" className="btn" disabled={pwBusy} onClick={() => void changePassword()}>
            {pwBusy ? tr("提交中…") : tr("修改密码")}
          </button>
        </div>

        <div className="panel">
          <div className="panel-head">
            <h2>{tr("两步验证（TOTP）")}</h2>
            <span className={"badge " + (totpEnabled ? "ok" : "")}>{totpEnabled ? tr("已启用") : tr("未启用")}</span>
          </div>
          {totpEnabled ? (
            <>
              <p className="panel-sub">{tr("登录时需要输入验证器中的 6 位动态码。关闭需要当前密码（可选验证码）。")}</p>
              <div className="field">
                <label>{tr("当前密码")}</label>
                <input
                  type="password"
                  autoComplete="current-password"
                  value={disablePw}
                  onChange={(e) => setDisablePw(e.target.value)}
                />
              </div>
              <div className="field">
                <label>{tr("验证码（可选）")}</label>
                <input value={disableCode} onChange={(e) => setDisableCode(e.target.value)} placeholder="123456" />
              </div>
              <button type="button" className="btn danger" disabled={totpBusy} onClick={() => void disableTotp()}>
                {tr("关闭两步验证")}</button>
            </>
          ) : setup ? (
            <>
              <p className="panel-sub">
                {tr("在验证器（如 Google Authenticator / 1Password）中手动添加密钥，或使用 otpauth 链接，然后输入 6 位验证码完成启用。")}</p>
              <div className="field">
                <label>{tr("密钥")}</label>
                <input readOnly value={setup.secret} className="mono" />
              </div>
              <div className="field">
                <label>{tr("otpauth 链接")}</label>
                <input readOnly value={setup.otpauth_url} className="mono" />
              </div>
              <div className="field">
                <label>{tr("6 位验证码")}</label>
                <input value={totpCode} onChange={(e) => setTotpCode(e.target.value)} placeholder="123456" />
              </div>
              <button type="button" className="btn" disabled={totpBusy} onClick={() => void enableTotp()}>
                {tr("启用两步验证")}</button>{" "}
              <button type="button" className="btn ghost" onClick={() => setSetup(null)}>
                {tr("取消")}</button>
            </>
          ) : (
            <>
              <p className="panel-sub">
                {tr("开启两步验证后，使用密码登录时还需提供验证器动态码，可显著提升账号安全。")}
                {totpPending ? tr("你已生成过密钥但尚未启用，可重新生成。") : ""}
              </p>
              <button type="button" className="btn" disabled={totpBusy} onClick={() => void startTotpSetup()}>
                {tr("开始设置两步验证")}</button>
            </>
          )}
        </div>
      </div>

      <div className="panel" style={{ marginTop: 16 }}>
        <div className="panel-head">
          <h2>{tr("登录会话")}</h2>
          <div className="nowrap">
            <button type="button" className="btn ghost sm" onClick={() => void revokeOthers()}>
              {tr("撤销其他会话")}</button>{" "}
            <button type="button" className="btn danger sm" onClick={() => void logoutAll()}>
              {tr("退出所有设备")}</button>
          </div>
        </div>
        {sessionsLoading ? (
          <div className="loading">{tr("加载中…")}</div>
        ) : sessions.length ? (
          <div className="table-wrap">
            <table>
              <thead>
                <tr>
                  <th>{tr("会话 ID")}</th>
                  <th>{tr("登录时间")}</th>
                  <th>{tr("过期时间")}</th>
                  <th>{tr("状态")}</th>
                  <th>{tr("操作")}</th>
                </tr>
              </thead>
              <tbody>
                {sessions.map((s) => (
                  <tr key={s.id}>
                    <td className="mono">{s.id}</td>
                    <td>{fmtTime(s.created_at)}</td>
                    <td>{fmtTime(s.expires_at)}</td>
                    <td>{s.current ? <span className="badge ok">{tr("当前会话")}</span> : <span className="badge">{tr("其他设备")}</span>}</td>
                    <td>
                      <button type="button" className="btn danger sm" onClick={() => void revokeSession(s)}>
                        {tr("撤销")}</button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        ) : (
          <div className="empty">{tr("暂无活动会话")}</div>
        )}
      </div>
    </>
  );
}
