import React, { useCallback, useEffect, useMemo, useState } from "react";
import {
  AlertTriangle,
  Check,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  CloudUpload,
  Copy,
  Edit3,
  Eye,
  ExternalLink,
  FileCode2,
  History,
  Layers,
  Plus,
  RefreshCw,
  Send,
  SlidersHorizontal,
  Trash2,
  XCircle,
} from "lucide-react";
import { api, ApiError } from "@/lib/api";
import { copyToClipboard } from "@/lib/clipboard";
import { cn } from "@/lib/cn";
import { formatDateTime } from "@/lib/format";
import { useToast } from "@/components/ui/Toast";
import {
  Badge,
  Button,
  Field,
  Input,
  Modal,
  Panel,
  Select,
  StatusDot,
  Switch,
  Textarea,
} from "@/components/ui/primitives";
import type {
  FinalPolicyMode,
  MemberItem,
  ProfileRulesConfig,
  SubFormat,
  SubStoreMode,
  SyncHistoryItem,
  SyncMergeMode,
  SyncProfilePreviewResponse,
  SyncTargetConfig,
  SyncTargetItem,
  SyncTargetType,
} from "@/types/api";

const TARGET_TYPE_META: Record<
  SyncTargetType,
  { label: string; tone: "accent" | "ok" | "uplink" }
> = {
  github_gist: { label: "GitHub Gist", tone: "accent" },
  github_repo: { label: "GitHub Repo", tone: "ok" },
  sub_store: { label: "Sub-Store API", tone: "uplink" },
};

const FORMAT_BADGE_LABELS: Record<SubFormat, string> = {
  loon: "Loon .conf",
  clash: "Clash",
  singbox: "sing-box",
  uri: "URI",
  base64: "Base64",
};

const RULE_TOGGLE_ITEMS: {
  key: keyof Pick<
    ProfileRulesConfig,
    | "enable_group_by_node"
    | "enable_ai"
    | "enable_streaming"
    | "enable_telegram"
    | "enable_apple"
    | "enable_adblock"
    | "enable_cn_direct"
  >;
  label: string;
  desc: string;
}[] = [
  { key: "enable_group_by_node", label: "按 VPS 自动分组", desc: "按节点机房自动生成测速策略组" },
  { key: "enable_ai", label: "AI 服务分流", desc: "OpenAI / Claude / Gemini 独立组" },
  { key: "enable_streaming", label: "流媒体分流", desc: "YouTube / Netflix / Disney+" },
  { key: "enable_telegram", label: "Telegram 分流", desc: "Telegram 专用策略组" },
  { key: "enable_apple", label: "Apple 直连组", desc: "Apple 服务默认直连可切换" },
  { key: "enable_adblock", label: "广告拦截", desc: "轻量广告与追踪域名拦截" },
  { key: "enable_cn_direct", label: "国内与局域网直连", desc: "LAN + ChinaMax / GeoIP CN 直连" },
];

function defaultProfileRules(): ProfileRulesConfig {
  return {
    enable_group_by_node: true,
    enable_ai: true,
    enable_streaming: true,
    enable_telegram: true,
    enable_apple: true,
    enable_adblock: true,
    enable_cn_direct: true,
    final_policy: "proxy",
    custom_rules: "",
    custom_template: "",
    custom_template_url: "",
  };
}

function hydrateProfileRules(raw?: ProfileRulesConfig): ProfileRulesConfig {
  const base = defaultProfileRules();
  if (!raw) return base;
  return {
    enable_group_by_node: raw.enable_group_by_node ?? base.enable_group_by_node,
    enable_ai: raw.enable_ai ?? base.enable_ai,
    enable_streaming: raw.enable_streaming ?? base.enable_streaming,
    enable_telegram: raw.enable_telegram ?? base.enable_telegram,
    enable_apple: raw.enable_apple ?? base.enable_apple,
    enable_adblock: raw.enable_adblock ?? base.enable_adblock,
    enable_cn_direct: raw.enable_cn_direct ?? base.enable_cn_direct,
    final_policy: raw.final_policy === "direct" ? "direct" : "proxy",
    custom_rules: raw.custom_rules || "",
    custom_template: raw.custom_template || "",
    custom_template_url: raw.custom_template_url || "",
  };
}

function cleanProfileRules(rules: ProfileRulesConfig): ProfileRulesConfig {
  const customRules = (rules.custom_rules || "").trim();
  const customTemplate = (rules.custom_template || "").trim();
  const customTemplateUrl = (rules.custom_template_url || "").trim();
  return {
    enable_group_by_node: rules.enable_group_by_node,
    enable_ai: rules.enable_ai,
    enable_streaming: rules.enable_streaming,
    enable_telegram: rules.enable_telegram,
    enable_apple: rules.enable_apple,
    enable_adblock: rules.enable_adblock,
    enable_cn_direct: rules.enable_cn_direct,
    final_policy: rules.final_policy === "direct" ? "direct" : "proxy",
    ...(customRules ? { custom_rules: customRules } : {}),
    ...(customTemplate ? { custom_template: customTemplate } : {}),
    ...(customTemplateUrl ? { custom_template_url: customTemplateUrl } : {}),
  };
}

function isFullProfileFormat(fmt: SubFormat): boolean {
  return fmt === "loon" || fmt === "clash" || fmt === "singbox";
}

