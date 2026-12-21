import { useEffect, useState } from "react";
import {
  Activity,
  AlertTriangle,
  Cpu,
  FileCode2,
  Network,
  Terminal,
  Timer,
} from "lucide-react";
import { cn } from "@/lib/cn";
import { formatBytes, formatUptime } from "@/lib/format";
import { useNode } from "@/contexts/NodeContext";
import { Badge, Panel, StatusDot } from "@/components/ui/primitives";
import { ThroughputChart } from "@/components/ThroughputChart";
import { TrafficHistoryPanel } from "@/components/TrafficHistoryPanel";
import { AutoTuneCard } from "@/components/AutoTuneCard";
import { LogTerminal } from "@/components/LogTerminal";
import { CoreConfigEditor } from "@/components/CoreConfigEditor";
import { ConnectionsPage } from "@/pages/ConnectionsPage";
import type { DashboardLiveState } from "@/hooks/useDashboardStream";
import type { AppRoute } from "@/components/AppShell";

type StatusSubTab = "overview" | "logs" | "connections" | "config";

interface CoreLogsPageProps {
  live: DashboardLiveState;
  route?: AppRoute;
  onNavigate?: (route: AppRoute) => void;
}

function readTabFromURL(route: AppRoute | undefined, hasCoreError: boolean): StatusSubTab {
  if (typeof window !== "undefined") {
    const t = new URLSearchParams(window.location.search).get("tab");
    if (t === "overview" || t === "logs" || t === "connections" || t === "config") {
      return t;
    }
  }
  if (route === "/connections") return "connections";
  if (route === "/node/dashboard") return "overview";
  if (hasCoreError) return "logs";
  return "overview";
}

