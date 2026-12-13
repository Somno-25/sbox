import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import {
  AlertTriangle,
  ArrowUpCircle,
  CheckCircle2,
  ExternalLink,
  Loader2,
  RefreshCw,
  Server,
  XCircle,
} from "lucide-react";
import { api, ApiError } from "@/lib/api";
import { formatBytes, formatDateTime } from "@/lib/format";
import {
  formatVersionTag,
  normalizeVersion,
  writeCachedUpdateCheck,
} from "@/lib/version";
import { useAuth } from "@/contexts/AuthContext";
import { useNode } from "@/contexts/NodeContext";
import { useToast } from "@/components/ui/Toast";
import { Badge, Button, Field, Input, Modal } from "@/components/ui/primitives";
import type {
  PanelSelfUpgradeResult,
  PanelUpdateCheckResult,
  PanelUpgradeAgentItem,
} from "@/types/api";

interface PanelUpgradeModalProps {
  open: boolean;
  onClose: () => void;
  initialCheck?: PanelUpdateCheckResult | null;
  onCheckResult?: (res: PanelUpdateCheckResult) => void;
}

export function PanelUpgradeModal({
  open,
  onClose,
  initialCheck = null,
  onCheckResult,
}: PanelUpgradeModalProps) {
  const { status, refresh: refreshAuth } = useAuth();
  const { nodes, refreshNodes } = useNode();
  const toast = useToast();

  const [checking, setChecking] = useState(false);
  const [checkResult, setCheckResult] = useState<PanelUpdateCheckResult | null>(initialCheck);
  const [checkError, setCheckError] = useState<string | null>(null);
  const [proxyUrl, setProxyUrl] = useState("");
  const [upgradingMode, setUpgradingMode] = useState<"master" | "all" | null>(null);
  const [reconnecting, setReconnecting] = useState(false);
  const [reconnectInfo, setReconnectInfo] = useState<{
    fromVersion: string;
    toVersion: string;
  } | null>(null);
  const [masterResult, setMasterResult] = useState<PanelSelfUpgradeResult | null>(null);
  const [agentResults, setAgentResults] = useState<PanelUpgradeAgentItem[] | null>(null);

  const pollTimerRef = useRef<number | null>(null);

  const stopPolling = useCallback(() => {
    if (pollTimerRef.current !== null) {
      window.clearTimeout(pollTimerRef.current);
      pollTimerRef.current = null;
    }
  }, []);

  useEffect(() => {
    return () => stopPolling();
  }, [stopPolling]);

  useEffect(() => {
    if (initialCheck) {
      setCheckResult(initialCheck);
    }
  }, [initialCheck]);

  const remoteNodes = useMemo(() => nodes.filter((n) => !n.is_local), [nodes]);
  const onlineRemoteCount = useMemo(
    () => remoteNodes.filter((n) => n.online).length,
    [remoteNodes],
  );

  const onCheckResultRef = useRef(onCheckResult);
  onCheckResultRef.current = onCheckResult;
  const hasCheckedForOpenRef = useRef(false);

  const runCheck = useCallback(
    async (silent = false) => {
      setChecking(true);
      setCheckError(null);
      try {
        const res = await api.checkPanelUpdate();
        setCheckResult(res);
        writeCachedUpdateCheck(res);
        onCheckResultRef.current?.(res);
        if (!silent) {
          if (res.has_update) {
            toast.info(
              `发现新版本 ${formatVersionTag(res.latest_version)}`,
              `当前版本 ${formatVersionTag(res.current_version)}`,
            );
          } else {
            toast.success("当前已是最新版本", formatVersionTag(res.current_version));
          }
        }
      } catch (err) {
        const msg = err instanceof ApiError ? err.message : "检查更新失败";
        setCheckError(msg);
        if (!silent) {
          toast.error("检查面板更新失败", msg);
        }
      } finally {
        setChecking(false);
      }
    },
    [toast],
  );

  useEffect(() => {
    if (!open) {
      hasCheckedForOpenRef.current = false;
      return;
    }
    if (hasCheckedForOpenRef.current) return;
    hasCheckedForOpenRef.current = true;
    setMasterResult(null);
    setAgentResults(null);
    setCheckError(null);
    if (!initialCheck) {
      void runCheck(true);
    }
  }, [open, initialCheck, runCheck]);

  const startReconnectPoll = useCallback(
    (fromVer: string, toVer: string) => {
      stopPolling();
      setReconnecting(true);
      setReconnectInfo({ fromVersion: fromVer, toVersion: toVer });

      const expectedNorm = normalizeVersion(toVer);
      const fromNorm = normalizeVersion(fromVer);
      const startedAt = Date.now();
      let sawDisconnect = false;
      let attempts = 0;

      const poll = async () => {
        attempts += 1;
        try {
          const auth = await api.getAuthStatus();
          const liveNorm = normalizeVersion(auth.panel_version);
          const elapsed = Date.now() - startedAt;
          const versionUpdated =
            Boolean(liveNorm) &&
            (liveNorm === expectedNorm || (Boolean(fromNorm) && liveNorm !== fromNorm));

          // Only declare success when the live panel version actually changed or matched expectedNorm.
          if (versionUpdated) {
            stopPolling();
            writeCachedUpdateCheck(null);
            await Promise.all([refreshAuth(), refreshNodes()]);
            const displayVer = formatVersionTag(auth.panel_version || toVer);
            toast.success("面板原地升级完成", `服务已平滑切换至 ${displayVer}`);
            window.setTimeout(() => {
              window.location.reload();
            }, 900);
            return;
          }
          if (sawDisconnect && elapsed >= 3000) {
            stopPolling();
            setReconnecting(false);
            await Promise.all([refreshAuth(), refreshNodes()]);
            toast.info(
              "面板已重新连接",
              `当前运行版本仍为 ${formatVersionTag(auth.panel_version || fromVer)}，请检查升级日志确认是否切换成功`,
            );
            return;
          }
        } catch {
          sawDisconnect = true;
        }

        if (attempts >= 45) {
          stopPolling();
          setReconnecting(false);
          toast.error("等待面板重连超时", "请手动刷新页面确认服务状态");
          return;
        }
        pollTimerRef.current = window.setTimeout(() => {
          void poll();
        }, 1500);
      };

      pollTimerRef.current = window.setTimeout(() => {
        void poll();
      }, 1500);
    },
    [refreshAuth, refreshNodes, stopPolling, toast],
  );

  const handleUpgrade = async (mode: "master" | "all") => {
    setUpgradingMode(mode);
    setMasterResult(null);
    setAgentResults(null);

    const payload = {
      version: checkResult?.latest_version || undefined,
      proxy_url: proxyUrl.trim() || undefined,
    };

    try {
      if (mode === "all") {
        const res = await api.upgradeAllPanelNodes(payload);
        setMasterResult(res.master);
        setAgentResults(Array.isArray(res.agents) ? res.agents : []);
        if (res.master?.restarting) {
          startReconnectPoll(
            res.master.from_version || currentVersion,
            res.master.to_version || checkResult?.latest_version || "",
          );
        } else if (res.master && !res.master.success) {
          toast.error("主控原地升级失败", res.master.message);
        } else {
          toast.success("集群面板升级指令已执行", res.master?.message);
          await refreshNodes();
        }
      } else {
        const res = await api.upgradeMasterPanel(payload);
        setMasterResult(res);
        if (res.restarting) {
          startReconnectPoll(
            res.from_version || currentVersion,
            res.to_version || checkResult?.latest_version || "",
          );
        } else if (!res.success) {
          toast.error("主控原地升级失败", res.message);
        } else {
          toast.success("主控升级完成", res.message);
          await refreshAuth();
        }
      }
    } catch (err) {
      toast.error(
        mode === "all" ? "全集群面板升级失败" : "主控原地升级失败",
        err instanceof ApiError ? err.message : undefined,
      );
    } finally {
      setUpgradingMode(null);
    }
  };

  const currentVersion = checkResult?.current_version || status?.panel_version || "dev";
  const latestVersion = checkResult?.latest_version || "";
  const canSelfUpgrade = checkResult ? checkResult.can_self_upgrade : true;
  const busy = upgradingMode !== null || reconnecting;

  return (
    <Modal
      open={open}
      onClose={() => !busy && onClose()}
      title="sbox-panel 原地版本升级"
      description="从 GitHub Releases 自动下载并校验 SHA-256，原子替换二进制并同 PID 平滑重启"
      size="lg"
      footer={
        reconnecting ? (
          <span className="text-xs text-ink-muted">正在等待新版本服务就绪...</span>
        ) : (
          <div className="flex w-full flex-wrap items-center justify-between gap-2">
            <Button
              type="button"
              variant="outline"
              size="sm"
              loading={checking}
              disabled={busy}
              onClick={() => void runCheck(false)}
            >
              <RefreshCw className="h-3.5 w-3.5" />
              检查更新
            </Button>

            <div className="flex flex-wrap items-center gap-2">
              <Button
                type="button"
                variant="ghost"
                size="sm"
                disabled={busy}
                onClick={onClose}
              >
                关闭
              </Button>

              <Button
                type="button"
                variant={remoteNodes.length > 0 ? "secondary" : "primary"}
                size="sm"
                loading={upgradingMode === "master"}
                disabled={busy || !canSelfUpgrade}
                onClick={() => void handleUpgrade("master")}
              >
                <ArrowUpCircle className="h-3.5 w-3.5" />
                {remoteNodes.length > 0 ? "仅原地升级主控" : "原地升级面板"}
              </Button>

              {remoteNodes.length > 0 && (
                <Button
                  type="button"
                  variant="primary"
                  size="sm"
                  loading={upgradingMode === "all"}
                  disabled={busy || !canSelfUpgrade}
                  onClick={() => void handleUpgrade("all")}
                >
                  <Server className="h-3.5 w-3.5" />
                  全集群一键原地升级（主控 + {onlineRemoteCount} 在线 Agent）
                </Button>
              )}
            </div>
          </div>
        )
      }
    >
      <div className="space-y-4">
        {reconnecting ? (
          <div className="rounded-md border border-accent/40 bg-accent/10 p-5 text-center">
            <Loader2 className="mx-auto h-7 w-7 animate-spin text-accent" />
            <div className="mt-3 text-sm font-medium text-ink">
              正在平滑原地重启，自动重连中...
            </div>
            {reconnectInfo && (
              <div className="mt-1 font-mono text-xs text-ink-secondary">
                {formatVersionTag(reconnectInfo.fromVersion)} →{" "}
                {formatVersionTag(reconnectInfo.toVersion) || "最新版本"}
              </div>
            )}
            <p className="mt-2 text-[11px] text-ink-muted">
              服务重启完成后将自动刷新页面并加载新版控制面，无需手动操作。
            </p>
          </div>
        ) : (
          <>
            {/* Current vs Latest Summary */}
            <div className="grid gap-3 rounded-md border border-hairline bg-recessed p-3.5 sm:grid-cols-2">
              <div>
                <div className="text-[11px] text-ink-muted">当前主控版本</div>
                <div className="mt-1 flex items-center gap-2">
                  <span className="font-mono text-base font-semibold text-ink">
                    {formatVersionTag(currentVersion) || "-"}
                  </span>
                  {checkResult && !checkResult.has_update && (
                    <Badge tone="ok">
                      <CheckCircle2 className="h-3 w-3" />
                      已是最新
                    </Badge>
                  )}
                </div>
              </div>

              <div>
                <div className="text-[11px] text-ink-muted">GitHub 最新正式版</div>
                <div className="mt-1 flex flex-wrap items-center gap-2">
                  {checking && !latestVersion ? (
                    <span className="inline-flex items-center gap-1.5 text-xs text-ink-muted">
                      <Loader2 className="h-3.5 w-3.5 animate-spin text-accent" />
                      检查中...
                    </span>
                  ) : latestVersion ? (
                    <>
                      <span className="font-mono text-base font-semibold text-accent">
                        {formatVersionTag(latestVersion)}
                      </span>
                      {checkResult?.has_update && (
                        <Badge tone="accent">可升级</Badge>
                      )}
                      {checkResult?.release_url && (
                        <a
                          href={checkResult.release_url}
                          target="_blank"
                          rel="noreferrer"
                          className="inline-flex items-center gap-1 text-[11px] text-ink-secondary hover:text-accent"
                        >
                          Release
                          <ExternalLink className="h-3 w-3" />
                        </a>
                      )}
                    </>
                  ) : (
                    <span className="text-xs text-ink-muted">尚未获取</span>
                  )}
                </div>
                {(checkResult?.published_at || checkResult?.size) && (
                  <div className="mt-1 font-mono text-[10px] text-ink-muted tabular-nums">
                    {checkResult.published_at ? formatDateTime(checkResult.published_at) : ""}
                    {checkResult.published_at && checkResult.size ? " · " : ""}
                    {checkResult.size ? formatBytes(checkResult.size) : ""}
                  </div>
                )}
              </div>
            </div>

            {checkError && (
              <div className="flex items-start gap-2 rounded-md border border-danger/45 bg-danger/10 p-3 text-xs text-danger">
                <AlertTriangle className="mt-0.5 h-4 w-4 shrink-0" />
                <span>{checkError}</span>
              </div>
            )}

            {checkResult && !checkResult.can_self_upgrade && (
              <div className="flex items-start gap-2 rounded-md border border-warn/45 bg-warn/10 p-3 text-xs text-warn">
                <AlertTriangle className="mt-0.5 h-4 w-4 shrink-0" />
                <span>
                  {checkResult.reason || "当前运行环境不支持原地自升级（仅支持 Linux 主机）。"}
                </span>
              </div>
            )}

            {checkResult?.notes && (
              <div className="space-y-1.5">
                <div className="text-xs font-medium text-ink-secondary">版本更新日志</div>
                <pre className="max-h-40 overflow-auto whitespace-pre-wrap break-words rounded-md border border-hairline bg-recessed p-3 font-mono text-[11px] leading-relaxed text-ink-secondary">
                  {checkResult.notes}
                </pre>
              </div>
            )}

            <Field
              label="临时下载加速代理（可选）"
              htmlFor="panel-upgrade-proxy"
              hint="留空沿用主控全局 GitHub Proxy 配置（如 https://ghfast.top/）"
            >
              <Input
                id="panel-upgrade-proxy"
                value={proxyUrl}
                onChange={(e) => setProxyUrl(e.target.value)}
                placeholder="https://ghfast.top/"
                className="font-mono text-xs"
                disabled={busy}
              />
            </Field>
          </>
        )}

        {/* Per-Agent Results (if cluster upgrade ran) */}
        {agentResults && agentResults.length > 0 && (
          <div className="space-y-2 border-t border-hairline pt-3">
            <div className="text-xs font-medium text-ink">远端 Agent 升级结果</div>
            <div className="overflow-x-auto rounded-md border border-hairline">
              <table className="w-full text-left text-xs">
                <thead className="border-b border-hairline bg-recessed text-ink-secondary">
                  <tr>
                    <th className="px-3 py-2 font-medium">节点</th>
                    <th className="px-3 py-2 font-medium">版本</th>
                    <th className="px-3 py-2 font-medium">状态</th>
                    <th className="px-3 py-2 font-medium">详情</th>
                  </tr>
                </thead>
                <tbody className="divide-y divide-hairline">
                  {agentResults.map((item) => (
                    <tr key={item.node_id}>
                      <td className="px-3 py-2 font-mono font-medium text-ink">
                        {item.node_name}
                      </td>
                      <td className="px-3 py-2 font-mono text-ink-secondary">
                        {formatVersionTag(item.result?.from_version) || "-"} →{" "}
                        {formatVersionTag(item.result?.to_version) || "-"}
                      </td>
                      <td className="px-3 py-2">
                        {item.result?.success ? (
                          <Badge tone="ok">
                            <CheckCircle2 className="h-3 w-3" />
                            {item.result.restarting ? "平滑重启中" : "成功"}
                          </Badge>
                        ) : (
                          <Badge tone="danger">
                            <XCircle className="h-3 w-3" />
                            失败
                          </Badge>
                        )}
                      </td>
                      <td className="px-3 py-2 text-ink-secondary">
                        {item.result?.message || "-"}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          </div>
        )}

        {masterResult && !masterResult.success && !reconnecting && (
          <div className="flex items-start gap-2 rounded-md border border-danger/45 bg-danger/10 p-3 text-xs text-danger">
            <XCircle className="mt-0.5 h-4 w-4 shrink-0" />
            <span>{masterResult.message}</span>
          </div>
        )}
      </div>
    </Modal>
  );
}