export function RemoteSyncTab() {
  const toast = useToast();
  const [targets, setTargets] = useState<SyncTargetItem[]>([]);
  const [history, setHistory] = useState<SyncHistoryItem[]>([]);
  const [members, setMembers] = useState<MemberItem[]>([]);
  const [loading, setLoading] = useState(true);
  const [pushingId, setPushingId] = useState<number | null>(null);
  const [pushingAll, setPushingAll] = useState(false);
  const [busyId, setBusyId] = useState<number | null>(null);
  const [confirmDeleteId, setConfirmDeleteId] = useState<number | null>(null);
  const [copiedKey, setCopiedKey] = useState<string | null>(null);

  // Add/Edit Modal
  const [modalOpen, setModalOpen] = useState(false);
  const [editing, setEditing] = useState<SyncTargetItem | null>(null);
  const [name, setName] = useState("");
  const [type, setType] = useState<SyncTargetType>("sub_store");
  const [memberId, setMemberId] = useState<string>("");
  const [format, setFormat] = useState<SubFormat>("loon");
  const [mergeMode, setMergeMode] = useState<SyncMergeMode>("merge_by_instance");
  const [autoPush, setAutoPush] = useState(true);
  const [enabled, setEnabled] = useState(true);
  const [token, setToken] = useState("");
  const [gistId, setGistId] = useState("");
  const [repo, setRepo] = useState("");
  const [branch, setBranch] = useState("main");
  const [filePath, setFilePath] = useState("sbox-nodes.txt");
  const [subStoreUrl, setSubStoreUrl] = useState("");
  const [subStoreName, setSubStoreName] = useState("");
  const [subStoreMode, setSubStoreMode] = useState<SubStoreMode>("file");
  const [profileRules, setProfileRules] = useState<ProfileRulesConfig>(() =>
    defaultProfileRules(),
  );
  const [showCustomSection, setShowCustomSection] = useState(false);
  const [proxyUrl, setProxyUrl] = useState("");
  const [saving, setSaving] = useState(false);

  // Profile Preview state inside modal
  const [previewLoading, setPreviewLoading] = useState(false);
  const [previewResult, setPreviewResult] = useState<SyncProfilePreviewResponse | null>(null);
  const [previewError, setPreviewError] = useState<string | null>(null);

  const loadAll = useCallback(async () => {
    setLoading(true);
    try {
      const [tRes, hRes, mRes] = await Promise.all([
        api.listSyncTargets(),
        api.listSyncHistory(50).catch(() => ({ history: [] })),
        api.listMembers().catch(() => ({ members: [] })),
      ]);
      setTargets(Array.isArray(tRes.targets) ? tRes.targets : []);
      setHistory(Array.isArray(hRes.history) ? hRes.history : []);
      setMembers(Array.isArray(mRes.members) ? mRes.members : []);
    } catch (err) {
      toast.error("加载远端同步目标失败", err instanceof ApiError ? err.message : undefined);
    } finally {
      setLoading(false);
    }
  }, [toast]);

  useEffect(() => {
    void loadAll();
  }, [loadAll]);

  const memberMap = useMemo(() => {
    const map = new Map<number, MemberItem>();
    for (const m of members) map.set(m.id, m);
    return map;
  }, [members]);

  const copyValue = async (key: string, val: string, label: string) => {
    if (!val) return;
    const ok = await copyToClipboard(val);
    if (ok) {
      setCopiedKey(key);
      toast.info(`已复制${label}`);
      window.setTimeout(() => setCopiedKey(null), 1600);
    } else {
      toast.error("复制失败");
    }
  };

  const openCreateModal = () => {
    setEditing(null);
    setName("");
    setType("sub_store");
    setSubStoreMode("file");
    setMemberId(members[0] ? String(members[0].id) : "");
    setFormat("loon");
    setMergeMode("merge_by_instance");
    setAutoPush(true);
    setEnabled(true);
    setToken("");
    setGistId("");
    setRepo("");
    setBranch("main");
    setFilePath("sbox-nodes.txt");
    setSubStoreUrl("");
    setSubStoreName("");
    setProfileRules(defaultProfileRules());
    setShowCustomSection(false);
    setProxyUrl("");
    setPreviewResult(null);
    setPreviewError(null);
    setModalOpen(true);
  };

  const openEditModal = (t: SyncTargetItem) => {
    const mode: SubStoreMode = t.config?.sub_store_mode === "file" ? "file" : "sub";
    const hydratedRules = hydrateProfileRules(t.config?.profile_rules);
    const hasCustom = Boolean(
      hydratedRules.custom_rules ||
        hydratedRules.custom_template ||
        hydratedRules.custom_template_url,
    );

    setEditing(t);
    setName(t.name);
    setType(t.type);
    setSubStoreMode(mode);
    setMemberId(String(t.member_id || ""));
    setFormat(
      t.format ||
        (t.type === "sub_store" ? (mode === "file" ? "loon" : "clash") : "base64"),
    );
    setMergeMode(t.merge_mode || "replace");
    setAutoPush(t.auto_push !== false);
    setEnabled(t.enabled);
    setToken(""); // Blank preserves stored secret on backend
    setGistId(t.config?.gist_id || "");
    setRepo(t.config?.repo || "");
    setBranch(t.config?.branch || "main");
    setFilePath(t.config?.file_path || "sbox-nodes.txt");
    setSubStoreUrl(t.config?.sub_store_url || "");
    setSubStoreName(t.config?.sub_store_name || "");
    setProfileRules(hydratedRules);
    setShowCustomSection(hasCustom);
    setProxyUrl(t.config?.proxy_url || "");
    setPreviewResult(null);
    setPreviewError(null);
    setModalOpen(true);
  };

  const handleTypeChange = (nextType: SyncTargetType) => {
    setType(nextType);
    setPreviewResult(null);
    setPreviewError(null);
    if (nextType === "sub_store") {
      setSubStoreMode("file");
      setFormat("loon");
    }
  };

  const handleSubStoreModeChange = (nextMode: SubStoreMode) => {
    if (nextMode === subStoreMode) return;
    setSubStoreMode(nextMode);
    setPreviewResult(null);
    setPreviewError(null);
    if (nextMode === "file") {
      setFormat("loon");
    } else {
      setFormat("clash");
    }
  };

  const patchRules = (patch: Partial<ProfileRulesConfig>) => {
    setProfileRules((prev) => ({ ...prev, ...patch }));
  };

  const showRulesPanel =
    (type === "sub_store" && subStoreMode === "file") ||
    (type !== "sub_store" && isFullProfileFormat(format));

  const canMergeByInstance =
    type !== "sub_store" && (format === "uri" || format === "base64");

  const hasCustomRulesOrTemplate = Boolean(
    (profileRules.custom_rules || "").trim() ||
      (profileRules.custom_template || "").trim() ||
      (profileRules.custom_template_url || "").trim(),
  );

  const handlePreviewProfile = async () => {
    const parsedMemberId = Number.parseInt(memberId, 10);
    if (!parsedMemberId) {
      toast.error("请先选择绑定订阅成员");
      return;
    }
    const effectiveFormat: SubFormat = isFullProfileFormat(format) ? format : "loon";
    setPreviewLoading(true);
    setPreviewError(null);
    try {
      const res = await api.previewSyncProfile({
        member_id: parsedMemberId,
        format: effectiveFormat,
        profile_rules: cleanProfileRules(profileRules),
        proxy_url: proxyUrl.trim() || undefined,
      });
      setPreviewResult(res);
    } catch (err) {
      const msg = err instanceof ApiError ? err.message : "预览完整配置失败";
      setPreviewError(msg);
      toast.error("预览完整配置失败", msg);
    } finally {
      setPreviewLoading(false);
    }
  };

  const handleSave = async (e: React.FormEvent) => {
    e.preventDefault();
    const parsedMemberId = Number.parseInt(memberId, 10);
    if (!name.trim() || !parsedMemberId) {
      toast.error("请填写目标名称并选择要同步的成员");
      return;
    }

    const effectiveFormat: SubFormat =
      type === "sub_store" && subStoreMode === "file" && !isFullProfileFormat(format)
        ? "loon"
        : format;

    const config: SyncTargetConfig = {
      proxy_url: proxyUrl.trim() || undefined,
    };
    if (token.trim()) {
      config.token = token.trim();
    }
    if (type === "github_gist") {
      if (!gistId.trim()) {
        toast.error("请输入 GitHub Gist ID");
        return;
      }
      config.gist_id = gistId.trim();
      config.file_path = filePath.trim() || "sbox-nodes.txt";
    } else if (type === "github_repo") {
      if (!repo.trim()) {
        toast.error("请输入 GitHub 仓库名（如 owner/repo）");
        return;
      }
      config.repo = repo.trim();
      config.branch = branch.trim() || "main";
      config.file_path = filePath.trim() || "sbox-nodes.txt";
    } else if (type === "sub_store") {
      if (!subStoreUrl.trim()) {
        toast.error("请输入 Sub-Store 后端地址");
        return;
      }
      config.sub_store_url = subStoreUrl.trim();
      config.sub_store_name = subStoreName.trim() || undefined;
      config.sub_store_mode = subStoreMode;
    }

    if (showRulesPanel) {
      config.profile_rules = cleanProfileRules(profileRules);
    }

    const effectiveMerge: SyncMergeMode =
      type !== "sub_store" && (effectiveFormat === "uri" || effectiveFormat === "base64")
        ? mergeMode
        : "replace";

    setSaving(true);
    try {
      const payload = {
        name: name.trim(),
        enabled,
        type,
        member_id: parsedMemberId,
        format: effectiveFormat,
        merge_mode: effectiveMerge,
        auto_push: autoPush,
        config,
      };
      if (editing) {
        await api.updateSyncTarget(editing.id, payload);
        toast.success("同步目标已更新", name.trim());
      } else {
        await api.createSyncTarget(payload);
        toast.success("已添加远端同步目标", name.trim());
      }
      setModalOpen(false);
      await loadAll();
    } catch (err) {
      toast.error(
        editing ? "更新同步目标失败" : "创建同步目标失败",
        err instanceof ApiError ? err.message : undefined,
      );
    } finally {
      setSaving(false);
    }
  };

  const handleToggle = async (t: SyncTargetItem) => {
    setBusyId(t.id);
    try {
      await api.updateSyncTarget(t.id, {
        name: t.name,
        enabled: !t.enabled,
        type: t.type,
        member_id: t.member_id,
        format: t.format,
        merge_mode: t.merge_mode,
        auto_push: t.auto_push,
        config: t.config || {},
      });
      toast.success(!t.enabled ? `已启用同步目标 ${t.name}` : `已停用同步目标 ${t.name}`);
      await loadAll();
    } catch (err) {
      toast.error("切换状态失败", err instanceof ApiError ? err.message : undefined);
    } finally {
      setBusyId(null);
    }
  };

  const handlePushOne = async (t: SyncTargetItem) => {
    setPushingId(t.id);
    try {
      const res = await api.pushSyncTarget(t.id);
      if (res.result?.success) {
        toast.success(
          `推送成功：${t.name}`,
          `共同步 ${res.result.node_count} 条节点 (HTTP ${res.result.http_status})`,
        );
      } else {
        toast.error(`推送失败：${t.name}`, res.result?.message);
      }
      await loadAll();
    } catch (err) {
      toast.error("推送失败", err instanceof ApiError ? err.message : undefined);
    } finally {
      setPushingId(null);
    }
  };

  const handlePushAll = async () => {
    setPushingAll(true);
    try {
      const res = await api.pushAllSyncTargets();
      const results = Array.isArray(res.results) ? res.results : [];
      const ok = results.filter((r) => r.result?.success).length;
      if (results.length === 0) {
        toast.info("没有已启用的同步目标");
      } else if (ok === results.length) {
        toast.success(`全部 ${ok} 个远端目标推送成功`);
      } else {
        toast.info(`批量推送完成：${ok}/${results.length} 成功`);
      }
      await loadAll();
    } catch (err) {
      toast.error("批量推送失败", err instanceof ApiError ? err.message : undefined);
    } finally {
      setPushingAll(false);
    }
  };

  const handleDelete = async (t: SyncTargetItem) => {
    setBusyId(t.id);
    try {
      await api.deleteSyncTarget(t.id);
      setConfirmDeleteId(null);
      toast.success("已删除同步目标", t.name);
      await loadAll();
    } catch (err) {
      toast.error("删除同步目标失败", err instanceof ApiError ? err.message : undefined);
    } finally {
      setBusyId(null);
    }
  };

  return (
    <div className="space-y-5">
      {/* Sync Targets Panel */}
      <Panel
        title="远端主动推送目标 (Sub-Store / GitHub Gist / Repo)"
        description="支持 Sub-Store 完整带规则配置文件 (/api/files) 与纯节点 (/api/subs)，以及变更后 3 秒防抖自动推送"
        actions={
          <div className="flex flex-wrap items-center gap-2">
            <Button
              variant="outline"
              size="sm"
              loading={loading}
              onClick={() => void loadAll()}
            >
              <RefreshCw className="h-3.5 w-3.5" />
              刷新
            </Button>
            <Button
              variant="secondary"
              size="sm"
              loading={pushingAll}
              disabled={targets.filter((t) => t.enabled).length === 0 || pushingAll}
              onClick={() => void handlePushAll()}
            >
              <CloudUpload className="h-3.5 w-3.5" />
              全部立即推送
            </Button>
            <Button
              variant="primary"
              size="sm"
              disabled={members.length === 0}
              onClick={openCreateModal}
            >
              <Plus className="h-3.5 w-3.5" />
              新增同步目标
            </Button>
          </div>
        }
        bodyClassName="p-0"
      >
        <div className="overflow-x-auto">
          <table className="w-full text-left text-xs">
            <thead className="border-b border-hairline bg-recessed text-ink-secondary">
              <tr>
                <th className="px-4 py-2.5 font-medium">启停与目标名称</th>
                <th className="px-3 py-2.5 font-medium">类型 / 绑定成员 / 格式</th>
                <th className="px-3 py-2.5 font-medium">同步策略与订阅地址</th>
                <th className="px-3 py-2.5 font-medium">最近推送状态</th>
                <th className="px-4 py-2.5 text-right font-medium">操作</th>
              </tr>
            </thead>
            <tbody className="divide-y divide-hairline">
              {loading && targets.length === 0 ? (
                <tr>
                  <td colSpan={5} className="px-4 py-10 text-center text-ink-muted">
                    正在加载同步目标...
                  </td>
                </tr>
              ) : targets.length === 0 ? (
                <tr>
                  <td colSpan={5} className="px-4 py-10 text-center text-ink-muted">
                    尚未配置远端推送目标。添加 Sub-Store 后端或私有 GitHub Gist / 仓库后，节点变更将在 3 秒防抖后自动同步。
                  </td>
                </tr>
              ) : (
                targets.map((t) => {
                  const meta = TARGET_TYPE_META[t.type] ?? {
                    label: t.type,
                    tone: "accent" as const,
                  };
                  const boundMember = memberMap.get(t.member_id);
                  const isPushing = pushingId === t.id;
                  const isBusy = busyId === t.id;
                  const isSubStoreFile =
                    t.type === "sub_store" && t.config?.sub_store_mode === "file";
                  const formatLabel = FORMAT_BADGE_LABELS[t.format] ?? t.format.toUpperCase();
                  const copyUrlKey = `remote-url-${t.id}`;

                  return (
                    <tr
                      key={t.id}
                      className={cn(
                        "hover:bg-surface-hover/60",
                        !t.enabled && "opacity-65",
                      )}
                    >
                      <td className="px-4 py-3">
                        <div className="flex items-center gap-3">
                          <Switch
                            checked={t.enabled}
                            disabled={isBusy || isPushing}
                            onChange={() => void handleToggle(t)}
                            label={`切换同步目标 ${t.name}`}
                          />
                          <div>
                            <div className="flex items-center gap-2">
                              <StatusDot state={t.enabled ? "ok" : "idle"} />
                              <span className="font-medium text-ink">{t.name}</span>
                            </div>
                            <div className="mt-0.5 font-mono text-[11px] text-ink-muted">
                              {t.type === "github_gist"
                                ? `Gist: ${t.config?.gist_id || "-"} / ${t.config?.file_path || "sbox-nodes.txt"}`
                                : t.type === "github_repo"
                                  ? `${t.config?.repo || "-"}@${t.config?.branch || "main"}:${t.config?.file_path || "sbox-nodes.txt"}`
                                  : `${t.config?.sub_store_url || "-"} (${t.config?.sub_store_name || "auto"})`}
                            </div>
                          </div>
                        </div>
                      </td>

                      <td className="px-3 py-3">
                        <div className="flex flex-wrap items-center gap-1.5">
                          <Badge tone={meta.tone}>{meta.label}</Badge>
                          {t.type === "sub_store" && (
                            <Badge tone={isSubStoreFile ? "accent" : "neutral"}>
                              {isSubStoreFile ? "带规则文件 (/api/files)" : "纯节点 (/api/subs)"}
                            </Badge>
                          )}
                          <Badge tone="neutral" className="font-mono">
                            {boundMember?.name || `成员 #${t.member_id}`}
                          </Badge>
                          <Badge tone="neutral" className="font-mono">
                            {formatLabel}
                          </Badge>
                        </div>
                      </td>

                      <td className="px-3 py-3">
                        <div className="flex flex-wrap items-center gap-1.5">
                          {t.type !== "sub_store" && (
                            <Badge
                              tone={t.merge_mode === "merge_by_instance" ? "ok" : "neutral"}
                            >
                              {t.merge_mode === "merge_by_instance"
                                ? "按实例无损合并"
                                : "整文件覆盖"}
                            </Badge>
                          )}
                          {t.auto_push && <Badge tone="accent">变更自动推送</Badge>}
                        </div>
                        {t.last_remote_url && (
                          <div className="mt-1.5 flex flex-wrap items-center gap-1.5">
                            <a
                              href={t.last_remote_url}
                              target="_blank"
                              rel="noreferrer"
                              className="inline-flex max-w-[230px] items-center gap-1 truncate font-mono text-[11px] text-accent hover:underline"
                              title={t.last_remote_url}
                            >
                              <ExternalLink className="h-3 w-3 shrink-0" />
                              <span className="truncate">{t.last_remote_url}</span>
                            </a>
                            <button
                              type="button"
                              onClick={() =>
                                void copyValue(copyUrlKey, t.last_remote_url!, "订阅链接")
                              }
                              className="inline-flex items-center gap-1 rounded border border-hairline bg-recessed px-1.5 py-0.5 text-[10px] font-medium text-ink-secondary transition-colors hover:border-accent/50 hover:text-accent"
                              title="复制远端订阅链接"
                            >
                              {copiedKey === copyUrlKey ? (
                                <Check className="h-2.5 w-2.5 text-ok" />
                              ) : (
                                <Copy className="h-2.5 w-2.5" />
                              )}
                              <span>{copiedKey === copyUrlKey ? "已复制" : "复制订阅链接"}</span>
                            </button>
                          </div>
                        )}
                      </td>

                      <td className="px-3 py-3">
                        <div className="flex items-center gap-1.5">
                          {t.last_status === "ok" || t.last_status === "success" ? (
                            <Badge tone="ok">
                              <CheckCircle2 className="h-3 w-3" />
                              成功
                            </Badge>
                          ) : t.last_error || t.last_status === "error" || t.last_status === "failed" ? (
                            <Badge tone="danger">
                              <XCircle className="h-3 w-3" />
                              失败
                            </Badge>
                          ) : (
                            <Badge tone="neutral">未推送</Badge>
                          )}
                          {t.last_pushed_at && (
                            <span className="font-mono text-[10px] text-ink-muted tabular-nums">
                              {formatDateTime(t.last_pushed_at)}
                            </span>
                          )}
                        </div>
                        {t.last_error && (
                          <div
                            className="mt-1 flex max-w-[220px] items-center gap-1 text-[11px] text-danger"
                            title={t.last_error}
                          >
                            <AlertTriangle className="h-3 w-3 shrink-0" />
                            <span className="truncate">{t.last_error}</span>
                          </div>
                        )}
                      </td>

                      <td className="px-4 py-3 text-right">
                        <div className="inline-flex flex-wrap items-center justify-end gap-1.5">
                          <Button
                            variant="secondary"
                            size="xs"
                            loading={isPushing}
                            disabled={isBusy || isPushing}
                            onClick={() => void handlePushOne(t)}
                          >
                            <Send className="h-3 w-3" />
                            立即推送
                          </Button>
                          <Button
                            variant="outline"
                            size="xs"
                            disabled={isBusy || isPushing}
                            onClick={() => openEditModal(t)}
                          >
                            <Edit3 className="h-3 w-3" />
                            编辑
                          </Button>
                          {confirmDeleteId === t.id ? (
                            <div className="inline-flex items-center gap-1 rounded border border-danger/45 bg-danger/10 px-2 py-0.5">
                              <span className="text-[11px] text-danger">删除？</span>
                              <Button
                                variant="danger"
                                size="xs"
                                loading={isBusy}
                                onClick={() => void handleDelete(t)}
                              >
                                确认
                              </Button>
                              <Button
                                variant="ghost"
                                size="xs"
                                onClick={() => setConfirmDeleteId(null)}
                              >
                                取消
                              </Button>
                            </div>
                          ) : (
                            <Button
                              variant="danger"
                              size="xs"
                              disabled={isBusy || isPushing}
                              onClick={() => setConfirmDeleteId(t.id)}
                            >
                              <Trash2 className="h-3 w-3" />
                              删除
                            </Button>
                          )}
                        </div>
                      </td>
                    </tr>
                  );
                })
              )}
            </tbody>
          </table>
        </div>
      </Panel>

      {/* Push History Table */}
      <Panel
        title={
          <span className="flex items-center gap-2">
            <History className="h-4 w-4 text-ink-muted" />
            <span>最近推送历史记录</span>
          </span>
        }
        description="自动保留最近 200 条主动推送与防抖自动同步日志"
        bodyClassName="p-0"
      >
        <div className="overflow-x-auto">
          <table className="w-full text-left text-xs">
            <thead className="border-b border-hairline bg-recessed text-ink-secondary">
              <tr>
                <th className="px-4 py-2 font-medium">时间</th>
                <th className="px-3 py-2 font-medium">目标名称</th>
                <th className="px-3 py-2 font-medium">状态 / HTTP</th>
                <th className="px-3 py-2 text-right font-medium">节点数</th>
                <th className="px-4 py-2 font-medium">消息详情</th>
              </tr>
            </thead>
            <tbody className="divide-y divide-hairline">
              {history.length === 0 ? (
                <tr>
                  <td colSpan={5} className="px-4 py-8 text-center text-ink-muted">
                    暂无推送历史记录
                  </td>
                </tr>
              ) : (
                history.map((h) => (
                  <tr key={h.id} className="hover:bg-surface-hover/50">
                    <td className="px-4 py-2 font-mono text-[11px] text-ink-muted tabular-nums">
                      {formatDateTime(h.created_at)}
                    </td>
                    <td className="px-3 py-2 font-medium text-ink">{h.target_name}</td>
                    <td className="px-3 py-2">
                      <div className="flex items-center gap-1.5">
                        <Badge tone={h.success ? "ok" : "danger"}>
                          {h.success ? "成功" : "失败"}
                        </Badge>
                        {h.http_status > 0 && (
                          <span className="font-mono text-[11px] text-ink-muted">
                            HTTP {h.http_status}
                          </span>
                        )}
                      </div>
                    </td>
                    <td className="px-3 py-2 text-right font-mono tabular-nums text-ink">
                      {h.node_count}
                    </td>
                    <td className="px-4 py-2 text-ink-secondary">{h.message || "-"}</td>
                  </tr>
                ))
              )}
            </tbody>
          </table>
        </div>
      </Panel>

      {/* Add/Edit Sync Target Modal */}
      <Modal
        open={modalOpen}
        onClose={() => !saving && setModalOpen(false)}
        title={editing ? `编辑同步目标：${editing.name}` : "新增远端推送同步目标"}
        description="支持推送至 Sub-Store（带完整分流规则配置文件或纯节点）、GitHub Gist 或私有仓库"
        size="xl"
        footer={
          <>
            <Button
              variant="ghost"
              size="sm"
              disabled={saving}
              onClick={() => setModalOpen(false)}
            >
              取消
            </Button>
            <Button
              type="submit"
              form="sync-target-form"
              variant="primary"
              size="sm"
              loading={saving}
            >
              {editing ? "保存修改" : "创建目标"}
            </Button>
          </>
        }
      >
        <form id="sync-target-form" onSubmit={handleSave} className="space-y-4">
          <div className="grid gap-3.5 sm:grid-cols-2">
            <Field label="目标名称" htmlFor="st-name">
              <Input
                id="st-name"
                value={name}
                onChange={(e) => setName(e.target.value)}
                placeholder="例如：Loon 完整订阅配置"
                required
              />
            </Field>
            <Field label="同步目标类型" htmlFor="st-type">
              <Select
                id="st-type"
                value={type}
                onChange={(e) => handleTypeChange(e.target.value as SyncTargetType)}
              >
                <option value="sub_store">Sub-Store 后端 API</option>
                <option value="github_gist">GitHub Gist</option>
                <option value="github_repo">GitHub 私有仓库</option>
              </Select>
            </Field>
          </div>

          {/* Sub-Store Push Mode Selector */}
          {type === "sub_store" && (
            <div className="space-y-2">
              <div className="text-xs font-medium text-ink-secondary">Sub-Store 推送模式</div>
              <div className="grid gap-2.5 sm:grid-cols-2">
                <button
                  type="button"
                  onClick={() => handleSubStoreModeChange("file")}
                  className={cn(
                    "flex items-start gap-2.5 rounded-md border p-3 text-left transition-colors",
                    subStoreMode === "file"
                      ? "border-accent bg-accent-muted/70"
                      : "border-hairline bg-recessed hover:border-hairline-strong",
                  )}
                >
                  <FileCode2
                    className={cn(
                      "mt-0.5 h-4 w-4 shrink-0",
                      subStoreMode === "file" ? "text-accent" : "text-ink-muted",
                    )}
                  />
                  <div className="min-w-0">
                    <div className="flex flex-wrap items-center gap-1.5 text-xs font-semibold text-ink">
                      <span>完整带规则配置 (/api/files)</span>
                      <Badge tone="accent">推荐</Badge>
                    </div>
                    <p className="mt-1 text-[11px] leading-relaxed text-ink-secondary">
                      推送含策略组与分流规则的完整 Loon (.conf) / Clash (.yaml) / sing-box (.json)，客户端直接订阅开箱即用
                    </p>
                  </div>
                </button>

                <button
                  type="button"
                  onClick={() => handleSubStoreModeChange("sub")}
                  className={cn(
                    "flex items-start gap-2.5 rounded-md border p-3 text-left transition-colors",
                    subStoreMode === "sub"
                      ? "border-accent bg-accent-muted/70"
                      : "border-hairline bg-recessed hover:border-hairline-strong",
                  )}
                >
                  <Layers
                    className={cn(
                      "mt-0.5 h-4 w-4 shrink-0",
                      subStoreMode === "sub" ? "text-accent" : "text-ink-muted",
                    )}
                  />
                  <div className="min-w-0">
                    <div className="text-xs font-semibold text-ink">仅推送纯节点 (/api/subs)</div>
                    <p className="mt-1 text-[11px] leading-relaxed text-ink-secondary">
                      推送纯节点列表至 Sub-Store 单条订阅，配合 Sub-Store 组合订阅自由加工导出
                    </p>
                  </div>
                </button>
              </div>
            </div>
          )}

          <div
            className={cn(
              "grid gap-3.5",
              type === "sub_store" ? "sm:grid-cols-2" : "sm:grid-cols-3",
            )}
          >
            <Field label="绑定订阅成员" htmlFor="st-member">
              <Select
                id="st-member"
                value={memberId}
                onChange={(e) => setMemberId(e.target.value)}
                required
              >
                <option value="">请选择成员...</option>
                {members.map((m) => (
                  <option key={m.id} value={String(m.id)}>
                    {m.name}
                  </option>
                ))}
              </Select>
            </Field>

            <Field label="推送订阅格式" htmlFor="st-format">
              <Select
                id="st-format"
                value={format}
                onChange={(e) => {
                  setFormat(e.target.value as SubFormat);
                  setPreviewResult(null);
                  setPreviewError(null);
                }}
              >
                {type === "sub_store" && subStoreMode === "file" ? (
                  <>
                    <option value="loon">Loon 完整配置 (.conf)</option>
                    <option value="clash">Clash Mihomo 完整配置 (.yaml)</option>
                    <option value="singbox">sing-box 1.12+ 完整配置 (.json)</option>
                  </>
                ) : type === "sub_store" ? (
                  <>
                    <option value="clash">Clash Mihomo YAML（推荐）</option>
                    <option value="uri">明文 URI 列表</option>
                    <option value="base64">Base64 URI</option>
                    <option value="singbox">sing-box JSON</option>
                  </>
                ) : (
                  <>
                    <option value="loon">Loon 完整配置 (.conf)</option>
                    <option value="clash">Clash Mihomo YAML</option>
                    <option value="singbox">sing-box JSON</option>
                    <option value="uri">明文 URI 列表</option>
                    <option value="base64">Base64 URI</option>
                  </>
                )}
              </Select>
            </Field>

            {type !== "sub_store" && (
              <Field
                label="文件写入策略"
                htmlFor="st-merge"
                hint={
                  canMergeByInstance ? "多机共用文件推荐无损合并" : "仅 URI/Base64 支持按实例合并"
                }
              >
                <Select
                  id="st-merge"
                  disabled={!canMergeByInstance}
                  value={canMergeByInstance ? mergeMode : "replace"}
                  onChange={(e) => setMergeMode(e.target.value as SyncMergeMode)}
                >
                  <option value="merge_by_instance">按 instance_id 无损合并</option>
                  <option value="replace">整文件覆盖</option>
                </Select>
              </Field>
            )}
          </div>

          {/* Dynamic Config per Target Type */}
          <div className="space-y-3.5 rounded-md border border-hairline bg-recessed p-4">
            {type === "github_gist" && (
              <>
                <div className="grid gap-3 sm:grid-cols-2">
                  <Field label="GitHub Gist ID" htmlFor="st-gist-id">
                    <Input
                      id="st-gist-id"
                      value={gistId}
                      onChange={(e) => setGistId(e.target.value)}
                      placeholder="例如：a1b2c3d4e5f6..."
                      className="font-mono text-xs"
                      required
                    />
                  </Field>
                  <Field label="Gist 文件名 (file_path)" htmlFor="st-gist-file">
                    <Input
                      id="st-gist-file"
                      value={filePath}
                      onChange={(e) => setFilePath(e.target.value)}
                      placeholder="sbox-nodes.txt"
                      className="font-mono text-xs"
                    />
                  </Field>
                </div>
                <Field
                  label="GitHub Personal Access Token（需 gist 权限）"
                  htmlFor="st-gh-token"
                  hint={editing?.has_token ? "已保存密钥，留空保持原 Token 不变" : undefined}
                >
                  <Input
                    id="st-gh-token"
                    type="password"
                    value={token}
                    onChange={(e) => setToken(e.target.value)}
                    placeholder={editing?.has_token ? "••••••••（留空保持不变）" : "ghp_..."}
                    className="font-mono text-xs"
                    required={!editing?.has_token}
                  />
                </Field>
              </>
            )}

            {type === "github_repo" && (
              <>
                <div className="grid gap-3 sm:grid-cols-3">
                  <Field label="仓库 (owner/repo)" htmlFor="st-repo">
                    <Input
                      id="st-repo"
                      value={repo}
                      onChange={(e) => setRepo(e.target.value)}
                      placeholder="username/my-nodes"
                      className="font-mono text-xs"
                      required
                    />
                  </Field>
                  <Field label="分支 (branch)" htmlFor="st-branch">
                    <Input
                      id="st-branch"
                      value={branch}
                      onChange={(e) => setBranch(e.target.value)}
                      placeholder="main"
                      className="font-mono text-xs"
                    />
                  </Field>
                  <Field label="文件路径 (file_path)" htmlFor="st-repo-file">
                    <Input
                      id="st-repo-file"
                      value={filePath}
                      onChange={(e) => setFilePath(e.target.value)}
                      placeholder="nodes/sbox-nodes.txt"
                      className="font-mono text-xs"
                    />
                  </Field>
                </div>
                <Field
                  label="GitHub Personal Access Token（需 Contents 读写权限）"
                  htmlFor="st-repo-token"
                  hint={editing?.has_token ? "已保存密钥，留空保持原 Token 不变" : undefined}
                >
                  <Input
                    id="st-repo-token"
                    type="password"
                    value={token}
                    onChange={(e) => setToken(e.target.value)}
                    placeholder={editing?.has_token ? "••••••••（留空保持不变）" : "ghp_..."}
                    className="font-mono text-xs"
                    required={!editing?.has_token}
                  />
                </Field>
              </>
            )}

            {type === "sub_store" && (
              <div className="space-y-3">
                <div className="rounded-md border border-accent/35 bg-accent/10 px-3 py-2 text-[11px] leading-relaxed text-ink-secondary">
                  {subStoreMode === "file"
                    ? "完整配置模式将通过 Sub-Store /api/files 幂等创建并更新配置文件，推送后可直接复制 {SubStoreURL}/api/file/{名称} 到 Loon / Clash / sing-box 作为远程配置订阅。"
                    : "纯节点模式推荐「Clash Mihomo YAML」，可 100% 无损解析 VLESS / Hy2 / TUIC / AnyTLS / SS-2022 / ShadowTLS / Snell 全协议并导出给 Loon / Surge / Clash。"}
                </div>
                <div className="grid gap-3 sm:grid-cols-2">
                  <Field
                    label="Sub-Store 后端地址（含路径前缀）"
                    htmlFor="st-ss-url"
                    hint="例如 https://sub.example.com/your_secret_path"
                  >
                    <Input
                      id="st-ss-url"
                      type="url"
                      value={subStoreUrl}
                      onChange={(e) => setSubStoreUrl(e.target.value)}
                      placeholder="https://sub.example.com/secret"
                      className="font-mono text-xs"
                      required
                    />
                  </Field>
                  <Field
                    label={
                      subStoreMode === "file"
                        ? "Sub-Store 文件名（可选）"
                        : "Sub-Store 订阅名称（可选）"
                    }
                    htmlFor="st-ss-name"
                    hint="留空默认 sbox-<instance_id>，幂等创建/更新"
                  >
                    <Input
                      id="st-ss-name"
                      value={subStoreName}
                      onChange={(e) => setSubStoreName(e.target.value)}
                      placeholder={subStoreMode === "file" ? "sbox-loon" : "sbox-cluster"}
                      className="font-mono text-xs"
                    />
                  </Field>
                </div>
              </div>
            )}

            <Field label="推送代理 URL（可选）" htmlFor="st-proxy">
              <Input
                id="st-proxy"
                value={proxyUrl}
                onChange={(e) => setProxyUrl(e.target.value)}
                placeholder="http://127.0.0.1:7890"
                className="font-mono text-xs"
              />
            </Field>
          </div>

          {/* Visual Client Rules Panel */}
          {showRulesPanel && (
            <div className="space-y-3.5 rounded-md border border-hairline bg-surface p-4">
              <div className="flex flex-wrap items-center justify-between gap-2 border-b border-hairline pb-2.5">
                <div className="flex items-center gap-2">
                  <SlidersHorizontal className="h-4 w-4 text-accent" />
                  <div>
                    <div className="text-xs font-semibold text-ink">
                      客户端分流规则与策略组引擎
                    </div>
                    <div className="text-[11px] text-ink-muted">
                      自动生成策略组与精选远程规则集（Loon / Clash / sing-box 1.12+ 通用）
                    </div>
                  </div>
                </div>

                <Button
                  type="button"
                  variant="secondary"
                  size="xs"
                  loading={previewLoading}
                  disabled={!memberId || previewLoading}
                  onClick={() => void handlePreviewProfile()}
                >
                  <Eye className="h-3.5 w-3.5" />
                  预览完整配置
                </Button>
              </div>

              {/* Rule Preset Toggles Grid */}
              <div className="grid gap-2 sm:grid-cols-2 lg:grid-cols-3">
                {RULE_TOGGLE_ITEMS.map((item) => (
                  <label
                    key={item.key}
                    className="flex items-start justify-between gap-2 rounded-md border border-hairline bg-recessed/70 px-3 py-2 text-xs"
                  >
                    <div className="min-w-0">
                      <div className="font-medium text-ink">{item.label}</div>
                      <div className="mt-0.5 text-[10px] leading-snug text-ink-muted">
                        {item.desc}
                      </div>
                    </div>
                    <Switch
                      checked={profileRules[item.key]}
                      onChange={(checked) => patchRules({ [item.key]: checked })}
                      label={item.label}
                    />
                  </label>
                ))}
              </div>

              {/* Final Policy */}
              <div className="grid gap-3 sm:grid-cols-2">
                <Field
                  label="兜底策略 (FINAL / MATCH)"
                  htmlFor="st-final-policy"
                  hint="未命中任何规则时的默认出口行为"
                >
                  <Select
                    id="st-final-policy"
                    value={profileRules.final_policy}
                    onChange={(e) =>
                      patchRules({
                        final_policy: e.target.value as FinalPolicyMode,
                      })
                    }
                  >
                    <option value="proxy">走代理（黑名单模式）</option>
                    <option value="direct">直连（白名单模式）</option>
                  </Select>
                </Field>
              </div>

              {/* Collapsible Custom Rules / Template Injection */}
              <div className="rounded-md border border-hairline bg-recessed/60">
                <button
                  type="button"
                  onClick={() => setShowCustomSection((o) => !o)}
                  className="flex w-full items-center justify-between gap-2 px-3 py-2 text-left text-xs font-medium text-ink hover:bg-surface-hover/50"
                >
                  <span className="flex items-center gap-1.5">
                    {showCustomSection ? (
                      <ChevronDown className="h-3.5 w-3.5 text-ink-muted" />
                    ) : (
                      <ChevronRight className="h-3.5 w-3.5 text-ink-muted" />
                    )}
                    <span>自定义追加规则 / 外部模板</span>
                    {hasCustomRulesOrTemplate && <Badge tone="accent">已配置</Badge>}
                  </span>
                  <span className="text-[11px] font-normal text-ink-muted">
                    支持最高优先级规则与 {"{{PROXIES}}"} 模板注入
                  </span>
                </button>

                {showCustomSection && (
                  <div className="space-y-3 border-t border-hairline p-3">
                    <Field
                      label="自定义追加规则（每行一条，最高优先级）"
                      htmlFor="st-custom-rules"
                      hint="置顶于默认规则之前，留空忽略；以 # 开头的行视为注释"
                    >
                      <Textarea
                        id="st-custom-rules"
                        rows={4}
                        value={profileRules.custom_rules || ""}
                        onChange={(e) => patchRules({ custom_rules: e.target.value })}
                        placeholder={"DOMAIN-SUFFIX,example.com,DIRECT\nIP-CIDR,10.10.0.0/16,DIRECT"}
                        className="font-mono text-xs"
                      />
                    </Field>

                    <Field
                      label="外部规则模板 URL（可选）"
                      htmlFor="st-tpl-url"
                      hint="支持 {{PROXIES}} 和 {{PROXY_NAMES}} 占位符，推送时自动拉取并注入集群节点"
                    >
                      <Input
                        id="st-tpl-url"
                        type="url"
                        value={profileRules.custom_template_url || ""}
                        onChange={(e) => patchRules({ custom_template_url: e.target.value })}
                        placeholder="https://raw.githubusercontent.com/.../loon-template.conf"
                        className="font-mono text-xs"
                      />
                    </Field>

                    <Field
                      label="自定义模板文本（可选，优先于外部模板 URL）"
                      htmlFor="st-tpl-body"
                      hint="支持 {{PROXIES}} 和 {{PROXY_NAMES}} 占位符，填写后将按模板注入节点"
                    >
                      <Textarea
                        id="st-tpl-body"
                        rows={5}
                        value={profileRules.custom_template || ""}
                        onChange={(e) => patchRules({ custom_template: e.target.value })}
                        placeholder={"[Proxy]\n{{PROXIES}}\n\n[Proxy Group]\nProxy = select, {{PROXY_NAMES}}, DIRECT"}
                        className="font-mono text-xs"
                      />
                    </Field>
                  </div>
                )}
              </div>

              {/* Inline Profile Preview Box */}
              {previewError && (
                <div className="rounded-md border border-danger/45 bg-danger/10 px-3 py-2 text-xs text-danger">
                  {previewError}
                </div>
              )}

              {previewResult && (
                <div className="space-y-1.5 rounded-md border border-hairline-strong bg-recessed p-3">
                  <div className="flex flex-wrap items-center justify-between gap-2 text-xs">
                    <div className="flex flex-wrap items-center gap-2">
                      <span className="font-mono font-medium text-ink">
                        {previewResult.filename || `profile.${previewResult.format}`}
                      </span>
                      <Badge tone="accent" className="font-mono tabular-nums">
                        {previewResult.node_count} 条节点
                      </Badge>
                      <span className="font-mono text-[10px] text-ink-muted tabular-nums">
                        {previewResult.content.length} 字符
                      </span>
                    </div>

                    <div className="flex items-center gap-1.5">
                      <Button
                        type="button"
                        variant="outline"
                        size="xs"
                        onClick={() =>
                          void copyValue("profile-preview", previewResult.content, "完整配置预览")
                        }
                      >
                        {copiedKey === "profile-preview" ? (
                          <Check className="h-3 w-3 text-ok" />
                        ) : (
                          <Copy className="h-3 w-3" />
                        )}
                        {copiedKey === "profile-preview" ? "已复制" : "复制内容"}
                      </Button>
                      <Button
                        type="button"
                        variant="ghost"
                        size="xs"
                        onClick={() => setPreviewResult(null)}
                      >
                        收起
                      </Button>
                    </div>
                  </div>
                  <pre className="max-h-72 overflow-auto whitespace-pre rounded border border-hairline bg-canvas/70 p-3 font-mono text-[11px] leading-relaxed text-ink">
                    {previewResult.content}
                  </pre>
                </div>
              )}
            </div>
          )}

          <div className="flex flex-wrap items-center justify-between gap-4 rounded-md border border-hairline bg-recessed px-3.5 py-2.5 text-xs">
            <label className="flex items-center gap-2">
              <Switch checked={autoPush} onChange={setAutoPush} label="入站/成员变更自动防抖推送" />
              <span className="text-ink">入站、成员或证书变更后 3 秒防抖自动推送</span>
            </label>
            <label className="flex items-center gap-2">
              <Switch checked={enabled} onChange={setEnabled} label="启用同步目标" />
              <span className="text-ink">启用目标</span>
            </label>
          </div>
        </form>
      </Modal>
    </div>
  );
}
