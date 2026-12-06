import React, { useCallback, useEffect, useMemo, useState } from "react";
import {
  ArrowUpCircle,
  Check,
  Copy,
  Database,
  KeyRound,
  Lock,
  RefreshCw,
  Save,
  ShieldCheck,
  ShieldOff,
  SlidersHorizontal,
} from "lucide-react";
import { api, ApiError } from "@/lib/api";
import { buildAppUrl, getBasePath, normalizeBasePath } from "@/lib/basePath";
import { copyToClipboard } from "@/lib/clipboard";
import { cn } from "@/lib/cn";
import {
  formatVersionTag,
  normalizeVersion,
  readCachedUpdateCheck,
  writeCachedUpdateCheck,
} from "@/lib/version";
import { useAuth } from "@/contexts/AuthContext";
import { useNode } from "@/contexts/NodeContext";
import { useToast } from "@/components/ui/Toast";
import {
  Badge,
  Button,
  Disclosure,
  Field,
  Input,
  Panel,
  Select,
} from "@/components/ui/primitives";
import { QrCode } from "@/components/QrCode";
import { BackupRecoverySection } from "@/components/BackupRecoverySection";
import { PanelUpgradeModal } from "@/components/PanelUpgradeModal";
import type {
  CertificateItem,
  PanelUpdateCheckResult,
  PanelVersionInfo,
  SettingsData,
  TOTPSetupResponse,
} from "@/types/api";

type SettingsTab = "general" | "security" | "backup";

