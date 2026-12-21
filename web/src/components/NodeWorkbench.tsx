import React, { useState } from "react";
import {
  Activity,
  ArrowDown,
  ArrowUp,
  ArrowUpRight,
  Check,
  Copy,
  GitBranch,
  Play,
  Radio,
  RotateCw,
  Shield,
  WifiOff,
} from "lucide-react";
import { api, ApiError } from "@/lib/api";
import { copyToClipboard } from "@/lib/clipboard";
import { cn } from "@/lib/cn";
import { formatSpeed } from "@/lib/format";
import { useNode } from "@/contexts/NodeContext";
import { useToast } from "@/components/ui/Toast";
import { Badge, Button, StatusDot } from "@/components/ui/primitives";
import type { DashboardLiveState } from "@/hooks/useDashboardStream";
import type { AppRoute } from "@/components/AppShell";

interface NodeWorkbenchProps {
  route: AppRoute;
  onNavigate: (route: AppRoute, search?: string) => void;
  live: DashboardLiveState;
  children: React.ReactNode;
}

const WORKBENCH_TABS: {
  id: string;
  route: AppRoute;
  label: string;
  icon: React.ComponentType<{ className?: string }>;
  matchRoutes: AppRoute[];
}[] = [
  {
    id: "inbounds",
    route: "/inbounds",
    label: "入站节点",
    icon: Radio,
    matchRoutes: ["/inbounds"],
  },
  {
    id: "routing",
    route: "/routing",
    label: "出站与分流",
    icon: GitBranch,
    matchRoutes: ["/routing"],
  },
  {
    id: "certs",
    route: "/certs",
    label: "证书",
    icon: Shield,
    matchRoutes: ["/certs"],
  },
  {
    id: "status",
    route: "/core",
    label: "状态与日志",
    icon: Activity,
    matchRoutes: ["/core", "/node/dashboard", "/connections"],
  },
];

