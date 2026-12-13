import React, { useCallback, useEffect, useMemo, useState } from "react";
import {
  AlertTriangle,
  ArrowUpCircle,
  ArrowUpRight,
  CheckCircle2,
  Download,
  Edit3,
  KeyRound,
  Plus,
  Radar,
  RefreshCw,
  Trash2,
  XCircle,
} from "lucide-react";
import { api, ApiError } from "@/lib/api";
import { cn } from "@/lib/cn";
import { formatBytes, formatDateTime, formatSpeed } from "@/lib/format";
import { formatVersionTag, normalizeVersion } from "@/lib/version";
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
import type { AppRoute } from "@/components/AppShell";
import type {
  NodeUpgradeBatchItem,
  NodeView,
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

  const masterVersion = useMemo(() => {
    const localNode = nodes.find((n) => n.is_local);
    return normalizeVersion(status?.panel_version || localNode?.agent_version);
  }, [status?.panel_version, nodes]);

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
    for (const n of nodes) {
      if (n.online) online += 1;
      totalUp += n.up_speed || 0;
      totalDown += n.down_speed || 0;
      totalConns += n.active_connections || 0;
    }
    return { online, totalUp, totalDown, totalConns };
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
      {/* Cluster Summary Strip (2x2 on mobile, 4 cols on desktop) */}
      <div className="grid grid-cols-2 divide-y divide-hairline overflow-hidden rounded-lg border border-hairline bg-surface sm:grid-cols-4 sm:divide-x sm:divide-y-0">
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
          <div className="text-[11px] text-ink-muted">集群活跃连接总数</div>
          <div className="mt-1 font-mono text-lg font-semibold text-ink tabular-nums">
            {summary.totalConns}
          </div>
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
            <Button
              variant={anyMissingCore ? "primary" : "secondary"}
              size="sm"
              disabled={summary.online === 0}
              onClick={openBatchModal}
            >
              <Download className="h-3.5 w-3.5" />
              {anyMissingCore ? "安装 / 升级核心" : "全集群升级核心"}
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
                <th className="px-3 py-2.5 text-right font-medium">入站 / 连接</th>
                <th className="px-4 py-2.5 text-right font-medium">操作</th>
              </tr>
            </thead>
            <tbody className="divide-y divide-hairline">
              {nodes.length === 0 ? (
                <tr>
                  <td colSpan={6} className="px-4 py-12 text-center text-ink-muted">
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
                      <Badge tone={node.core_running ? "ok" : "neutral"}>
                        {node.core_running
                          ? `sing-box ${node.core_version || "运行中"}`
                          : node.core_version
                            ? `已停止 (${node.core_version})`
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
                              variant="outline"
                              size="xs"
                              onClick={() => setResetConfirmNode(node)}
                              title="重置接入密钥并重新生成安装命令（旧连接会断开）"
                            >
                              <KeyRound className="h-3 w-3 text-warn" />
                              重置密钥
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

      {/* Reset Node Token Confirm Modal */}
      <Modal
        open={resetConfirmNode !== null}
        onClose={() => !resettingToken && setResetConfirmNode(null)}
        title="重置远程节点接入密钥"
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
              variant="danger"
              size="sm"
              loading={resettingToken}
              onClick={() => void handleConfirmResetToken()}
            >
              确认重置并生成新命令
            </Button>
          </>
        }
      >
        <p className="text-xs leading-relaxed text-ink-secondary">
          重置密钥后，旧密钥将立即失效并断开当前 Agent 连接（节点本地运行的 sing-box 不受影响）。您需要在目标 VPS 上重新执行新生成的安装命令。
        </p>
      </Modal>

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