export function SettingsPage() {
  const { status, refresh: refreshAuth } = useAuth();
  const { nodes, refreshNodes } = useNode();
  const toast = useToast();

  const [activeTab, setActiveTab] = useState<SettingsTab>("general");

  // Panel version & self-upgrade state
  const [versionInfo, setVersionInfo] = useState<PanelVersionInfo | null>(null);
  const [updateCheck, setUpdateCheck] = useState<PanelUpdateCheckResult | null>(() =>
    readCachedUpdateCheck(),
  );
  const [checkingUpdate, setCheckingUpdate] = useState(false);
  const [upgradeModalOpen, setUpgradeModalOpen] = useState(false);

  // Global panel settings form (strictly global — no per-node public_ipv4 / public_ipv6!)
  const [loading, setLoading] = useState(true);
  const [savingSettings, setSavingSettings] = useState(false);
  const [settings, setSettings] = useState<SettingsData | null>(null);
  const [instanceId, setInstanceId] = useState("");
  const [webBasePath, setWebBasePath] = useState("");
  const [listenPort, setListenPort] = useState("");
  const [githubProxy, setGithubProxy] = useState("");
  const [logLevel, setLogLevel] = useState("info");
  const [panelCertId, setPanelCertId] = useState("0");
  const [certificates, setCertificates] = useState<CertificateItem[]>([]);

  // Password form
  const [currentPassword, setCurrentPassword] = useState("");
  const [newPassword, setNewPassword] = useState("");
  const [confirmPassword, setConfirmPassword] = useState("");
  const [savingPassword, setSavingPassword] = useState(false);

  // TOTP enrollment & disable state
  const [totpSetup, setTotpSetup] = useState<TOTPSetupResponse | null>(null);
  const [totpLoading, setTotpLoading] = useState(false);
  const [enableCode, setEnableCode] = useState("");
  const [disablePassword, setDisablePassword] = useState("");
  const [disableCode, setDisableCode] = useState("");
  const [copiedSecret, setCopiedSecret] = useState(false);

  const loadSettings = useCallback(async () => {
    setLoading(true);
    try {
      const [data, certRes, verRes] = await Promise.all([
        api.getSettings(),
        api.listCertificates(1).catch(() => ({ certificates: [] })),
        api.getPanelVersion().catch(() => null),
      ]);
      setSettings(data);
      setCertificates(Array.isArray(certRes.certificates) ? certRes.certificates : []);
      if (verRes) setVersionInfo(verRes);
      setInstanceId(data.instance_id || "");
      setWebBasePath(data.web_base_path || "");
      setListenPort(data.listen_port ? String(data.listen_port) : "");
      setGithubProxy(data.github_proxy || "");
      setLogLevel(data.log_level || "info");
      setPanelCertId(String(data.panel_cert_id || 0));
    } catch (err) {
      toast.error("加载面板设置失败", err instanceof ApiError ? err.message : undefined);
    } finally {
      setLoading(false);
    }
  }, [toast]);

  useEffect(() => {
    void loadSettings();
  }, [loadSettings]);

  const currentPanelVersion =
    versionInfo?.current_version || status?.panel_version || "dev";

  const clusterVersionSummary = useMemo(() => {
    const onlineNodes = nodes.filter((n) => n.online);
    const normMaster = normalizeVersion(currentPanelVersion);
    const aligned = onlineNodes.filter(
      (n) => n.is_local || (normMaster && normalizeVersion(n.agent_version) === normMaster),
    ).length;
    return {
      online: onlineNodes.length,
      aligned,
      outdated: Math.max(0, onlineNodes.length - aligned),
    };
  }, [nodes, currentPanelVersion]);

  const handleSaveSettings = async (e: React.FormEvent) => {
    e.preventDefault();
    setSavingSettings(true);
    try {
      const normalizedPath = normalizeBasePath(webBasePath);
      if (
        webBasePath.trim() &&
        (!normalizedPath || normalizedPath === "/api" || normalizedPath.startsWith("/api/"))
      ) {
        toast.error(
          "安全访问路径无效",
          "路径必须为非根路径（如 /sbox-9f3k2a），且不能以 /api 开头",
        );
        return;
      }
      const parsedPort = listenPort.trim() ? Number.parseInt(listenPort.trim(), 10) : undefined;
      if (
        parsedPort !== undefined &&
        (Number.isNaN(parsedPort) || parsedPort < 1 || parsedPort > 65535)
      ) {
        toast.error("端口无效", "监听端口必须在 1–65535 之间");
        return;
      }

      const updated = await api.updateSettings({
        instance_id: instanceId.trim() || undefined,
        web_base_path: normalizedPath || undefined,
        listen_port: parsedPort,
        github_proxy: githubProxy.trim(),
        log_level: logLevel,
        panel_cert_id: Number.parseInt(panelCertId, 10) || 0,
      });

      setSettings(updated);
      const activePath = getBasePath();
      const targetPath = normalizeBasePath(updated.web_base_path || normalizedPath);

      if (targetPath !== activePath) {
        toast.success("安全访问路径已更新", `即将跳转至 ${targetPath || "/"}`);
        window.setTimeout(() => {
          window.location.assign(buildAppUrl("/settings", targetPath));
        }, 650);
        return;
      }

      toast.success("面板与全局设置已保存", "日志级别与下载代理已同步全集群");
      void refreshNodes();
    } catch (err) {
      toast.error("保存设置失败", err instanceof ApiError ? err.message : undefined);
    } finally {
      setSavingSettings(false);
    }
  };

  const handleChangePassword = async (e: React.FormEvent) => {
    e.preventDefault();
    if (newPassword.length < 6) {
      toast.error("新密码长度不足", "密码至少需要 6 位字符");
      return;
    }
    if (newPassword !== confirmPassword) {
      toast.error("两次输入的新密码不一致");
      return;
    }

    setSavingPassword(true);
    try {
      await api.changePassword({
        current_password: currentPassword,
        new_password: newPassword,
      });
      setCurrentPassword("");
      setNewPassword("");
      setConfirmPassword("");
      toast.success("管理员密码已更新");
    } catch (err) {
      toast.error("修改密码失败", err instanceof ApiError ? err.message : undefined);
    } finally {
      setSavingPassword(false);
    }
  };

  const handleStartTotp = async () => {
    setTotpLoading(true);
    try {
      const res = await api.setupTOTP();
      setTotpSetup(res);
      setEnableCode("");
    } catch (err) {
      toast.error("生成两步验证密钥失败", err instanceof ApiError ? err.message : undefined);
    } finally {
      setTotpLoading(false);
    }
  };

  const handleEnableTotp = async (e: React.FormEvent) => {
    e.preventDefault();
    if (enableCode.trim().length < 6) {
      toast.error("请输入 6 位动态验证码");
      return;
    }
    setTotpLoading(true);
    try {
      await api.enableTOTP({ code: enableCode.trim() });
      setTotpSetup(null);
      setEnableCode("");
      toast.success("已启用 TOTP 两步验证");
      await Promise.all([loadSettings(), refreshAuth()]);
    } catch (err) {
      toast.error("启用两步验证失败", err instanceof ApiError ? err.message : undefined);
    } finally {
      setTotpLoading(false);
    }
  };

  const handleDisableTotp = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!disablePassword || disableCode.trim().length < 6) {
      toast.error("请输入当前管理员密码和 6 位动态验证码");
      return;
    }
    setTotpLoading(true);
    try {
      await api.disableTOTP({
        password: disablePassword,
        code: disableCode.trim(),
      });
      setDisablePassword("");
      setDisableCode("");
      toast.success("已关闭 TOTP 两步验证");
      await Promise.all([loadSettings(), refreshAuth()]);
    } catch (err) {
      toast.error("关闭两步验证失败", err instanceof ApiError ? err.message : undefined);
    } finally {
      setTotpLoading(false);
    }
  };

  const copySecret = async () => {
    if (!totpSetup?.secret) return;
    const ok = await copyToClipboard(totpSetup.secret);
    if (ok) {
      setCopiedSecret(true);
      toast.info("已复制 TOTP 手动密钥");
      window.setTimeout(() => setCopiedSecret(false), 1800);
    } else {
      toast.error("复制失败");
    }
  };

  const handleCheckUpdate = async () => {
    setCheckingUpdate(true);
    try {
      const res = await api.checkPanelUpdate();
      setUpdateCheck(res);
      writeCachedUpdateCheck(res);
      if (res.has_update) {
        toast.info(
          `发现新版本 ${formatVersionTag(res.latest_version)}`,
          `当前版本 ${formatVersionTag(res.current_version)}，可点击「原地升级面板」平滑更新`,
        );
      } else {
        toast.success("当前已是最新版本", formatVersionTag(res.current_version));
      }
    } catch (err) {
      toast.error("检查更新失败", err instanceof ApiError ? err.message : undefined);
    } finally {
      setCheckingUpdate(false);
    }
  };

  return (
    <div className="space-y-5">
      {/* 3 Clean Horizontal Settings Tabs */}
      <div className="flex flex-wrap items-center gap-1 border-b border-hairline">
        {(
          [
            { id: "general", label: "访问与全局参数", icon: SlidersHorizontal },
            { id: "security", label: "账号安全", icon: Lock },
            { id: "backup", label: "备份与恢复", icon: Database },
          ] as const
        ).map((tab) => {
          const Icon = tab.icon;
          const active = activeTab === tab.id;
          return (
            <button
              key={tab.id}
              type="button"
              onClick={() => setActiveTab(tab.id)}
              className={cn(
                "-mb-px inline-flex items-center gap-2 border-b-2 px-4 py-2.5 text-sm font-medium transition-colors",
                active
                  ? "border-accent text-accent"
                  : "border-transparent text-ink-secondary hover:text-ink",
              )}
            >
              <Icon className="h-4 w-4" />
              <span>{tab.label}</span>
            </button>
          );
        })}
      </div>

      {/* Tab 1: Access, Global Cluster Params & Panel Self-Upgrade */}
      {activeTab === "general" && (
        <div className="space-y-5">
          {/* Card 1: Panel & Agent Cluster-Wide In-Place Upgrade */}
          <Panel
            title="面板与 Agent 全集群升级"
            description="直接从 GitHub Releases 校验 SHA-256 并同 PID 平滑升级主控与全部在线 Agent"
            actions={
              <div className="flex flex-wrap items-center gap-2">
                <Button
                  type="button"
                  variant="outline"
                  size="sm"
                  loading={checkingUpdate}
                  onClick={() => void handleCheckUpdate()}
                >
                  <RefreshCw className="h-3.5 w-3.5" />
                  检查更新
                </Button>
                <Button
                  type="button"
                  variant="primary"
                  size="sm"
                  onClick={() => setUpgradeModalOpen(true)}
                >
                  <ArrowUpCircle className="h-3.5 w-3.5" />
                  原地升级面板
                </Button>
              </div>
            }
          >
            <div className="flex flex-wrap items-center justify-between gap-4 text-xs">
              <div className="flex flex-wrap items-center gap-x-6 gap-y-2">
                <div>
                  <span className="text-ink-muted">当前主控版本</span>
                  <div className="mt-0.5 flex items-center gap-2">
                    <span className="font-mono text-sm font-semibold text-ink">
                      {formatVersionTag(currentPanelVersion)}
                    </span>
                    {updateCheck?.has_update ? (
                      <Badge tone="accent" className="font-mono">
                        ↑ {formatVersionTag(updateCheck.latest_version)} 可升级
                      </Badge>
                    ) : updateCheck ? (
                      <Badge tone="ok">已是最新</Badge>
                    ) : null}
                  </div>
                </div>

                <div>
                  <span className="text-ink-muted">集群节点版本</span>
                  <div className="mt-0.5 flex items-center gap-2">
                    {clusterVersionSummary.outdated > 0 ? (
                      <Badge tone="warn">
                        {clusterVersionSummary.outdated} 个在线 Agent 待升级
                      </Badge>
                    ) : (
                      <Badge tone="ok">
                        {clusterVersionSummary.aligned}/{clusterVersionSummary.online} 在线节点一致
                      </Badge>
                    )}
                  </div>
                </div>

                <div>
                  <span className="text-ink-muted">运行平台</span>
                  <div className="mt-0.5 font-mono text-sm text-ink">
                    {versionInfo ? `${versionInfo.os} / ${versionInfo.arch}` : "-"}
                  </div>
                </div>
              </div>

              {versionInfo && !versionInfo.can_self_upgrade && (
                <Badge tone="warn">仅 Linux 支持原地自升级</Badge>
              )}
            </div>
          </Panel>

          {/* Card 2: Panel Access & Cluster-Wide Defaults */}
          <Panel
            title="面板访问与全局运行参数"
            description="修改安全访问路径后将立即生效并自动重定向；全局日志级别与下载代理自动应用于全部节点"
          >
            {loading ? (
              <div className="py-8 text-center text-xs text-ink-muted">正在加载配置...</div>
            ) : (
              <form onSubmit={handleSaveSettings} className="space-y-4">
                <div className="grid gap-4 md:grid-cols-3">
                  <Field
                    label="面板安全访问路径"
                    htmlFor="set-base-path"
                    hint="保存后立刻切换入口，旧路径返回 404"
                  >
                    <Input
                      id="set-base-path"
                      value={webBasePath}
                      onChange={(e) => setWebBasePath(e.target.value)}
                      placeholder="/sbox-9f3k2a"
                      className="font-mono"
                    />
                  </Field>

                  <Field
                    label="面板监听端口"
                    htmlFor="set-listen-port"
                    hint="修改端口后需重启面板服务生效"
                  >
                    <Input
                      id="set-listen-port"
                      type="number"
                      min={1}
                      max={65535}
                      value={listenPort}
                      onChange={(e) => setListenPort(e.target.value)}
                      placeholder="18080"
                      className="font-mono"
                    />
                  </Field>

                  <Field
                    label="全集群日志级别"
                    htmlFor="set-log-level"
                    hint="保存后同步应用到主控及所有节点"
                  >
                    <Select
                      id="set-log-level"
                      value={logLevel}
                      onChange={(e) => setLogLevel(e.target.value)}
                    >
                      <option value="trace">trace</option>
                      <option value="debug">debug</option>
                      <option value="info">info（推荐）</option>
                      <option value="warn">warn</option>
                      <option value="error">error</option>
                      <option value="fatal">fatal</option>
                    </Select>
                  </Field>
                </div>

                <Disclosure
                  title="高级全局参数"
                  summary={`${githubProxy.trim() ? "已配加速代理" : "直连 GitHub"} · ${panelCertId !== "0" ? "已启 HTTPS" : "HTTP 访问"} · 标识 ${instanceId || "默认"}`}
                >
                  <div className="grid gap-4 md:grid-cols-3">
                    <Field
                      label="全局 GitHub 下载加速代理"
                      htmlFor="set-github-proxy"
                      hint="全集群升级核心与面板时共用（如 https://ghfast.top/）"
                    >
                      <Input
                        id="set-github-proxy"
                        value={githubProxy}
                        onChange={(e) => setGithubProxy(e.target.value)}
                        placeholder="https://ghfast.top/"
                        className="font-mono text-xs"
                      />
                    </Field>

                    <Field
                      label="面板原生 HTTPS 证书"
                      htmlFor="set-panel-cert"
                      hint="绑定本机域名证书启用 HTTPS，切换后需重启生效"
                    >
                      <Select
                        id="set-panel-cert"
                        value={panelCertId}
                        onChange={(e) => setPanelCertId(e.target.value)}
                      >
                        <option value="0">禁用 HTTPS（仅 HTTP 监听）</option>
                        {certificates.map((cert) => (
                          <option key={cert.id} value={String(cert.id)}>
                            #{cert.id} {cert.name} — {(cert.domains || []).join(", ") || cert.type}
                          </option>
                        ))}
                      </Select>
                    </Field>

                    <Field
                      label="主控同步标识"
                      htmlFor="set-instance-id"
                      hint="用于远端多机合并同步区分当前主控"
                    >
                      <Input
                        id="set-instance-id"
                        value={instanceId}
                        onChange={(e) => setInstanceId(e.target.value)}
                        placeholder="jp-tokyo-1"
                        className="font-mono text-xs"
                      />
                    </Field>
                  </div>
                </Disclosure>

                <div className="flex flex-wrap items-center justify-between gap-3 border-t border-hairline pt-4">
                  <p className="text-[11px] text-ink-muted">
                    各台 VPS 的公网连接 IP 请在「集群总览 → 编辑」中查看或自动探测。
                  </p>
                  <Button type="submit" variant="primary" loading={savingSettings}>
                    <Save className="h-3.5 w-3.5" />
                    保存设置
                  </Button>
                </div>
              </form>
            )}
          </Panel>
        </div>
      )}

      {/* Tab 2: Account Security (2FA + Password) */}
      {activeTab === "security" && (
        <div className="grid gap-5 lg:grid-cols-12">
          <Panel
            className="lg:col-span-7"
            title="两步验证 (TOTP 2FA)"
            description="绑定 Google Authenticator、1Password 或 Bitwarden 等动态口令应用加固登录"
            actions={
              <Badge tone={settings?.totp_enabled ? "ok" : "neutral"}>
                {settings?.totp_enabled ? (
                  <>
                    <ShieldCheck className="h-3 w-3" />
                    已启用
                  </>
                ) : (
                  <>
                    <ShieldOff className="h-3 w-3" />
                    未启用
                  </>
                )}
              </Badge>
            }
          >
            {settings?.totp_enabled ? (
              <form onSubmit={handleDisableTotp} className="space-y-4">
                <div className="rounded-md border border-ok/35 bg-ok/10 p-3 text-xs text-ink-secondary">
                  当前管理员账户已受 TOTP 两步验证保护。如需解绑，请提供管理员密码及当前有效动态口令。
                </div>

                <div className="grid gap-4 sm:grid-cols-2">
                  <Field label="当前管理员密码" htmlFor="totp-disable-pwd">
                    <Input
                      id="totp-disable-pwd"
                      type="password"
                      value={disablePassword}
                      onChange={(e) => setDisablePassword(e.target.value)}
                      autoComplete="current-password"
                      placeholder="输入管理员密码"
                      required
                    />
                  </Field>

                  <Field label="当前 6 位动态验证码" htmlFor="totp-disable-code">
                    <Input
                      id="totp-disable-code"
                      value={disableCode}
                      onChange={(e) =>
                        setDisableCode(e.target.value.replace(/\D/g, "").slice(0, 6))
                      }
                      inputMode="numeric"
                      placeholder="000000"
                      className="font-mono tracking-[0.25em]"
                      required
                    />
                  </Field>
                </div>

                <div className="flex justify-end">
                  <Button type="submit" variant="danger" loading={totpLoading}>
                    关闭两步验证
                  </Button>
                </div>
              </form>
            ) : totpSetup ? (
              <div className="space-y-4">
                <div className="flex flex-col gap-5 sm:flex-row sm:items-start">
                  <div className="shrink-0">
                    <QrCode value={totpSetup.otpauth_url} size={172} />
                  </div>

                  <div className="min-w-0 flex-1 space-y-3">
                    <div className="text-xs leading-relaxed text-ink-secondary">
                      请使用验证器应用扫描左侧二维码，或手动录入下方 Base32 密钥，随后输入生成的 6 位验证码完成绑定。
                    </div>

                    <div>
                      <div className="text-[11px] text-ink-muted">手动录入密钥</div>
                      <div className="mt-1 flex items-center gap-2">
                        <code className="flex-1 truncate rounded border border-hairline bg-recessed px-2.5 py-1.5 font-mono text-xs text-ink">
                          {totpSetup.secret}
                        </code>
                        <Button
                          type="button"
                          variant="outline"
                          size="icon"
                          onClick={() => void copySecret()}
                          title="复制密钥"
                          aria-label="复制手动密钥"
                        >
                          {copiedSecret ? (
                            <Check className="h-3.5 w-3.5 text-ok" />
                          ) : (
                            <Copy className="h-3.5 w-3.5" />
                          )}
                        </Button>
                      </div>
                    </div>

                    <form onSubmit={handleEnableTotp} className="space-y-3 pt-1">
                      <Field label="输入验证器显示的 6 位验证码" htmlFor="totp-enable-code">
                        <Input
                          id="totp-enable-code"
                          value={enableCode}
                          onChange={(e) =>
                            setEnableCode(e.target.value.replace(/\D/g, "").slice(0, 6))
                          }
                          inputMode="numeric"
                          autoComplete="one-time-code"
                          placeholder="000000"
                          className="font-mono text-base tracking-[0.3em]"
                          required
                        />
                      </Field>
                      <div className="flex items-center gap-2">
                        <Button type="submit" variant="primary" size="sm" loading={totpLoading}>
                          验证并启用 2FA
                        </Button>
                        <Button
                          type="button"
                          variant="ghost"
                          size="sm"
                          onClick={() => setTotpSetup(null)}
                        >
                          取消
                        </Button>
                      </div>
                    </form>
                  </div>
                </div>
              </div>
            ) : (
              <div className="flex flex-col items-start justify-between gap-4 sm:flex-row sm:items-center">
                <div className="text-xs leading-relaxed text-ink-secondary">
                  启用后每次登录控制台除密码外还需提供 30 秒动态口令，有效抵御凭据泄露风险。如遗失设备可在宿主机执行{" "}
                  <code className="rounded bg-recessed px-1 py-0.5 font-mono text-ink">
                    sbox-panel reset-auth
                  </code>{" "}
                  重置。
                </div>
                <Button
                  variant="secondary"
                  size="sm"
                  loading={totpLoading}
                  onClick={() => void handleStartTotp()}
                >
                  <KeyRound className="h-3.5 w-3.5" />
                  开始绑定 2FA
                </Button>
              </div>
            )}
          </Panel>

          <Panel
            className="lg:col-span-5"
            title="修改管理员密码"
            description="建议使用 12 位以上随机密码"
          >
            <form onSubmit={handleChangePassword} className="space-y-3.5">
              <Field label="当前密码" htmlFor="pwd-current">
                <Input
                  id="pwd-current"
                  type="password"
                  value={currentPassword}
                  onChange={(e) => setCurrentPassword(e.target.value)}
                  autoComplete="current-password"
                  required
                />
              </Field>

              <Field label="新密码" htmlFor="pwd-new" hint="至少 8 位字符">
                <Input
                  id="pwd-new"
                  type="password"
                  value={newPassword}
                  onChange={(e) => setNewPassword(e.target.value)}
                  autoComplete="new-password"
                  required
                />
              </Field>

              <Field label="确认新密码" htmlFor="pwd-confirm">
                <Input
                  id="pwd-confirm"
                  type="password"
                  value={confirmPassword}
                  onChange={(e) => setConfirmPassword(e.target.value)}
                  autoComplete="new-password"
                  required
                />
              </Field>

              <div className="flex justify-end pt-1">
                <Button type="submit" variant="secondary" loading={savingPassword}>
                  <Lock className="h-3.5 w-3.5" />
                  更新密码
                </Button>
              </div>
            </form>
          </Panel>
        </div>
      )}

      {/* Tab 3: Backup & Recovery */}
      {activeTab === "backup" && <BackupRecoverySection />}

      <PanelUpgradeModal
        open={upgradeModalOpen}
        onClose={() => setUpgradeModalOpen(false)}
        initialCheck={updateCheck}
        onCheckResult={(res) => setUpdateCheck(res)}
      />
    </div>
  );
}