export function NodeWorkbench({
  route,
  onNavigate,
  live,
  children,
}: NodeWorkbenchProps) {
  const { activeNode, activeNodeId } = useNode();
  const { core, metrics, refresh } = live;
  const toast = useToast();

  const [copiedIp, setCopiedIp] = useState(false);
  const [coreBusy, setCoreBusy] = useState<"start" | "restart" | null>(null);
  const [confirmRestart, setConfirmRestart] = useState(false);

  const nodeOffline = activeNode ? !activeNode.online : false;
  const coreRunning = (core ? Boolean(core.running) : Boolean(activeNode?.core_running)) && !nodeOffline;
  const coreVersion = core?.version || activeNode?.core_version || "";
  const binaryMissing = !nodeOffline && core?.binary_exists === false;
  const liveUpSpeed = metrics?.up_speed ?? activeNode?.up_speed ?? 0;
  const liveDownSpeed = metrics?.down_speed ?? activeNode?.down_speed ?? 0;

  const coreState = nodeOffline
    ? "idle"
    : core?.upgrading
      ? "warn"
      : coreRunning
        ? "ok"
        : core?.last_error
          ? "danger"
          : "idle";

  const coreLabel = nodeOffline
    ? "离线"
    : core?.upgrading
      ? "核心升级中"
      : coreRunning
        ? `sing-box ${coreVersion || "运行中"}`
        : binaryMissing
          ? "未安装核心"
          : "核心已停止";

  const handleCopyIp = async () => {
    if (!activeNode?.public_ipv4) return;
    const ok = await copyToClipboard(activeNode.public_ipv4);
    if (ok) {
      setCopiedIp(true);
      toast.info("已复制节点公网 IP", activeNode.public_ipv4);
      window.setTimeout(() => setCopiedIp(false), 1600);
    } else {
      toast.error("复制失败");
    }
  };

  const handleQuickCoreAction = async (action: "start" | "restart") => {
    setCoreBusy(action);
    try {
      if (action === "start") {
        await api.startCore(activeNodeId);
        toast.success("已启动 sing-box 核心");
      } else {
        await api.restartCore(activeNodeId);
        toast.success("已重启 sing-box 核心");
      }
      await refresh();
    } catch (err) {
      toast.error(
        action === "start" ? "启动核心失败" : "重启核心失败",
        err instanceof ApiError ? err.message : undefined,
      );
    } finally {
      setCoreBusy(null);
    }
  };

  return (
    <div className="space-y-5">
      {/* Compact Read-Only Node Status Header + 4 Workload Tabs */}
      <div className="overflow-hidden rounded-lg border border-hairline bg-surface">
        <div className="flex flex-col gap-3 px-4 py-3.5 sm:flex-row sm:items-center sm:justify-between">
          {/* Left: Node identity + copyable Public IP */}
          <div className="flex min-w-0 flex-wrap items-center gap-2.5">
            <StatusDot state={activeNode?.online ? "ok" : "idle"} className="h-2.5 w-2.5" />
            <span className="truncate font-mono text-base font-semibold text-ink">
              {activeNode?.name || "local"}
            </span>
            <Badge tone={activeNode?.is_local ? "accent" : "neutral"}>
              {activeNode?.is_local ? "本机" : "远端"}
            </Badge>

            {activeNode?.public_ipv4 ? (
              <button
                type="button"
                onClick={() => void handleCopyIp()}
                className="inline-flex items-center gap-1 rounded border border-hairline bg-recessed px-2 py-0.5 font-mono text-[11px] text-ink-secondary transition-colors hover:border-accent/50 hover:text-ink"
                title="点击复制公网 IP"
              >
                <span>{activeNode.public_ipv4}</span>
                {copiedIp ? (
                  <Check className="h-3 w-3 text-ok" />
                ) : (
                  <Copy className="h-3 w-3 text-ink-muted" />
                )}
              </button>
            ) : (
              <span className="font-mono text-[11px] text-ink-muted">未设公网 IP</span>
            )}

            {activeNode?.note && (
              <span className="hidden truncate text-xs text-ink-muted md:inline">
                · {activeNode.note}
              </span>
            )}
          </div>

          {/* Right: Live speed + sing-box status + quick Start/Restart */}
          <div className="flex flex-wrap items-center gap-2">
            {!nodeOffline && (
              <div className="hidden items-center gap-2.5 rounded-md border border-hairline bg-recessed px-2.5 py-1 font-mono text-[11px] tabular-nums sm:flex">
                <span className="flex items-center gap-1 text-uplink" title="当前节点实时上行速率">
                  <ArrowUp className="h-3 w-3" />
                  {formatSpeed(liveUpSpeed)}
                </span>
                <span className="h-3 w-px bg-hairline" />
                <span className="flex items-center gap-1 text-accent" title="当前节点实时下行速率">
                  <ArrowDown className="h-3 w-3" />
                  {formatSpeed(liveDownSpeed)}
                </span>
              </div>
            )}

            <Badge
              tone={
                nodeOffline
                  ? "warn"
                  : core?.upgrading
                    ? "warn"
                    : coreRunning
                      ? "ok"
                      : binaryMissing
                        ? "warn"
                        : "neutral"
              }
              className="font-mono"
            >
              <StatusDot state={coreState} className="h-1.5 w-1.5" />
              {coreLabel}
            </Badge>

            {!nodeOffline && coreRunning && (
              confirmRestart ? (
                <div className="inline-flex items-center gap-1 rounded border border-warn/45 bg-warn/10 px-2 py-0.5 text-[11px]">
                  <span className="text-warn">确认重启核心？</span>
                  <Button
                    variant="danger"
                    size="xs"
                    loading={coreBusy === "restart"}
                    onClick={() => {
                      setConfirmRestart(false);
                      void handleQuickCoreAction("restart");
                    }}
                  >
                    确认
                  </Button>
                  <Button
                    variant="ghost"
                    size="xs"
                    onClick={() => setConfirmRestart(false)}
                  >
                    取消
                  </Button>
                </div>
              ) : (
                <Button
                  variant="outline"
                  size="xs"
                  loading={coreBusy === "restart"}
                  disabled={coreBusy !== null || Boolean(core?.upgrading)}
                  onClick={() => setConfirmRestart(true)}
                >
                  <RotateCw className="h-3 w-3" />
                  重启
                </Button>
              )
            )}

            {!nodeOffline && !coreRunning && !binaryMissing && (
              <Button
                variant="primary"
                size="xs"
                loading={coreBusy === "start"}
                disabled={coreBusy !== null || Boolean(core?.upgrading)}
                onClick={() => void handleQuickCoreAction("start")}
              >
                <Play className="h-3 w-3" />
                启动
              </Button>
            )}

            {binaryMissing && (
              <Button
                variant="primary"
                size="xs"
                onClick={() => onNavigate("/", "installCore=1")}
                title="前往集群总览打开安装核心弹窗"
              >
                安装核心
                <ArrowUpRight className="h-3 w-3" />
              </Button>
            )}
          </div>
        </div>

        {/* Single unified offline notice strip when remote node is offline */}
        {nodeOffline && activeNode && (
          <div
            role="status"
            className="flex flex-wrap items-center gap-2 border-t border-warn/30 bg-warn/10 px-4 py-2 text-xs text-ink-secondary"
          >
            <WifiOff className="h-3.5 w-3.5 shrink-0 text-warn" />
            <span>
              <strong className="font-medium text-warn">远端节点离线</strong>：节点本地{" "}
              <code className="font-mono text-ink">sing-box</code> 仍独立运行；入站、分流等业务变更将暂存主控并在重连后自动同步。
            </span>
          </div>
        )}

        {/* 4 Pure Workload Horizontal Tabs */}
        <div
          role="tablist"
          className="flex flex-wrap items-center gap-1 border-t border-hairline bg-recessed/40 px-3"
        >
          {WORKBENCH_TABS.map((tab) => {
            const Icon = tab.icon;
            const active = tab.matchRoutes.includes(route);
            return (
              <button
                key={tab.id}
                type="button"
                role="tab"
                aria-selected={active}
                onClick={() => onNavigate(tab.route)}
                className={cn(
                  "-mb-px inline-flex items-center gap-2 border-b-2 px-3.5 py-2.5 text-sm font-medium transition-colors",
                  active
                    ? "border-accent text-accent"
                    : "border-transparent text-ink-secondary hover:text-ink",
                )}
              >
                <Icon className="h-4 w-4" />
                <span>{tab.label}</span>
                {tab.id === "inbounds" && activeNode && activeNode.inbound_count > 0 && (
                  <span className="rounded bg-recessed px-1.5 py-0.2 font-mono text-[10px] text-ink-muted tabular-nums">
                    {activeNode.inbound_count}
                  </span>
                )}
              </button>
            );
          })}
        </div>
      </div>

      {/* Active Node Workload Tab Body */}
      <div>{children}</div>
    </div>
  );
}
