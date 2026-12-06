import React, { useMemo, useState } from "react";
import {
  AlertCircle,
  Fingerprint,
  KeyRound,
  Lock,
  Moon,
  ShieldAlert,
  Sun,
} from "lucide-react";
import { api, ApiError, setAuthToken } from "@/lib/api";
import { getBasePath } from "@/lib/basePath";
import { cn } from "@/lib/cn";
import { getBrowserPasskeyAssertion, getWebAuthnAvailability } from "@/lib/passkey";
import { useAuth } from "@/contexts/AuthContext";
import { useTheme } from "@/contexts/ThemeContext";
import { Button, Field, Input } from "@/components/ui/primitives";

type LoginMode = "access_key" | "password";

export function LoginPage() {
  const { status, refresh } = useAuth();
  const { theme, toggleTheme } = useTheme();

  const passwordDisabled = Boolean(status?.password_login_disabled);
  const hasAccessKey = Boolean(status?.has_access_key);
  const passkeyCount = status?.passkey_count ?? 0;

  const webAuthn = useMemo(() => getWebAuthnAvailability(), []);
  const canUsePasskey = passkeyCount > 0 && webAuthn.supported;

  const [mode, setMode] = useState<LoginMode>(() =>
    passwordDisabled || (hasAccessKey && !canUsePasskey) ? "access_key" : "password",
  );
  const [accessKey, setAccessKey] = useState("");
  const [username, setUsername] = useState(status?.username || "admin");
  const [password, setPassword] = useState("");
  const [totpCode, setTotpCode] = useState("");
  const [needsTotp, setNeedsTotp] = useState(Boolean(status?.totp_enabled));

  const [submitting, setSubmitting] = useState(false);
  const [passkeyBusy, setPasskeyBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [rateLimited, setRateLimited] = useState<string | null>(null);

  const basePath = status?.base_path || getBasePath() || "/";

  const handleAuthError = (err: unknown) => {
    if (err instanceof ApiError) {
      if (err.status === 429) {
        const retryHint = err.retryAfter ? `（请在约 ${err.retryAfter} 秒后重试）` : "，请稍后再试";
        setRateLimited(`当前来源 IP 登录尝试过于频繁，已触发防爆破限流${retryHint}。`);
      } else {
        setError(err.message);
      }
    } else if (err instanceof Error) {
      setError(err.message);
    } else {
      setError("无法连接至面板服务，请检查网络或服务状态。");
    }
  };

  const handlePasskeyLogin = async () => {
    setError(null);
    setRateLimited(null);
    setPasskeyBusy(true);
    try {
      const opts = await api.beginPasskeyLogin();
      const assertion = await getBrowserPasskeyAssertion(opts);
      const res = await api.finishPasskeyLogin(assertion);
      if (res.token) {
        setAuthToken(res.token);
      }
      await refresh();
    } catch (err) {
      handleAuthError(err);
    } finally {
      setPasskeyBusy(false);
    }
  };

  const handleAccessKeySubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    setError(null);
    setRateLimited(null);
    if (!accessKey.trim()) {
      setError("请输入专属通行证密钥。");
      return;
    }
    setSubmitting(true);
    try {
      const res = await api.loginWithAccessKey(accessKey.trim());
      if (res.token) {
        setAuthToken(res.token);
      }
      await refresh();
    } catch (err) {
      handleAuthError(err);
    } finally {
      setSubmitting(false);
    }
  };

  const handlePasswordSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    setError(null);
    setRateLimited(null);

    if (!username.trim() || !password) {
      setError("请输入管理员用户名与密码。");
      return;
    }
    if (needsTotp && totpCode.trim().length < 6) {
      setError("请输入 6 位动态验证码。");
      return;
    }

    setSubmitting(true);
    try {
      const res = await api.login({
        username: username.trim(),
        password,
        totp_code: totpCode.trim() || undefined,
      });

      if (res.requires_totp) {
        setNeedsTotp(true);
        setError(null);
        return;
      }

      if (res.token) {
        setAuthToken(res.token);
      }
      await refresh();
    } catch (err) {
      handleAuthError(err);
    } finally {
      setSubmitting(false);
    }
  };

  const showModeTabs = !passwordDisabled && hasAccessKey;

  return (
    <div className="flex min-h-screen flex-col bg-canvas text-ink">
      <div className="flex items-center justify-end p-4">
        <Button
          type="button"
          variant="ghost"
          size="icon"
          onClick={toggleTheme}
          title={theme === "dark" ? "切换到浅色界面" : "切换到深色界面"}
          aria-label="切换配色模式"
        >
          {theme === "dark" ? <Sun className="h-4 w-4" /> : <Moon className="h-4 w-4" />}
        </Button>
      </div>

      <main className="mx-auto flex w-full max-w-md flex-1 flex-col justify-center px-4 pb-16">
        <div className="mb-6 flex items-center gap-3">
          <svg className="h-8 w-8 shrink-0" viewBox="0 0 32 32" aria-hidden="true">
            <rect width="32" height="32" rx="6" className="fill-surface stroke-hairline-strong" strokeWidth="1.2" />
            <path
              d="M8.5 21L13.8 11.5L18.2 18L23 11"
              fill="none"
              className="stroke-accent"
              strokeWidth="2.3"
              strokeLinecap="round"
              strokeLinejoin="round"
            />
            <circle cx="23" cy="11" r="2.2" className="fill-ok" />
          </svg>
          <div>
            <h1 className="font-mono text-base font-semibold tracking-tight text-ink">
              sbox-panel
            </h1>
            <p className="text-xs text-ink-secondary">
              控制面身份验证 · <span className="font-mono">{basePath}</span>
            </p>
          </div>
        </div>

        <div className="space-y-4 rounded-lg border border-hairline bg-surface p-6">
          {rateLimited && (
            <div
              role="alert"
              className="flex items-start gap-2.5 rounded-md border border-warn/45 bg-warn/10 p-3 text-xs text-warn"
            >
              <ShieldAlert className="mt-0.5 h-4 w-4 shrink-0" />
              <div>
                <p className="font-medium">登录请求受限 (HTTP 429)</p>
                <p className="mt-1 text-ink-secondary">{rateLimited}</p>
              </div>
            </div>
          )}

          {error && (
            <div
              role="alert"
              className="flex items-start gap-2.5 rounded-md border border-danger/45 bg-danger/10 p-3 text-xs text-danger"
            >
              <AlertCircle className="mt-0.5 h-4 w-4 shrink-0" />
              <span>{error}</span>
            </div>
          )}

          {/* 1-Click WebAuthn Passkey Login (when bound & on HTTPS + domain) */}
          {canUsePasskey && (
            <div className="space-y-3">
              <Button
                type="button"
                variant="primary"
                className="w-full"
                loading={passkeyBusy}
                disabled={submitting}
                onClick={() => void handlePasskeyLogin()}
              >
                <Fingerprint className="h-4 w-4" />
                使用系统通行密钥 (Passkey) 登录
              </Button>
              {(hasAccessKey || !passwordDisabled) && (
                <div className="relative flex items-center py-0.5">
                  <div className="flex-grow border-t border-hairline" />
                  <span className="mx-3 shrink-0 text-[11px] text-ink-muted">或使用其他方式</span>
                  <div className="flex-grow border-t border-hairline" />
                </div>
              )}
            </div>
          )}

          {/* Mode Toggle Tabs when both Access Key and Password are enabled */}
          {showModeTabs && (
            <div className="grid grid-cols-2 gap-1 rounded-md border border-hairline bg-recessed p-1 text-xs">
              <button
                type="button"
                onClick={() => {
                  setMode("access_key");
                  setError(null);
                }}
                className={cn(
                  "flex items-center justify-center gap-1.5 rounded px-2.5 py-1.5 font-medium transition-colors",
                  mode === "access_key"
                    ? "bg-surface text-accent shadow-sm"
                    : "text-ink-secondary hover:text-ink",
                )}
              >
                <KeyRound className="h-3.5 w-3.5" />
                通行证密钥
              </button>
              <button
                type="button"
                onClick={() => {
                  setMode("password");
                  setError(null);
                }}
                className={cn(
                  "flex items-center justify-center gap-1.5 rounded px-2.5 py-1.5 font-medium transition-colors",
                  mode === "password"
                    ? "bg-surface text-accent shadow-sm"
                    : "text-ink-secondary hover:text-ink",
                )}
              >
                <Lock className="h-3.5 w-3.5" />
                账号密码
              </button>
            </div>
          )}

          {/* Access Key Login Form */}
          {(mode === "access_key" || (passwordDisabled && hasAccessKey)) && hasAccessKey && (
            <form onSubmit={handleAccessKeySubmit} className="space-y-4">
              <Field
                label="专属通行证密钥"
                htmlFor="login-access-key"
                hint="输入面板生成的 sbox_ak_... 密钥一键登录"
              >
                <Input
                  id="login-access-key"
                  type="password"
                  value={accessKey}
                  onChange={(e) => setAccessKey(e.target.value)}
                  placeholder="sbox_ak_..."
                  autoComplete="current-password"
                  className="font-mono text-xs"
                  required
                />
              </Field>
              <Button
                type="submit"
                variant={canUsePasskey ? "secondary" : "primary"}
                className="w-full"
                loading={submitting}
                disabled={passkeyBusy}
              >
                <KeyRound className="h-4 w-4" />
                验证通行证并登录
              </Button>
            </form>
          )}

          {/* Standard Username / Password (+ TOTP) Login Form */}
          {!passwordDisabled && (mode === "password" || !hasAccessKey) && (
            <form onSubmit={handlePasswordSubmit} className="space-y-4">
              <Field label="管理员用户名" htmlFor="login-username">
                <Input
                  id="login-username"
                  value={username}
                  onChange={(e) => setUsername(e.target.value)}
                  autoComplete="username"
                  placeholder="admin"
                  required
                />
              </Field>

              <Field label="密码" htmlFor="login-password">
                <Input
                  id="login-password"
                  type="password"
                  value={password}
                  onChange={(e) => setPassword(e.target.value)}
                  autoComplete="current-password"
                  placeholder="输入管理员密码"
                  required
                />
              </Field>

              {needsTotp ? (
                <div className="rounded-md border border-accent/35 bg-accent-muted p-3.5">
                  <Field
                    label="两步验证码 (TOTP 6 位数字)"
                    htmlFor="login-totp"
                    hint="打开验证器应用输入当前动态口令"
                  >
                    <div className="relative">
                      <KeyRound className="pointer-events-none absolute left-3 top-2.5 h-4 w-4 text-accent" />
                      <Input
                        id="login-totp"
                        value={totpCode}
                        onChange={(e) =>
                          setTotpCode(e.target.value.replace(/\D/g, "").slice(0, 6))
                        }
                        inputMode="numeric"
                        autoComplete="one-time-code"
                        placeholder="000000"
                        autoFocus
                        className="pl-9 font-mono text-base tracking-[0.3em]"
                      />
                    </div>
                  </Field>
                </div>
              ) : (
                <button
                  type="button"
                  onClick={() => setNeedsTotp(true)}
                  className="text-xs text-ink-muted hover:text-accent"
                >
                  已启用两步验证？直接输入动态口令
                </button>
              )}

              <Button
                type="submit"
                variant={canUsePasskey ? "secondary" : "primary"}
                className="w-full"
                loading={submitting}
                disabled={passkeyBusy}
              >
                {needsTotp ? "验证并登录" : "登录控制台"}
              </Button>
            </form>
          )}

          {/* Helpful hint if password login is disabled AND user is on IP with only WebAuthn passkeys */}
          {passwordDisabled && !hasAccessKey && !canUsePasskey && (
            <div className="rounded-md border border-warn/45 bg-warn/10 p-3 text-xs leading-relaxed text-ink-secondary">
              <div className="font-medium text-warn">已关闭普通密码登录</div>
              <p className="mt-1">
                {webAuthn.reason || "请使用已绑定的域名 + HTTPS 访问以调用系统通行密钥，或在宿主机执行 sbox-panel reset-auth 恢复密码登录。"}
              </p>
            </div>
          )}
        </div>

        <p className="mt-4 text-center text-xs text-ink-muted">
          遗失凭据或通行证时请在宿主机执行{" "}
          <code className="rounded border border-hairline bg-surface px-1.5 py-0.5 font-mono text-[11px] text-ink-secondary">
            sbox-panel reset-auth
          </code>
        </p>
      </main>
    </div>
  );
}