export function CoreLogsPage({ live, route, onNavigate }: CoreLogsPageProps) {
  const { core, metrics, system, history, connected } = live;
  const { activeNode, activeNodeId } = useNode();

  const nodeOffline = activeNode ? !activeNode.online : false;
  const coreRunning = Boolean(core?.running) && !nodeOffline;
  const hasCoreError = Boolean(core?.last_error);

  const [activeTab, setActiveTabState] = useState<StatusSubTab>(() =>
    readTabFromURL(route, hasCoreError),
  );

  const setActiveTab = (next: StatusSubTab) => {
    setActiveTabState(next);
    const params = new URLSearchParams(window.location.search);
    params.set("tab", next);
    window.history.pushState(null, "", `${window.location.pathname}?${params.toString()}`);
  };

  useEffect(() => {
    const syncFromURL = () => setActiveTabState(readTabFromURL(route, hasCoreError));
    syncFromURL();
    window.addEventListener("popstate", syncFromURL);
    return () => window.removeEventListener("popstate", syncFromURL);
  }, [route, hasCoreError]);

  const activeConns = metrics?.active_connections ?? 0;

  return (
    <div className="space-y-4">
      {/* 4 Clean Sub-Pills (No Core Version Switcher / No Node Settings) */}
      <div className="flex flex-wrap items-center gap-1.5">
        {(
          [
            { id: "overview", label: "监控概览", icon: Activity },
            { id: "logs", label: "实时日志", icon: Terminal },
            { id: "connections", label: "活跃连接", icon: Network },
            { id: "config", label: "配置覆写", icon: FileCode2 },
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
                "inline-flex items-center gap-1.5 rounded-md border px-3 py-1.5 text-xs font-medium transition-colors",
                active
                  ? "border-accent bg-accent-muted text-accent"
                  : "border-hairline bg-surface text-ink-secondary hover:border-hairline-strong hover:text-ink",
              )}
            >
              <Icon className="h-3.5 w-3.5" />
              <span>{tab.label}</span>
              {tab.id === "connections" && activeConns > 0 && (
                <span className="rounded bg-recessed px-1.5 py-0.2 font-mono text-[10px] tabular-nums">
                  {activeConns}
                </span>
              )}
              {tab.id === "logs" && hasCoreError && (
                <span className="h-1.5 w-1.5 rounded-full bg-danger" />
              )}
            </button>
          );
        })}
      </div>

      {/* Sub-Pill 1: Live Throughput + 4 Compact Metrics + Node Traffic History */}
      {activeTab === "overview" && (
        <div className="space-y-4">
          <Panel
            title="实时网络吞吐"
            description="通过节点本地 Clash API 采集 sing-box 实时上下行速率"
            actions={
              <Badge tone={nodeOffline ? "warn" : connected ? "ok" : "warn"}>
                <StatusDot
                  state={nodeOffline ? "idle" : connected ? "ok" : "warn"}
                  className="h-1.5 w-1.5"
                />
                {nodeOffline ? "节点离线" : connected ? "实时连接中" : "重连中"}
              </Badge>
            }
          >
            <ThroughputChart history={history} />
          </Panel>

          <div className="grid divide-y divide-hairline overflow-hidden rounded-lg border border-hairline bg-surface sm:grid-cols-2 sm:divide-y-0 lg:grid-cols-4 lg:divide-x">
            <div className="p-4">
              <div className="flex items-center justify-between text-xs text-ink-secondary">
                <span>核心内存占用</span>
                <Cpu className="h-3.5 w-3.5 text-ink-muted" />
              </div>
              <div className="mt-2 font-mono text-xl font-semibold text-ink tabular-nums">
                {formatBytes(metrics?.memory_inuse)}
              </div>
              <div className="mt-1 font-mono text-[11px] text-ink-muted tabular-nums">
                {activeNode?.is_local === false ? "Agent 进程" : "面板进程"}:{" "}
                {formatBytes(system?.panel_mem_bytes)}
              </div>
            </div>

            <div className="border-hairline p-4 sm:border-l lg:border-l-0">
              <div className="flex items-center justify-between text-xs text-ink-secondary">
                <span>活跃代理连接</span>
                <Network className="h-3.5 w-3.5 text-ink-muted" />
              </div>
              <div className="mt-2 flex items-baseline justify-between">
                <span className="font-mono text-xl font-semibold text-ink tabular-nums">
                  {activeConns}
                </span>
                <button
                  type="button"
                  onClick={() => setActiveTab("connections")}
                  className="text-xs text-accent hover:underline"
                >
                  查看连接
                </button>
              </div>
              <div className="mt-1 text-[11px] text-ink-muted">
                支持实时搜索与单条断开
              </div>
            </div>

            <div className="border-hairline p-4 sm:border-t lg:border-t-0">
              <div className="flex items-center justify-between text-xs text-ink-secondary">
                <span>运行时长</span>
                <Timer className="h-3.5 w-3.5 text-ink-muted" />
              </div>
              <div className="mt-2 font-mono text-xl font-semibold text-ink tabular-nums">
                {coreRunning ? formatUptime(core?.uptime_sec) : "未运行"}
              </div>
              <div className="mt-1 font-mono text-[11px] text-ink-muted tabular-nums">
                {activeNode?.is_local === false ? "Agent" : "面板"}:{" "}
                {formatUptime(system?.panel_uptime_sec)}
              </div>
            </div>

            <div className="border-hairline p-4 sm:border-l sm:border-t lg:border-l-0 lg:border-t-0">
              <div className="flex items-center justify-between text-xs text-ink-secondary">
                <span>节点累计流量</span>
                <Activity className="h-3.5 w-3.5 text-ink-muted" />
              </div>
              {(() => {
                const persistedUp = live.node?.total_upload ?? activeNode?.total_upload ?? 0;
                const persistedDown = live.node?.total_download ?? activeNode?.total_download ?? 0;
                const sessionUp = metrics?.total_upload ?? 0;
                const sessionDown = metrics?.total_download ?? 0;
                const displayUp = Math.max(persistedUp, sessionUp);
                const displayDown = Math.max(persistedDown, sessionDown);
                return (
                  <>
                    <div className="mt-2 font-mono text-xl font-semibold text-ink tabular-nums">
                      {formatBytes(displayUp + displayDown)}
                    </div>
                    <div className="mt-1 font-mono text-[11px] text-ink-muted tabular-nums">
                      ↑ {formatBytes(displayUp)} / ↓ {formatBytes(displayDown)}
                    </div>
                  </>
                );
              })()}
            </div>
          </div>

          <AutoTuneCard
            nodeId={activeNodeId}
            offline={nodeOffline}
            isLocal={activeNode?.is_local !== false}
          />

          <TrafficHistoryPanel mode="node" />
        </div>
      )}

      {/* Sub-Pill 2: Live Logs */}
      {activeTab === "logs" && (
        <div className="space-y-4">
          {core?.last_error && (
            <div className="flex items-start gap-2 rounded-md border border-danger/45 bg-danger/10 px-3.5 py-2.5 text-xs text-danger">
              <AlertTriangle className="mt-0.5 h-4 w-4 shrink-0" />
              <div className="min-w-0">
                <div className="font-medium">最近核心异常</div>
                <div className="mt-0.5 break-all font-mono text-[11px]">{core.last_error}</div>
              </div>
            </div>
          )}
          <LogTerminal nodeId={activeNodeId} offline={nodeOffline} />
        </div>
      )}

      {/* Sub-Pill 3: Active Connections */}
      {activeTab === "connections" && <ConnectionsPage onNavigate={onNavigate} />}

      {/* Sub-Pill 4: Advanced JSON Config Override */}
      {activeTab === "config" && <CoreConfigEditor nodeId={activeNodeId} />}
    </div>
  );
}
