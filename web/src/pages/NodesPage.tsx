import React, { useCallback, useEffect, useMemo, useState } from "react";
import {
  AlertTriangle,
  ArrowUpCircle,
  ArrowUpRight,
  CheckCircle2,
  Circle,
  Cpu,
  Download,
  Edit3,
  KeyRound,
  Plus,
  Radar,
  RefreshCw,
  Rocket,
  ShieldCheck,
  Terminal,
  Trash2,
  XCircle,
} from "lucide-react";
import { api, ApiError } from "@/lib/api";
import { cn } from "@/lib/cn";
import { formatBytes, formatDateTime, formatSpeed } from "@/lib/format";
import {
  compareVersions,
  formatVersionTag,
  normalizeVersion,
  readCachedCoreLatest,
  readCachedUpdateCheck,
  writeCachedCoreLatest,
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
  Modal,
  Panel,
  Select,
  StatusDot,
} from "@/components/ui/primitives";
import { TrafficHistoryPanel } from "@/components/TrafficHistoryPanel";
import { AddNodeModal, type OnboardingCreds } from "@/components/AddNodeModal";
import { PanelUpgradeModal } from "@/components/PanelUpgradeModal";
import type { AppRoute } from "@/components/AppShell";
import type {
  NodeUpgradeBatchItem,
  NodeView,
  PanelUpdateCheckResult,
  ReleaseInfo,
} from "@/types/api";

interface NodesPageProps {
  onNavigate: (route: AppRoute, search?: string) => void;
}

