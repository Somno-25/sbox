import React, { useCallback, useEffect, useRef, useState } from "react";
import {
  Activity,
  Check,
  ChevronDown,
  ChevronUp,
  Copy,
  Gauge,
  Pause,
  Play,
  RefreshCw,
  RotateCcw,
  ShieldCheck,
  Zap,
} from "lucide-react";
import { api, ApiError } from "@/lib/api";
import { copyToClipboard } from "@/lib/clipboard";
import { formatBytes, formatSpeed } from "@/lib/format";
import { useToast } from "@/components/ui/Toast";
import { Badge, Button, Panel, StatusDot } from "@/components/ui/primitives";
import type { AutoTuneState, AutoTuneStatus } from "@/types/api";

interface AutoTuneCardProps {
  nodeId: number;
  offline: boolean;
  isLocal?: boolean;
}

const INSTALL_SCRIPT_URL =
  "https://raw.githubusercontent.com/Somno-25/sbox/main/deploy/install.sh";

const STATE_META: Record<
  AutoTuneState,
  { label: string; tone: "ok" | "accent" | "warn" | "danger" | "neutral"; dot: "ok" | "warn" | "danger" | "idle" }
> = {
  balanced: { label: "最优基线", tone: "ok", dot: "ok" },
  low_latency: { label: "小包低延迟", tone: "accent", dot: "ok" },
  throughput: { label: "大包高吞吐", tone: "accent", dot: "ok" },
  udp_boost: { label: "UDP 缓冲扩容", tone: "warn", dot: "warn" },
  mem_guard: { label: "内存安全保护", tone: "warn", dot: "warn" },
  readonly: { label: "只读观测模式", tone: "neutral", dot: "idle" },
  paused: { label: "已暂停", tone: "neutral", dot: "idle" },
};

function formatTimeShort(ts: string): string {
  if (!ts) return "-";
  const d = new Date(ts);
  if (Number.isNaN(d.getTime())) return ts;
  return d.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit", second: "2-digit" });
}

export const AutoTuneCard = React.memo(function AutoTuneCard({
  nodeId,
  offline,
  isLocal = true,
}: AutoTuneCardProps) {
  const toast = useToast();
  const [status, setStatus] = useState<AutoTuneStatus | null>(null);
  const [loading, setLoading] = useState(false);
  const [busy, setBusy] = useState<"toggle" | "restore" | null>(null);
  const [confirmRestore, setConfirmRestore] = useState(false);
  const [showEvents, setShowEvents] = useState(false);
  const [copiedCmd, setCopiedCmd] = useState(false);
  const reqSeqRef = useRef(0);
  const abortRef = useRef<AbortController | null>(null);

  const fetchStatus = useCallback(
    async (silent = false) => {
      if (offline) return;
      abortRef.current?.abort();
      const ctrl = new AbortController();
      abortRef.current = ctrl;
      const seq = ++reqSeqRef.current;
      if (!silent) setLoading(true);
      try {
        const res = await api.getAutoTuneStatus(nodeId, ctrl.signal);
        if (seq === reqSeqRef.current && !ctrl.signal.aborted) {
          setStatus(res);
        }
      } catch {
        // Keep last status on transient poll failure or abort
      } finally {
        if (seq === reqSeqRef.current && !ctrl.signal.aborted && !silent) {
          setLoading(false);
        }
      }
    },
    [nodeId, offline],
  );

  useEffect(() => {
    setStatus(null);
    setConfirmRestore(false);
    if (offline) return;
    void fetchStatus(false);
    const timer = window.setInterval(() => {
      if (!document.hidden) {
        void fetchStatus(true);
      }
    }, 15000);
    return () => {
      window.clearInterval(timer);
      abortRef.current?.abort();
    };
  }, [fetchStatus, offline]);

  const handleToggle = async () => {
    if (!status) return;
    setBusy("toggle");
    try {
      const next = await api.setAutoTuneEnabled(!status.enabled, nodeId);
      setStatus(next);
      toast.success(next.enabled ? "已恢复全自动网络调优" : "已暂停自动网络调优");
    } catch (err) {
      toast.error("操作失败", err instanceof ApiError ? err.message : undefined);
    } finally {
      setBusy(null);
    }
  };

  const handleRestore = async () => {
    setBusy("restore");
    setConfirmRestore(false);
    try {
      const next = await api.restoreAutoTuneBaseline(nodeId);
      setStatus(next);
      toast.success("已恢复原始系统内核参数");
    } catch (err) {
      toast.error("恢复原始参数失败", err instanceof ApiError ? err.message : undefined);
    } finally {
      setBusy(null);
    }
  };

  const meta = status ? STATE_META[status.state] ?? STATE_META.balanced : STATE_META.readonly;
  const cc = status?.current.congestion_control || "-";
  const qdisc = status?.current.default_qdisc || "-";
  const isBBR = cc.toLowerCase().startsWith("bbr");
  const events = status?.recent_events ? [...status.recent_events].reverse() : [];
  const unlockCmd = isLocal
    ? `curl -fsSL ${INSTALL_SCRIPT_URL} | sudo bash -s -- upgrade`
    : `curl -fsSL ${INSTALL_SCRIPT_URL} | sudo bash -s -- upgrade --service-name sbox-agent`;
  const showUnlockHint =
    status?.capability === "readonly" &&
    Boolean(status.capability_reason?.toLowerCase().includes("permission denied") ||
      status.capability_reason?.toLowerCase().includes("read-only"));

  const handleCopyUnlockCmd = async () => {
    const ok = await copyToClipboard(unlockCmd);
    if (ok) {
      setCopiedCmd(true);
      toast.info("已复制一键升级授权命令");
      window.setTimeout(() => setCopiedCmd(false), 1600);
    }
  };

  return (
    <Panel
      title="全自动网络调优"
      description="按内存档位部署 BBR + FQ + BDP 缓冲上限，由 Linux 内核逐连接微秒级自动伸缩，并内置防 OOM、UDP 丢包扩容与基线自愈护栏"
      actions={
        <div className="flex flex-wrap items-center gap-1.5">
          {status && (
            <Badge tone={meta.tone} className="font-mono">
              <StatusDot state={meta.dot} className="h-1.5 w-1.5" />
              {meta.label}
            </Badge>
          )}
          <Button
            variant="ghost"
            size="xs"
            disabled={offline || loading}
            onClick={() => void fetchStatus(false)}
            title="刷新调优状态"
          >
            <RefreshCw className={`h-3 w-3 ${loading ? "animate-spin" : ""}`} />
          </Button>
          {status && status.writable_sysctl && (
            <>
              <Button
                variant="outline"
                size="xs"
                loading={busy === "toggle"}
                disabled={offline || busy !== null}
                onClick={() => void handleToggle()}
              >
                {status.enabled ? (
                  <>
                    <Pause className="h-3 w-3" />
                    暂停
                  </>
                ) : (
                  <>
                    <Play className="h-3 w-3" />
                    恢复自动
                  </>
                )}
              </Button>
              {status.baseline_saved &&
                (confirmRestore ? (
                  <div className="inline-flex items-center gap-1 rounded border border-warn/45 bg-warn/10 px-2 py-0.5 text-[11px]">
                    <span className="text-warn">还原原始内核参数？</span>
                    <Button
                      variant="danger"
                      size="xs"
                      loading={busy === "restore"}
                      onClick={() => void handleRestore()}
                    >
                      确认
                    </Button>
                    <Button
                      variant="ghost"
                      size="xs"
                      onClick={() => setConfirmRestore(false)}
                    >
                      取消
                    </Button>
                  </div>
                ) : (
                  <Button
                    variant="ghost"
                    size="xs"
                    disabled={offline || busy !== null}
                    onClick={() => setConfirmRestore(true)}
                  >
                    <RotateCcw className="h-3 w-3" />
                    还原原始参数
                  </Button>
                ))}
            </>
          )}
        </div>
      }
    >
      {offline ? (
        <div className="text-xs text-ink-muted">节点离线，无法读取实时内核调优状态。</div>
      ) : !status ? (
        <div className="text-xs text-ink-muted">正在采集节点内核与网络栈指标...</div>
      ) : (
        <div className="space-y-3">
          {status.capability !== "full" && status.capability_reason && (
            <div className="space-y-2 rounded-md border border-hairline bg-recessed px-3 py-2 text-xs text-ink-secondary">
              <div>{status.capability_reason}</div>
              {showUnlockHint && (
                <div className="flex flex-wrap items-center justify-between gap-2 border-t border-hairline/70 pt-2">
                  <code className="break-all font-mono text-[11px] text-ink">
                    {unlockCmd}
                  </code>
                  <Button
                    variant="outline"
                    size="xs"
                    onClick={() => void handleCopyUnlockCmd()}
                  >
                    {copiedCmd ? (
                      <Check className="h-3 w-3 text-ok" />
                    ) : (
                      <Copy className="h-3 w-3" />
                    )}
                    复制放权升级命令
                  </Button>
                </div>
              )}
            </div>
          )}

          <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
            <div className="rounded-md border border-hairline bg-recessed/60 p-3">
              <div className="flex items-center justify-between text-[11px] text-ink-secondary">
                <span>拥塞控制 / 队列</span>
                <Zap className={`h-3.5 w-3.5 ${isBBR ? "text-ok" : "text-ink-muted"}`} />
              </div>
              <div className="mt-1.5 font-mono text-sm font-semibold text-ink">
                {cc} / {qdisc}
              </div>
              <div className="mt-1 font-mono text-[11px] text-ink-muted">
                MTU 探测: {status.current.tcp_mtu_probing === 1 ? "已开启" : status.current.tcp_mtu_probing} · 档位{" "}
                {status.memory_tier.toUpperCase()}
              </div>
            </div>

            <div className="rounded-md border border-hairline bg-recessed/60 p-3">
              <div className="flex items-center justify-between text-[11px] text-ink-secondary">
                <span>实时链路流量</span>
                <Gauge className="h-3.5 w-3.5 text-ink-muted" />
              </div>
              <div className="mt-1.5 font-mono text-sm font-semibold text-ink tabular-nums">
                {status.metrics.throughput_bps > 0
                  ? formatSpeed(status.metrics.throughput_bps)
                  : "等待活跃流量"}
              </div>
              <div className="mt-1 font-mono text-[11px] text-ink-muted tabular-nums">
                {status.metrics.packet_rate > 0
                  ? `${Math.round(status.metrics.packet_rate)} pkt/s · 可用内存 ${status.metrics.mem_available_pct.toFixed(0)}%`
                  : `可用内存 ${status.metrics.mem_available_pct.toFixed(0)}% · 采样周期 60s`}
              </div>
            </div>

            <div className="rounded-md border border-hairline bg-recessed/60 p-3">
              <div className="flex items-center justify-between text-[11px] text-ink-secondary">
                <span>链路健康与护栏</span>
                <ShieldCheck className="h-3.5 w-3.5 text-ink-muted" />
              </div>
              <div className="mt-1.5 font-mono text-sm font-semibold text-ink tabular-nums">
                重传 {status.metrics.tcp_retrans_rate.toFixed(2)}%
              </div>
              <div className="mt-1 font-mono text-[11px] text-ink-muted tabular-nums">
                UDP 丢包 +{status.metrics.udp_rcvbuf_errors_delta} · 自动回滚{" "}
                {status.degrade_rollback_count} 次
              </div>
            </div>

            <div className="rounded-md border border-hairline bg-recessed/60 p-3">
              <div className="flex items-center justify-between text-[11px] text-ink-secondary">
                <span>内核缓冲上限 (自动伸缩)</span>
                <Activity className="h-3.5 w-3.5 text-ink-muted" />
              </div>
              <div className="mt-1.5 font-mono text-sm font-semibold text-ink tabular-nums">
                {formatBytes(status.current.rmem_max)}
              </div>
              <div className="mt-1 font-mono text-[11px] text-ink-muted tabular-nums">
                lowat {formatBytes(status.current.tcp_notsent_lowat)} ·{" "}
                {status.has_udp_workload ? "含 UDP/QUIC" : "纯 TCP 负载"}
              </div>
            </div>
          </div>

          <div className="flex flex-wrap items-center justify-between gap-2 text-[11px] text-ink-muted">
            <span className="truncate">
              {status.capability !== "full" && status.state_reason === status.capability_reason
                ? "当前以只读方式实时采集内核与流量指标"
                : status.state_reason || "最优内核基线与安全护栏运行中，无需人工干预"}
            </span>
            {events.length > 0 && (
              <button
                type="button"
                onClick={() => setShowEvents((v) => !v)}
                className="inline-flex items-center gap-1 text-accent hover:underline"
              >
                <span>最近调优记录 ({events.length})</span>
                {showEvents ? (
                  <ChevronUp className="h-3 w-3" />
                ) : (
                  <ChevronDown className="h-3 w-3" />
                )}
              </button>
            )}
          </div>

          {showEvents && events.length > 0 && (
            <div className="max-h-48 space-y-1.5 overflow-y-auto rounded-md border border-hairline bg-recessed/50 p-2.5">
              {events.map((ev, idx) => (
                <div
                  key={`${ev.timestamp}-${idx}`}
                  className="flex flex-col gap-0.5 border-b border-hairline/60 pb-1.5 last:border-b-0 last:pb-0 text-[11px]"
                >
                  <div className="flex flex-wrap items-center gap-1.5 font-mono">
                    <span className="text-ink-muted">{formatTimeShort(ev.timestamp)}</span>
                    <Badge tone={ev.rollback ? "warn" : "neutral"} className="text-[10px]">
                      {ev.rollback ? "自动回滚" : `${ev.from_state} → ${ev.to_state}`}
                    </Badge>
                    <span className="text-ink">{ev.reason}</span>
                  </div>
                </div>
              ))}
            </div>
          )}
        </div>
      )}
    </Panel>
  );
});