export function NodesPage({ onNavigate }: NodesPageProps) {
  const { status } = useAuth();
  const { nodes, setActiveNodeId, refreshNodes, loading } = useNode();
  const toast = useToast();

  const [refreshing, setRefreshing] = useState(false);
  const [upgradingAgentId, setUpgradingAgentId] = useState<number | null>(null);
  const [panelUpgradeOpen, setPanelUpgradeOpen] = useState(false);
  const [panelUpdate, setPanelUpdate] = useState<PanelUpdateCheckResult | null>(() =>
    readCachedUpdateCheck(),
  );
  const [latestCoreTag, setLatestCoreTag] = useState<string | null>(() =>
    readCachedCoreLatest(),
  );

  const masterVersion = useMemo(() => {
    const localNode = nodes.find((n) => n.is_local);
    return normalizeVersion(status?.panel_version || localNode?.agent_version);
  }, [status?.panel_version, nodes]);

  useEffect(() => {
    if (panelUpdate) return;
    let cancelled = false;
    const timer = window.setTimeout(() => {
      api
        .checkPanelUpdate()
        .then((res) => {
          if (!cancelled) {
            setPanelUpdate(res);
            writeCachedUpdateCheck(res);
          }
        })
        .catch(() => {
          // Silent background check
        });
    }, 1500);
    return () => {
      cancelled = true;
      window.clearTimeout(timer);
    };
  }, [panelUpdate]);

  useEffect(() => {
    if (latestCoreTag) return;
    let cancelled = false;
    const timer = window.setTimeout(() => {
      api
        .listReleases(false, 1)
        .then((res) => {
          const tag = res.releases?.[0]?.tag_name?.trim();
          if (!cancelled && tag) {
            setLatestCoreTag(tag);
            writeCachedCoreLatest(tag);
          }
        })
        .catch(() => {
          // Silent background check
        });
    }, 1800);
    return () => {
      cancelled = true;
      window.clearTimeout(timer);
    };
  }, [latestCoreTag]);

  // Shared Add Node + Onboarding modal state
  const [addOpen, setAddOpen] = useState(false);
  const [resetOnboarding, setResetOnboarding] = useState<OnboardingCreds | null>(null);

  // Edit node modal (Name, Public IP + Auto-Detect, Note; no per-node log_level / github_proxy)
  const [editTarget, setEditTarget] = useState<NodeView | null>(null);
  const [editName, setEditName] = useState("");
  const [editIpv4, setEditIpv4] = useState("");
  const [editIpv6, setEditIpv6] = useState("");
  const [editNote, setEditNote] = useState("");
  const [detectingIp, setDetectingIp] = useState(false);
  const [savingEdit, setSavingEdit] = useState(false);

  // Reset token confirm / Inline delete confirm / Delete conflict
  const [resetConfirmNode, setResetConfirmNode] = useState<NodeView | null>(null);
  const [resettingToken, setResettingToken] = useState(false);
  const [confirmDeleteNodeId, setConfirmDeleteNodeId] = useState<number | null>(null);
  const [deletingId, setDeletingId] = useState<number | null>(null);
  const [forceDeleteTarget, setForceDeleteTarget] = useState<{
    node: NodeView;
    reason: string;
  } | null>(null);

  // Cluster-wide sing-box upgrade modal
  const [batchOpen, setBatchOpen] = useState(false);
  const [batchPrerelease, setBatchPrerelease] = useState(false);
  const [batchReleases, setBatchReleases] = useState<ReleaseInfo[]>([]);
  const [loadingBatchReleases, setLoadingBatchReleases] = useState(false);
  const [batchTag, setBatchTag] = useState("");
  const [batchProxy, setBatchProxy] = useState("");
  const [upgradingAll, setUpgradingAll] = useState(false);
  const [batchResults, setBatchResults] = useState<NodeUpgradeBatchItem[] | null>(null);

  const summary = useMemo(() => {
    let online = 0;
    let totalUp = 0;
    let totalDown = 0;
    let totalConns = 0;
    let totalUploadBytes = 0;
    let totalDownloadBytes = 0;
    for (const n of nodes) {
      if (n.online) online += 1;
      totalUp += n.up_speed || 0;
      totalDown += n.down_speed || 0;
      totalConns += n.active_connections || 0;
      totalUploadBytes += n.total_upload || 0;
      totalDownloadBytes += n.total_download || 0;
    }
    return { online, totalUp, totalDown, totalConns, totalUploadBytes, totalDownloadBytes };
  }, [nodes]);

  const handleRefresh = async () => {
    setRefreshing(true);
    try {
      await refreshNodes();
    } finally {
      setRefreshing(false);
    }
  };

  const openNodeWorkspace = (nodeId: number) => {
    setActiveNodeId(nodeId);
    onNavigate("/inbounds");
  };

  const openEditModal = (n: NodeView) => {
    setEditTarget(n);
    setEditName(n.name);
    setEditIpv4(n.public_ipv4 || "");
    setEditIpv6(n.public_ipv6 || "");
    setEditNote(n.note || "");
  };

  const handleDetectNodeIp = async () => {
    if (!editTarget) return;
    setDetectingIp(true);
    try {
      const res = await api.detectPublicIP(false, editTarget.id);
      const found: string[] = [];
      if (res.public_ipv4) {
        setEditIpv4(res.public_ipv4);
        found.push(`IPv4: ${res.public_ipv4}`);
      }
      if (res.public_ipv6) {
        setEditIpv6(res.public_ipv6);
        found.push(`IPv6: ${res.public_ipv6}`);
      }
      if (found.length > 0) {
        toast.success("已探测到节点公网 IP", `${found.join(" · ")}（点击保存生效）`);
      } else {
        toast.error("未能探测到公网 IP", "请确认该节点具备外网连通性或手动输入");
      }
    } catch (err) {
      toast.error("自动探测公网 IP 失败", err instanceof ApiError ? err.message : undefined);
    } finally {
      setDetectingIp(false);
    }
  };

  const handleSaveEdit = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!editTarget) return;
    if (!editName.trim()) {
      toast.error("节点名称不能为空");
      return;
    }
    setSavingEdit(true);
    try {
      await api.updateNode(editTarget.id, {
        name: editName.trim(),
        public_ipv4: editIpv4.trim(),
        public_ipv6: editIpv6.trim(),
        note: editNote.trim(),
      });
      setEditTarget(null);
      toast.success("节点信息已保存", editName.trim());
      await refreshNodes();
    } catch (err) {
      toast.error("更新节点失败", err instanceof ApiError ? err.message : undefined);
    } finally {
      setSavingEdit(false);
    }
  };

  const handleConfirmResetToken = async () => {
    if (!resetConfirmNode) return;
    setResettingToken(true);
    try {
      const res = await api.resetNodeToken(resetConfirmNode.id);
      const nodeName = resetConfirmNode.name;
      setResetConfirmNode(null);
      setResetOnboarding({
        nodeName,
        token: res.token,
        installCommand: res.install_command,
      });
      toast.success("已重置节点接入密钥", "旧连接已断开，请使用新命令重新接入 Agent");
      await refreshNodes();
    } catch (err) {
      toast.error("重置密钥失败", err instanceof ApiError ? err.message : undefined);
    } finally {
      setResettingToken(false);
    }
  };

  const handleDeleteNode = async (node: NodeView, force = false) => {
    setDeletingId(node.id);
    try {
      await api.deleteNode(node.id, force);
      setForceDeleteTarget(null);
      toast.success("已删除远程节点", node.name);
      await refreshNodes();
    } catch (err) {
      if (err instanceof ApiError && err.status === 409 && !force) {
        setForceDeleteTarget({ node, reason: err.message });
      } else {
        toast.error("删除节点失败", err instanceof ApiError ? err.message : undefined);
      }
    } finally {
      setDeletingId(null);
    }
  };

  const loadBatchReleases = useCallback(
    async (pre: boolean) => {
      setLoadingBatchReleases(true);
      try {
        const res = await api.listReleases(pre, 1);
        const list = Array.isArray(res.releases) ? res.releases : [];
        setBatchReleases(list);
        if (list.length > 0 && !batchTag) {
          setBatchTag(list[0].tag_name);
        }
      } catch (err) {
        toast.error("获取 sing-box 版本列表失败", err instanceof ApiError ? err.message : undefined);
      } finally {
        setLoadingBatchReleases(false);
      }
    },
    [batchTag, toast],
  );

  const openBatchModal = useCallback(() => {
    setBatchResults(null);
    setBatchOpen(true);
    if (batchReleases.length === 0) {
      void loadBatchReleases(batchPrerelease);
    }
  }, [batchPrerelease, batchReleases.length, loadBatchReleases]);

  // Auto-open Install/Upgrade Core modal when arriving via ?installCore=1 from an empty node.
  useEffect(() => {
    if (typeof window === "undefined") return;
    const params = new URLSearchParams(window.location.search);
    if (params.get("installCore") === "1") {
      params.delete("installCore");
      const qs = params.toString();
      window.history.replaceState(null, "", `${window.location.pathname}${qs ? `?${qs}` : ""}`);
      openBatchModal();
    }
  }, [openBatchModal]);

  const anyMissingCore = useMemo(
    () => nodes.some((n) => n.online && !n.core_version),
    [nodes],
  );

  const clusterCoreVersions = useMemo(() => {
    const set = new Set<string>();
    for (const n of nodes) {
      if (n.core_version) set.add(normalizeVersion(n.core_version));
    }
    return Array.from(set);
  }, [nodes]);

  const hasCoreUpdate = useMemo(() => {
    if (!latestCoreTag || clusterCoreVersions.length === 0) return false;
    return clusterCoreVersions.some((v) => compareVersions(latestCoreTag, v) > 0);
  }, [latestCoreTag, clusterCoreVersions]);

  const outdatedAgentCount = useMemo(() => {
    if (!masterVersion) return 0;
    return nodes.filter(
      (n) => !n.is_local && n.online && normalizeVersion(n.agent_version) !== masterVersion,
    ).length;
  }, [nodes, masterVersion]);

  const totalInbounds = useMemo(
    () => nodes.reduce((acc, n) => acc + (n.inbound_count || 0), 0),
    [nodes],
  );

  const hasAnyInstalledCore = useMemo(
    () => nodes.some((n) => Boolean(n.core_version)),
    [nodes],
  );

  const primaryNodeId = useMemo(() => {
    const onlineLocal = nodes.find((n) => n.is_local);
    return onlineLocal?.id ?? nodes[0]?.id ?? 1;
  }, [nodes]);

  const showQuickStart = !loading && nodes.length > 0 && (!hasAnyInstalledCore || totalInbounds === 0);

  const handleUpgradeAgent = async (node: NodeView) => {
    setUpgradingAgentId(node.id);
    try {
      const res = await api.upgradeAgentNode(node.id);
      if (res.success) {
        toast.success(
          `已触发 ${node.name} 原地升级`,
          res.to_version
            ? `升级至 ${formatVersionTag(res.to_version)}，Agent 正在平滑重启并回连主控`
            : res.message,
        );
        window.setTimeout(() => void refreshNodes(), 3000);
        window.setTimeout(() => void refreshNodes(), 6500);
      } else {
        toast.error(`节点 ${node.name} 升级失败`, res.message);
      }
    } catch (err) {
      toast.error(
        `节点 ${node.name} 升级失败`,
        err instanceof ApiError ? err.message : undefined,
      );
    } finally {
      setUpgradingAgentId(null);
    }
  };

  const handleBatchUpgrade = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!batchTag.trim()) {
      toast.error("请选择或输入目标 sing-box 版本标签");
      return;
    }
    setUpgradingAll(true);
    setBatchResults(null);
    try {
      const res = await api.upgradeAllNodes({
        tag_name: batchTag.trim(),
        proxy_url: batchProxy.trim() || undefined,
      });
      const results = Array.isArray(res.results) ? res.results : [];
      setBatchResults(results);
      const okCount = results.filter((r) => r.result?.success).length;
      if (okCount === results.length && results.length > 0) {
        toast.success(`全集群 ${okCount} 个在线节点升级成功`);
      } else {
        toast.info(`集群升级完成：${okCount}/${results.length} 个节点成功`);
      }
      await refreshNodes();
    } catch (err) {
      toast.error("全集群升级请求失败", err instanceof ApiError ? err.message : undefined);
    } finally {
      setUpgradingAll(false);
    }
  };

  return (
    <div className="space-y-5">
      {/* Quick-Start Checklist (automatically hidden once core is installed & first inbound exists) */}
      {showQuickStart && (
        <div className="rounded-lg border border-accent/35 bg-accent-muted/35 px-4 py-3.5">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="flex items-center gap-2 text-xs font-semibold text-ink">
              <Rocket className="h-4 w-4 text-accent" />
              <span>快速开始 · 3 步完成首次部署</span>
            </div>
            <span className="text-[11px] text-ink-muted">完成后此引导自动隐藏</span>
          </div>

          <div className="mt-3 grid grid-cols-1 gap-2.5 md:grid-cols-3">
            <div className="flex items-center justify-between gap-2 rounded-md border border-hairline bg-surface px-3 py-2.5">
              <div className="flex min-w-0 items-center gap-2">
                {hasAnyInstalledCore ? (
                  <CheckCircle2 className="h-4 w-4 shrink-0 text-ok" />
                ) : (
                  <Circle className="h-4 w-4 shrink-0 text-accent" />
                )}
                <div className="min-w-0">
                  <div className="text-xs font-medium text-ink">1. 安装 sing-box 核心</div>
                  <div className="truncate text-[11px] text-ink-muted">
                    {hasAnyInstalledCore ? "核心已就绪" : "一键下载最新稳定版内核"}
                  </div>
                </div>
              </div>
              {!hasAnyInstalledCore && (
                <Button variant="primary" size="xs" onClick={openBatchModal}>
                  安装核心
                </Button>
              )}
            </div>

            <div className="flex items-center justify-between gap-2 rounded-md border border-hairline bg-surface px-3 py-2.5">
              <div className="flex min-w-0 items-center gap-2">
                {totalInbounds > 0 ? (
                  <CheckCircle2 className="h-4 w-4 shrink-0 text-ok" />
                ) : (
                  <Circle className="h-4 w-4 shrink-0 text-accent" />
                )}
                <div className="min-w-0">
                  <div className="text-xs font-medium text-ink">2. 创建首个代理入站</div>
                  <div className="truncate text-[11px] text-ink-muted">
                    {totalInbounds > 0 ? `已创建 ${totalInbounds} 条入站` : "推荐 VLESS Reality 或 Hysteria2"}
                  </div>
                </div>
              </div>
              {totalInbounds === 0 && (
                <Button
                  variant={hasAnyInstalledCore ? "primary" : "secondary"}
                  size="xs"
                  onClick={() => openNodeWorkspace(primaryNodeId)}
                >
                  去创建
                </Button>
              )}
            </div>

            <div className="flex items-center justify-between gap-2 rounded-md border border-hairline bg-surface px-3 py-2.5">
              <div className="flex min-w-0 items-center gap-2">
                <Circle className="h-4 w-4 shrink-0 text-ink-muted" />
                <div className="min-w-0">
                  <div className="text-xs font-medium text-ink">3. 获取订阅 / 推送 Sub-Store</div>
                  <div className="truncate text-[11px] text-ink-muted">复制直连订阅或推送完整规则</div>
                </div>
              </div>
              <Button variant="outline" size="xs" onClick={() => onNavigate("/subscriptions")}>
                前往分发
              </Button>
            </div>
          </div>
        </div>
      )}

      {/* Cluster Summary Strip */}
      <div className="grid grid-cols-2 divide-y divide-hairline overflow-hidden rounded-lg border border-hairline bg-surface sm:grid-cols-5 sm:divide-x sm:divide-y-0">
        <div className="px-4 py-3">
          <div className="text-[11px] text-ink-muted">在线节点 / 总节点</div>
          <div className="mt-1 font-mono text-lg font-semibold text-ink tabular-nums">
            <span className="text-ok">{summary.online}</span>
            <span className="mx-1 text-ink-muted">/</span>
            <span>{nodes.length}</span>
          </div>
        </div>
        <div className="px-4 py-3">
          <div className="text-[11px] text-ink-muted">集群实时下行汇总</div>
          <div className="mt-1 font-mono text-lg font-semibold text-accent tabular-nums">
            {formatSpeed(summary.totalDown)}
          </div>
        </div>
        <div className="px-4 py-3">
          <div className="text-[11px] text-ink-muted">集群实时上行汇总</div>
          <div className="mt-1 font-mono text-lg font-semibold text-uplink tabular-nums">
            {formatSpeed(summary.totalUp)}
          </div>
        </div>
        <div className="px-4 py-3">
          <div className="text-[11px] text-ink-muted">集群累计总流量</div>
          <div className="mt-1 font-mono text-lg font-semibold text-ink tabular-nums">
            {formatBytes(summary.totalUploadBytes + summary.totalDownloadBytes)}
          </div>
        </div>
        <div className="col-span-2 px-4 py-3 sm:col-span-1">
          <div className="text-[11px] text-ink-muted">集群活跃连接总数</div>
          <div className="mt-1 font-mono text-lg font-semibold text-ink tabular-nums">
            {summary.totalConns}
          </div>
        </div>
      </div>

      {/* Unified Cluster Version & One-Click Upgrade Strip */}
      <div className="grid grid-cols-1 gap-3 md:grid-cols-2">
        <div className="flex flex-wrap items-center justify-between gap-3 rounded-lg border border-hairline bg-surface px-4 py-3">
          <div className="flex min-w-0 items-center gap-2.5">
            <ShieldCheck className="h-4 w-4 shrink-0 text-accent" />
            <div className="min-w-0">
              <div className="flex flex-wrap items-center gap-2 text-xs font-medium text-ink">
                <span>面板与 Agent</span>
                <span className="font-mono text-ink-secondary">
                  {formatVersionTag(masterVersion) || "dev"}
                </span>
                {panelUpdate?.has_update && panelUpdate.latest_version ? (
                  <Badge tone="accent">↑ {formatVersionTag(panelUpdate.latest_version)} 可升级</Badge>
                ) : outdatedAgentCount > 0 ? (
                  <Badge tone="warn">{outdatedAgentCount} 个 Agent 版本落后</Badge>
                ) : (
                  <Badge tone="ok">版本同步</Badge>
                )}
              </div>
              <div className="mt-0.5 text-[11px] text-ink-muted">
                原地无感升级主面板与在线 Agent，无需登录 SSH
              </div>
            </div>
          </div>
          <Button
            variant={panelUpdate?.has_update ? "primary" : "outline"}
            size="xs"
            onClick={() => setPanelUpgradeOpen(true)}
          >
            <ArrowUpCircle className="h-3.5 w-3.5" />
            {panelUpdate?.has_update ? "立即升级面板" : "检查面板更新"}
          </Button>
        </div>

        <div className="flex flex-wrap items-center justify-between gap-3 rounded-lg border border-hairline bg-surface px-4 py-3">
          <div className="flex min-w-0 items-center gap-2.5">
            <Cpu className="h-4 w-4 shrink-0 text-accent" />
            <div className="min-w-0">
              <div className="flex flex-wrap items-center gap-2 text-xs font-medium text-ink">
                <span>sing-box 核心</span>
                <span className="font-mono text-ink-secondary">
                  {clusterCoreVersions.length === 0
                    ? "未安装"
                    : clusterCoreVersions.length === 1
                      ? `v${clusterCoreVersions[0]}`
                      : `${clusterCoreVersions.length} 个版本`}
                </span>
                {anyMissingCore ? (
                  <Badge tone="warn">有节点缺少核心</Badge>
                ) : hasCoreUpdate && latestCoreTag ? (
                  <Badge tone="accent">↑ {formatVersionTag(latestCoreTag)} 可升级</Badge>
                ) : clusterCoreVersions.length > 0 ? (
                  <Badge tone="ok">已是最新</Badge>
                ) : null}
              </div>
              <div className="mt-0.5 text-[11px] text-ink-muted">
                新接入的远端 VPS 将自动后台安装同版本内核
              </div>
            </div>
          </div>
          <Button
            variant={anyMissingCore || hasCoreUpdate ? "secondary" : "outline"}
            size="xs"
            disabled={summary.online === 0}
            onClick={openBatchModal}
          >
            <Download className="h-3.5 w-3.5" />
            {anyMissingCore ? "安装 / 升级核心" : "全集群升级核心"}
          </Button>
        </div>
      </div>

      {/* Central Fleet & Core Lifecycle Panel */}
      <Panel
        title="VPS 集群节点"
        description="在此统一管理节点信息、公网 IP、接入密钥与全集群 sing-box 核心版本；点击节点即可直接配置其入站与分流"
        actions={
          <div className="flex flex-wrap items-center gap-2">
            <Button
              variant="outline"
              size="sm"
              loading={refreshing || loading}
              onClick={() => void handleRefresh()}
            >
              <RefreshCw className="h-3.5 w-3.5" />
              刷新
            </Button>
            <Button variant="primary" size="sm" onClick={() => setAddOpen(true)}>
              <Plus className="h-3.5 w-3.5" />
              添加节点
            </Button>
          </div>
        }
        bodyClassName="p-0"
      >
        <div className="overflow-x-auto">
          <table className="w-full text-left text-xs">
            <thead className="border-b border-hairline bg-recessed text-ink-secondary">
              <tr>
                <th className="px-4 py-2.5 font-medium">节点与状态</th>
                <th className="px-3 py-2.5 font-medium">平台 / 版本 / 核心</th>
                <th className="px-3 py-2.5 font-medium">公网地址</th>
                <th className="px-3 py-2.5 text-right font-medium">实时速率与内存</th>
                <th className="px-3 py-2.5 text-right font-medium">累计流量</th>
                <th className="px-3 py-2.5 text-right font-medium">入站 / 连接</th>
                <th className="px-4 py-2.5 text-right font-medium">操作</th>
              </tr>
            </thead>
            <tbody className="divide-y divide-hairline">
              {nodes.length === 0 ? (
                <tr>
                  <td colSpan={7} className="px-4 py-12 text-center text-ink-muted">
                    {loading ? "正在加载集群节点..." : "未发现已注册节点"}
                  </td>
                </tr>
              ) : (
                nodes.map((node) => (
                  <tr key={node.id} className="hover:bg-surface-hover/60">
                    <td className="px-4 py-3">
                      <div className="flex flex-wrap items-center gap-2">
                        <StatusDot state={node.online ? "ok" : "idle"} />
                        <button
                          type="button"
                          onClick={() => openNodeWorkspace(node.id)}
                          className="font-mono text-sm font-semibold text-ink hover:text-accent hover:underline"
                        >
                          {node.name}
                        </button>
                        <Badge tone={node.is_local ? "accent" : "neutral"}>
                          {node.is_local ? "本机" : "远端"}
                        </Badge>
                      </div>
                      <div className="mt-1 flex flex-wrap items-center gap-x-3 gap-y-0.5 text-[11px] text-ink-muted">
                        {node.note && <span>{node.note}</span>}
                        {!node.online && node.last_seen_at && (
                          <span className="font-mono">
                            上次在线: {formatDateTime(node.last_seen_at)}
                          </span>
                        )}
                        {!node.online && !node.last_seen_at && (
                          <span>等待 Agent 首次回连</span>
                        )}
                      </div>
                    </td>

                    <td className="px-3 py-3 font-mono">
                      <Badge tone={node.core_running ? "ok" : !node.online && !node.last_seen_at ? "neutral" : node.core_version ? "neutral" : "warn"}>
                        {node.core_running
                          ? `sing-box ${node.core_version || "运行中"}`
                          : node.core_version
                            ? `已停止 (${node.core_version})`
                            : !node.online && !node.last_seen_at
                              ? "等待接入"
                              : node.online && !node.is_local
                                ? "自动安装中 / 未安装"
                                : "未安装核心"}
                      </Badge>
                      <div className="mt-1 text-[11px] text-ink-muted">
                        {node.os || "-"} / {node.arch || "-"}
                        {node.agent_version ? ` · v${node.agent_version.replace(/^v/, "")}` : ""}
                      </div>
                    </td>

                    <td className="px-3 py-3 font-mono text-[11px]">
                      <div className="text-ink">{node.public_ipv4 || "-"}</div>
                      {node.public_ipv6 && (
                        <div
                          className="mt-0.5 max-w-[170px] truncate text-ink-muted"
                          title={node.public_ipv6}
                        >
                          {node.public_ipv6}
                        </div>
                      )}
                    </td>

                    <td className="px-3 py-3 text-right font-mono tabular-nums">
                      <div className="text-accent">↓ {formatSpeed(node.down_speed)}</div>
                      <div className="text-uplink">↑ {formatSpeed(node.up_speed)}</div>
                      <div className="mt-0.5 text-[10px] text-ink-muted">
                        RAM: {formatBytes(node.mem_bytes)}
                      </div>
                    </td>

                    <td className="px-3 py-3 text-right font-mono tabular-nums">
                      <div className="font-semibold text-ink">
                        {formatBytes((node.total_upload || 0) + (node.total_download || 0))}
                      </div>
                      <div className="mt-0.5 text-[10px] text-ink-muted">
                        <span className="text-uplink">↑ {formatBytes(node.total_upload)}</span>
                        <span className="mx-1">/</span>
                        <span className="text-accent">↓ {formatBytes(node.total_download)}</span>
                      </div>
                    </td>

                    <td className="px-3 py-3 text-right font-mono tabular-nums">
                      <div className="text-ink">{node.inbound_count} 入站</div>
                      <div className="mt-0.5 text-[11px] text-ink-muted">
                        {node.active_connections} 活跃连接
                      </div>
                    </td>

                    <td className="px-4 py-3 text-right">
                      <div className="inline-flex flex-wrap items-center justify-end gap-1.5">
                        <Button
                          variant="primary"
                          size="xs"
                          onClick={() => openNodeWorkspace(node.id)}
                        >
                          管理业务
                          <ArrowUpRight className="h-3 w-3" />
                        </Button>

                        <Button
                          variant="outline"
                          size="xs"
                          onClick={() => openEditModal(node)}
                        >
                          <Edit3 className="h-3 w-3" />
                          编辑
                        </Button>

                        {!node.is_local && (
                          <>
                            {node.online &&
                              masterVersion &&
                              normalizeVersion(node.agent_version) !== masterVersion && (
                                <Button
                                  variant="secondary"
                                  size="xs"
                                  loading={upgradingAgentId === node.id}
                                  disabled={upgradingAgentId !== null}
                                  onClick={() => void handleUpgradeAgent(node)}
                                  title={`当前 Agent ${formatVersionTag(node.agent_version) || "未知"}，点击原地升级至最新版本`}
                                >
                                  <ArrowUpCircle className="h-3 w-3 text-accent" />
                                  升级 Agent
                                </Button>
                              )}

                            <Button
                              variant={!node.online && !node.last_seen_at ? "secondary" : "outline"}
                              size="xs"
                              onClick={() => setResetConfirmNode(node)}
                              title={
                                !node.online && !node.last_seen_at
                                  ? "生成 Agent 一键接入命令并在目标 VPS 执行"
                                  : "重置接入密钥并重新生成安装命令（旧连接会断开）"
                              }
                            >
                              {!node.online && !node.last_seen_at ? (
                                <>
                                  <Terminal className="h-3 w-3 text-accent" />
                                  获取接入命令
                                </>
                              ) : (
                                <>
                                  <KeyRound className="h-3 w-3 text-warn" />
                                  重置密钥
                                </>
                              )}
                            </Button>

                            {confirmDeleteNodeId === node.id ? (
                              <div className="inline-flex items-center gap-1 rounded border border-danger/45 bg-danger/10 px-2 py-0.5">
                                <span className="text-[11px] text-danger">确认删除？</span>
                                <Button
                                  variant="danger"
                                  size="xs"
                                  loading={deletingId === node.id}
                                  onClick={() => {
                                    setConfirmDeleteNodeId(null);
                                    void handleDeleteNode(node, false);
                                  }}
                                >
                                  确认
                                </Button>
                                <Button
                                  variant="ghost"
                                  size="xs"
                                  onClick={() => setConfirmDeleteNodeId(null)}
                                >
                                  取消
                                </Button>
                              </div>
                            ) : (
                              <Button
                                variant="danger"
                                size="xs"
                                loading={deletingId === node.id}
                                disabled={deletingId !== null}
                                onClick={() => setConfirmDeleteNodeId(node.id)}
                              >
                                <Trash2 className="h-3 w-3" />
                                删除
                              </Button>
                            )}
                          </>
                        )}
                      </div>
                    </td>
                  </tr>
                ))
              )}
            </tbody>
          </table>
        </div>
      </Panel>

      {/* Cluster-Wide Historical Traffic Trend & Rankings */}
      <TrafficHistoryPanel mode="cluster" />

      {/* Shared Add Node & Onboarding Command Modal */}
      <AddNodeModal
        open={addOpen}
        onClose={() => setAddOpen(false)}
        externalOnboarding={resetOnboarding}
        onCloseExternalOnboarding={() => setResetOnboarding(null)}
      />

      {/* Streamlined Edit Node Modal (Name, Public IP + Auto-Detect, Note) */}
      <Modal
        open={editTarget !== null}
        onClose={() => !savingEdit && setEditTarget(null)}
        title={`编辑节点 · ${editTarget?.name ?? ""}`}
        description="修改节点名称、公网连接 IP 或备注；日志级别与下载代理在「面板设置」全局统一控制"
        size="md"
        footer={
          <>
            <Button
              variant="ghost"
              size="sm"
              disabled={savingEdit}
              onClick={() => setEditTarget(null)}
            >
              取消
            </Button>
            <Button
              type="submit"
              form="edit-node-form"
              variant="primary"
              size="sm"
              loading={savingEdit}
            >
              保存修改
            </Button>
          </>
        }
      >
        <form id="edit-node-form" onSubmit={handleSaveEdit} className="space-y-4">
          <Field label="节点名称" htmlFor="node-edit-name">
            <Input
              id="node-edit-name"
              value={editName}
              onChange={(e) => setEditName(e.target.value)}
              className="font-mono"
              required
            />
          </Field>

          <Field
            label="公网 IPv4"
            htmlFor="node-edit-v4"
            hint="用于客户端节点订阅与复制链接的连接地址"
          >
            <div className="flex items-center gap-2">
              <Input
                id="node-edit-v4"
                value={editIpv4}
                onChange={(e) => setEditIpv4(e.target.value)}
                placeholder="自动上报或手动填写"
                className="flex-1 font-mono"
              />
              <Button
                type="button"
                variant="outline"
                size="md"
                loading={detectingIp}
                disabled={!editTarget?.online}
                onClick={() => void handleDetectNodeIp()}
                className="shrink-0"
                title={
                  editTarget?.online
                    ? "从该节点主动探测公网 IPv4 / IPv6"
                    : "节点离线时无法探测"
                }
              >
                <Radar className="h-3.5 w-3.5" />
                自动探测
              </Button>
            </div>
          </Field>

          <Field label="备注（可选）" htmlFor="node-edit-note">
            <Input
              id="node-edit-note"
              value={editNote}
              onChange={(e) => setEditNote(e.target.value)}
              placeholder="例如：新加坡线路 · 1C1G"
            />
          </Field>

          <Disclosure
            title="高级选项"
            summary={editIpv6.trim() ? `IPv6: ${editIpv6.trim()}` : "公网 IPv6 地址（可选）"}
          >
            <Field label="公网 IPv6" htmlFor="node-edit-v6">
              <Input
                id="node-edit-v6"
                value={editIpv6}
                onChange={(e) => setEditIpv6(e.target.value)}
                placeholder="留空自动上报"
                className="font-mono text-xs"
              />
            </Field>
          </Disclosure>
        </form>
      </Modal>

      {/* Reset Node Token / Get Onboarding Command Modal */}
      <Modal
        open={resetConfirmNode !== null}
        onClose={() => !resettingToken && setResetConfirmNode(null)}
        title={
          resetConfirmNode && !resetConfirmNode.online && !resetConfirmNode.last_seen_at
            ? "获取 Agent 接入命令"
            : "重置远程节点接入密钥"
        }
        description={`节点：${resetConfirmNode?.name ?? ""}`}
        size="md"
        footer={
          <>
            <Button
              variant="ghost"
              size="sm"
              disabled={resettingToken}
              onClick={() => setResetConfirmNode(null)}
            >
              取消
            </Button>
            <Button
              variant={
                resetConfirmNode && !resetConfirmNode.online && !resetConfirmNode.last_seen_at
                  ? "primary"
                  : "danger"
              }
              size="sm"
              loading={resettingToken}
              onClick={() => void handleConfirmResetToken()}
            >
              {resetConfirmNode && !resetConfirmNode.online && !resetConfirmNode.last_seen_at
                ? "生成接入命令"
                : "确认重置并生成新命令"}
            </Button>
          </>
        }
      >
        <p className="text-xs leading-relaxed text-ink-secondary">
          {resetConfirmNode && !resetConfirmNode.online && !resetConfirmNode.last_seen_at
            ? "该节点尚未接入过主控，点击下方按钮将为您重新生成一条 Agent 一键安装命令；在目标 VPS 执行后即可自动回连并安装 sing-box 核心。"
            : "重置密钥后，旧密钥将立即失效并断开当前 Agent 连接（节点本地运行的 sing-box 不受影响）。您需要在目标 VPS 上重新执行新生成的安装命令。"}
        </p>
      </Modal>

      <PanelUpgradeModal
        open={panelUpgradeOpen}
        onClose={() => setPanelUpgradeOpen(false)}
        initialCheck={panelUpdate}
        onCheckResult={(res) => {
          setPanelUpdate(res);
          writeCachedUpdateCheck(res);
        }}
      />

      {/* Force Delete Node Modal (HTTP 409) */}
      <Modal
        open={forceDeleteTarget !== null}
        onClose={() => setForceDeleteTarget(null)}
        title="节点下仍有入站或证书"
        description={forceDeleteTarget?.reason}
        size="md"
        footer={
          <>
            <Button variant="ghost" size="sm" onClick={() => setForceDeleteTarget(null)}>
              取消
            </Button>
            <Button
              variant="danger"
              size="sm"
              loading={deletingId === forceDeleteTarget?.node.id}
              onClick={() =>
                forceDeleteTarget && void handleDeleteNode(forceDeleteTarget.node, true)
              }
            >
              强制删除节点及其资源
            </Button>
          </>
        }
      >
        <p className="text-xs leading-relaxed text-ink-secondary">
          远程节点 <strong className="font-mono text-ink">{forceDeleteTarget?.node.name}</strong>{" "}
          仍关联有入站节点或托管证书。强制删除将断开 Agent 并从主控数据库中一并移除该节点的入站与证书记录。
        </p>
      </Modal>

      {/* Batch Cluster-Wide sing-box Upgrade Modal */}
      <Modal
        open={batchOpen}
        onClose={() => !upgradingAll && setBatchOpen(false)}
        title="全集群升级 sing-box 核心"
        description={`向当前全部 ${summary.online} 个在线节点并发下发原子升级（自动预检与失败回滚，默认继承主面板下载代理）`}
        size="lg"
        footer={
          <>
            <Button
              variant="ghost"
              size="sm"
              disabled={upgradingAll}
              onClick={() => setBatchOpen(false)}
            >
              关闭
            </Button>
            <Button
              type="submit"
              form="batch-upgrade-form"
              variant="primary"
              size="sm"
              loading={upgradingAll}
              disabled={summary.online === 0}
            >
              <Download className="h-3.5 w-3.5" />
              开始全集群升级 ({summary.online} 节点)
            </Button>
          </>
        }
      >
        <form id="batch-upgrade-form" onSubmit={handleBatchUpgrade} className="space-y-4">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="inline-flex rounded-md border border-hairline bg-recessed p-0.5 text-xs">
              <button
                type="button"
                onClick={() => {
                  setBatchPrerelease(false);
                  void loadBatchReleases(false);
                }}
                className={cn(
                  "rounded px-2.5 py-1 transition-colors",
                  !batchPrerelease
                    ? "bg-surface font-medium text-ink"
                    : "text-ink-muted hover:text-ink",
                )}
              >
                Stable 正式版
              </button>
              <button
                type="button"
                onClick={() => {
                  setBatchPrerelease(true);
                  void loadBatchReleases(true);
                }}
                className={cn(
                  "rounded px-2.5 py-1 transition-colors",
                  batchPrerelease
                    ? "bg-surface font-medium text-ink"
                    : "text-ink-muted hover:text-ink",
                )}
              >
                含 Pre-release
              </button>
            </div>

            <Button
              type="button"
              variant="outline"
              size="xs"
              loading={loadingBatchReleases}
              onClick={() => void loadBatchReleases(batchPrerelease)}
            >
              <RefreshCw className="h-3 w-3" />
              刷新版本列表
            </Button>
          </div>

          <Field label="目标 sing-box 版本" htmlFor="batch-tag">
            {batchReleases.length > 0 ? (
              <Select
                id="batch-tag"
                value={batchTag}
                onChange={(e) => setBatchTag(e.target.value)}
              >
                {batchReleases.map((rel) => (
                  <option key={rel.tag_name} value={rel.tag_name}>
                    {rel.tag_name} {rel.prerelease ? "(Pre-release)" : "(Stable)"}
                  </option>
                ))}
              </Select>
            ) : (
              <Input
                id="batch-tag"
                value={batchTag}
                onChange={(e) => setBatchTag(e.target.value)}
                placeholder="例如 v1.14.6"
                className="font-mono"
                required
              />
            )}
          </Field>

          <Disclosure
            title="高级选项"
            summary={batchProxy.trim() ? `临时代理: ${batchProxy.trim()}` : "默认继承面板设置的全局下载代理"}
          >
            <Field label="本次临时下载加速代理（可选）" htmlFor="batch-proxy">
              <Input
                id="batch-proxy"
                value={batchProxy}
                onChange={(e) => setBatchProxy(e.target.value)}
                placeholder="https://ghfast.top/"
                className="font-mono text-xs"
              />
            </Field>
          </Disclosure>

          {batchResults && (
            <div className="space-y-2 border-t border-hairline pt-4">
              <div className="text-xs font-medium text-ink">各节点升级结果</div>
              <div className="overflow-x-auto rounded-md border border-hairline">
                <table className="w-full text-left text-xs">
                  <thead className="border-b border-hairline bg-recessed text-ink-secondary">
                    <tr>
                      <th className="px-3 py-2 font-medium">节点</th>
                      <th className="px-3 py-2 font-medium">版本变更</th>
                      <th className="px-3 py-2 font-medium">结果</th>
                      <th className="px-3 py-2 font-medium">详情</th>
                    </tr>
                  </thead>
                  <tbody className="divide-y divide-hairline">
                    {batchResults.map((item) => {
                      const r = item.result;
                      return (
                        <tr key={item.node_id}>
                          <td className="px-3 py-2 font-mono font-medium text-ink">
                            {item.node_name}
                          </td>
                          <td className="px-3 py-2 font-mono text-ink-secondary">
                            {r?.from_version || "-"} → {r?.to_version || batchTag}
                          </td>
                          <td className="px-3 py-2">
                            {r?.success ? (
                              <Badge tone="ok">
                                <CheckCircle2 className="h-3 w-3" />
                                成功
                              </Badge>
                            ) : r?.rolled_back ? (
                              <Badge tone="warn">
                                <AlertTriangle className="h-3 w-3" />
                                已自动回滚
                              </Badge>
                            ) : (
                              <Badge tone="danger">
                                <XCircle className="h-3 w-3" />
                                失败
                              </Badge>
                            )}
                          </td>
                          <td className="px-3 py-2 text-ink-secondary">
                            <div>{r?.message || "-"}</div>
                            {r?.check_output && (
                              <pre className="mt-1 max-h-20 overflow-auto rounded bg-recessed p-1.5 font-mono text-[10px]">
                                {r.check_output}
                              </pre>
                            )}
                          </td>
                        </tr>
                      );
                    })}
                  </tbody>
                </table>
              </div>
            </div>
          )}
        </form>
      </Modal>
    </div>
  );
}
