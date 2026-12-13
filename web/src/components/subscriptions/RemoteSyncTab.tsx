import React, { useCallback, useEffect, useMemo, useRef, useState } from "react";
import {
  AlertTriangle,
  Check,
  CheckCircle2,
  CloudUpload,
  Copy,
  Edit3,
  Eye,
  ExternalLink,
  History,
  Plus,
  RefreshCw,
  Send,
  Sparkles,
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
  Disclosure,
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
  sub_store: { label: "Sub-Store", tone: "uplink" },
  github_gist: { label: "GitHub Gist", tone: "accent" },
  github_repo: { label: "GitHub 仓库", tone: "ok" },
};

const FORMAT_SHORT_LABELS: Record<SubFormat, string> = {
  loon: "Loon",
  clash: "Clash",
  singbox: "sing-box",
  uri: "URI",
  base64: "Base64",
};

const SUB_STORE_CLIENTS: { id: "loon" | "clash" | "singbox"; label: string; desc: string }[] = [
  { id: "loon", label: "Loon", desc: "完整 .conf 配置" },
  { id: "clash", label: "Clash", desc: "Mihomo YAML" },
  { id: "singbox", label: "sing-box", desc: "1.12+ JSON" },
];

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
  { key: "enable_group_by_node", label: "按 VPS 分组", desc: "按节点自动测速分组" },
  { key: "enable_ai", label: "AI 服务分流", desc: "OpenAI / Claude / Gemini" },
  { key: "enable_streaming", label: "流媒体分流", desc: "YouTube / Netflix / Disney+" },
  { key: "enable_telegram", label: "Telegram 分流", desc: "独立策略组" },
  { key: "enable_apple", label: "Apple 直连组", desc: "默认直连可切换" },
  { key: "enable_adblock", label: "广告拦截", desc: "轻量去广告规则" },
  { key: "enable_cn_direct", label: "国内与局域网直连", desc: "国内域名与 IP 直连" },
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

function defaultTargetName(
  type: SyncTargetType,
  mode: SubStoreMode,
  fmt: SubFormat,
): string {
  if (type === "sub_store") {
    if (mode === "sub") return "Sub-Store 纯节点";
    const label = FORMAT_SHORT_LABELS[fmt] ?? "Loon";
    return `${label} 完整订阅`;
  }
  return type === "github_gist" ? "GitHub Gist 同步" : "GitHub 仓库同步";
}

function defaultSubStoreFileName(mode: SubStoreMode, fmt: SubFormat): string {
  if (mode === "sub") return "sbox-nodes";
  return `sbox-${fmt === "singbox" ? "singbox" : fmt === "clash" ? "clash" : "loon"}`;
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
  const [proxyUrl, setProxyUrl] = useState("");
  const [advancedOpen, setAdvancedOpen] = useState(false);
  const [savingMode, setSavingMode] = useState<"save" | "save_push" | null>(null);

  const nameEditedRef = useRef(false);
  const subStoreNameEditedRef = useRef(false);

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
    nameEditedRef.current = false;
    subStoreNameEditedRef.current = false;
    setEditing(null);
    setType("sub_store");
    setSubStoreMode("file");
    setFormat("loon");
    setName(defaultTargetName("sub_store", "file", "loon"));
    setSubStoreName(defaultSubStoreFileName("file", "loon"));
    setMemberId(members[0] ? String(members[0].id) : "");
    setMergeMode("merge_by_instance");
    setAutoPush(true);
    setEnabled(true);
    setToken("");
    setGistId("");
    setRepo("");
    setBranch("main");
    setFilePath("sbox-nodes.txt");
    setSubStoreUrl("");
    setProfileRules(defaultProfileRules());
    setProxyUrl("");
    setAdvancedOpen(false);
    setPreviewResult(null);
    setPreviewError(null);
    setModalOpen(true);
  };

  const openEditModal = (t: SyncTargetItem) => {
    const mode: SubStoreMode = t.config?.sub_store_mode === "file" ? "file" : "sub";
    const hydratedRules = hydrateProfileRules(t.config?.profile_rules);

    nameEditedRef.current = true;
    subStoreNameEditedRef.current = Boolean(t.config?.sub_store_name);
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
    setToken("");
    setGistId(t.config?.gist_id || "");
    setRepo(t.config?.repo || "");
    setBranch(t.config?.branch || "main");
    setFilePath(t.config?.file_path || "sbox-nodes.txt");
    setSubStoreUrl(t.config?.sub_store_url || "");
    setSubStoreName(t.config?.sub_store_name || "");
    setProfileRules(hydratedRules);
    setProxyUrl(t.config?.proxy_url || "");
    setAdvancedOpen(false);
    setPreviewResult(null);
    setPreviewError(null);
    setModalOpen(true);
  };

  const syncAutoNames = (
    nextType: SyncTargetType,
    nextMode: SubStoreMode,
    nextFmt: SubFormat,
  ) => {
    if (!nameEditedRef.current) {
      setName(defaultTargetName(nextType, nextMode, nextFmt));
    }
    if (nextType === "sub_store" && !subStoreNameEditedRef.current) {
      setSubStoreName(defaultSubStoreFileName(nextMode, nextFmt));
    }
  };

  const handleTypeChange = (nextType: SyncTargetType) => {
    if (nextType === type) return;
    setType(nextType);
    setPreviewResult(null);
    setPreviewError(null);
    if (nextType === "sub_store") {
      setSubStoreMode("file");
      setFormat("loon");
      syncAutoNames(nextType, "file", "loon");
    } else {
      const nextFmt: SubFormat = format === "loon" ? "loon" : "clash";
      setFormat(nextFmt);
      syncAutoNames(nextType, subStoreMode, nextFmt);
    }
  };

  const handleSubStoreModeChange = (nextMode: SubStoreMode) => {
    if (nextMode === subStoreMode) return;
    setSubStoreMode(nextMode);
    setPreviewResult(null);
    setPreviewError(null);
    const nextFmt: SubFormat = nextMode === "file" ? "loon" : "clash";
    setFormat(nextFmt);
    syncAutoNames(type, nextMode, nextFmt);
  };

  const handleFormatChange = (nextFmt: SubFormat) => {
    setFormat(nextFmt);
    setPreviewResult(null);
    setPreviewError(null);
    syncAutoNames(type, subStoreMode, nextFmt);
  };

  const patchRules = (patch: Partial<ProfileRulesConfig>) => {
    setProfileRules((prev) => ({ ...prev, ...patch }));
  };

  const showRulesPanel =
    (type === "sub_store" && subStoreMode === "file") ||
    (type !== "sub_store" && isFullProfileFormat(format));

  const canMergeByInstance =
    type !== "sub_store" && (format === "uri" || format === "base64");

  const enabledRuleCount = useMemo(
    () => RULE_TOGGLE_ITEMS.filter((item) => profileRules[item.key]).length,
    [profileRules],
  );

  const advancedSummary = useMemo(() => {
    const parts: string[] = [];
    if (type === "sub_store") {
      parts.push(subStoreMode === "file" ? "带规则完整配置" : "纯节点模式");
    }
    if (showRulesPanel) {
      parts.push(`${enabledRuleCount} 项规则已开启`);
      parts.push(profileRules.final_policy === "direct" ? "兜底直连" : "兜底走代理");
    } else if (type !== "sub_store") {
      parts.push(mergeMode === "merge_by_instance" ? "按实例合并" : "整文件覆盖");
    }
    return parts.join(" · ");
  }, [type, subStoreMode, showRulesPanel, enabledRuleCount, profileRules.final_policy, mergeMode]);

  const historySummary = useMemo(() => {
    if (history.length === 0) return "暂无推送记录";
    const latest = history[0];
    const statusText = latest.success ? "最近成功" : "最近失败";
    return `共 ${history.length} 条 · ${statusText} ${formatDateTime(latest.created_at)}`;
  }, [history]);

  const handlePreviewProfile = async () => {
    const parsedMemberId = Number.parseInt(memberId, 10) || members[0]?.id || 0;
    if (!parsedMemberId) {
      toast.error("请先在「成员管理」创建成员");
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
      const msg = err instanceof ApiError ? err.message : "预览配置失败";
      setPreviewError(msg);
      toast.error("预览配置失败", msg);
    } finally {
      setPreviewLoading(false);
    }
  };

  const submitTarget = async (pushImmediately: boolean) => {
    const parsedMemberId = Number.parseInt(memberId, 10) || members[0]?.id || 0;
    if (!parsedMemberId) {
      toast.error("请选择要同步的成员");
      return;
    }

    const effectiveFormat: SubFormat =
      type === "sub_store" && subStoreMode === "file" && !isFullProfileFormat(format)
        ? "loon"
        : format;

    const finalName =
      name.trim() || defaultTargetName(type, subStoreMode, effectiveFormat);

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
      if (!editing?.has_token && !token.trim()) {
        toast.error("请输入 GitHub 访问令牌");
        return;
      }
      config.gist_id = gistId.trim();
      config.file_path = filePath.trim() || "sbox-nodes.txt";
    } else if (type === "github_repo") {
      if (!repo.trim()) {
        toast.error("请输入 GitHub 仓库名（如 owner/repo）");
        return;
      }
      if (!editing?.has_token && !token.trim()) {
        toast.error("请输入 GitHub 访问令牌");
        return;
      }
      config.repo = repo.trim();
      config.branch = branch.trim() || "main";
      config.file_path = filePath.trim() || "sbox-nodes.txt";
    } else if (type === "sub_store") {
      if (!subStoreUrl.trim()) {
        toast.error("请输入 Sub-Store 地址");
        return;
      }
      config.sub_store_url = subStoreUrl.trim();
      config.sub_store_name =
        subStoreName.trim() || defaultSubStoreFileName(subStoreMode, effectiveFormat);
      config.sub_store_mode = subStoreMode;
    }

    if (showRulesPanel) {
      config.profile_rules = cleanProfileRules(profileRules);
    }

    const effectiveMerge: SyncMergeMode =
      type !== "sub_store" && (effectiveFormat === "uri" || effectiveFormat === "base64")
        ? mergeMode
        : "replace";

    setSavingMode(pushImmediately ? "save_push" : "save");
    try {
      const payload = {
        name: finalName,
        enabled,
        type,
        member_id: parsedMemberId,
        format: effectiveFormat,
        merge_mode: effectiveMerge,
        auto_push: autoPush,
        config,
      };

      const saved = editing
        ? await api.updateSyncTarget(editing.id, payload)
        : await api.createSyncTarget(payload);

      if (pushImmediately) {
        try {
          const pushRes = await api.pushSyncTarget(saved.id);
          if (pushRes.result?.success) {
            toast.success(
              `已保存并推送：${finalName}`,
              `共同步 ${pushRes.result.node_count} 条节点，可直接复制订阅链接使用`,
            );
          } else {
            toast.error(
              `目标已保存，但推送失败：${finalName}`,
              pushRes.result?.message,
            );
          }
        } catch (pushErr) {
          toast.error(
            `目标已保存，但推送失败：${finalName}`,
            pushErr instanceof ApiError ? pushErr.message : undefined,
          );
        }
      } else {
        toast.success(editing ? "同步目标已更新" : "已添加同步目标", finalName);
      }

      setModalOpen(false);
      await loadAll();
    } catch (err) {
      toast.error(
        editing ? "更新同步目标失败" : "创建同步目标失败",
        err instanceof ApiError ? err.message : undefined,
      );
    } finally {
      setSavingMode(null);
    }
  };

  const handleFormSubmit = (e: React.FormEvent) => {
    e.preventDefault();
    void submitTarget(true);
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
      toast.success(!t.enabled ? `已启用 ${t.name}` : `已停用 ${t.name}`);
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
          `共同步 ${res.result.node_count} 条节点`,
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
        toast.success(`全部 ${ok} 个目标推送成功`);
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

  const saving = savingMode !== null;

  return (
    <div className="space-y-5">
      {/* Sync Targets Panel */}
      <Panel
        title="远端同步目标"
        description="节点或成员变更后自动推送至 Sub-Store 或 GitHub，客户端直接订阅即可"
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
              全部推送
            </Button>
            <Button
              variant="primary"
              size="sm"
              disabled={members.length === 0}
              onClick={openCreateModal}
            >
              <Plus className="h-3.5 w-3.5" />
              新增目标
            </Button>
          </div>
        }
        bodyClassName="p-0"
      >
        <div className="overflow-x-auto">
          <table className="w-full text-left text-xs">
            <thead className="border-b border-hairline bg-recessed text-ink-secondary">
              <tr>
                <th className="px-4 py-2.5 font-medium">同步目标</th>
                <th className="px-3 py-2.5 font-medium">类型与格式</th>
                <th className="px-3 py-2.5 font-medium">订阅链接</th>
                <th className="px-3 py-2.5 font-medium">同步状态</th>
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
                    尚未配置同步目标。点击右上角「新增目标」，填入 Sub-Store 地址即可一键推送完整客户端配置。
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
                  const formatShort = FORMAT_SHORT_LABELS[t.format] ?? t.format.toUpperCase();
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
                            <div className="mt-0.5 text-[11px] text-ink-muted">
                              {boundMember?.name || `成员 #${t.member_id}`}
                              {t.type === "sub_store" && t.config?.sub_store_name
                                ? ` · ${t.config.sub_store_name}`
                                : t.type === "github_repo" && t.config?.repo
                                  ? ` · ${t.config.repo}`
                                  : ""}
                            </div>
                          </div>
                        </div>
                      </td>

                      <td className="px-3 py-3">
                        <div className="flex flex-wrap items-center gap-1.5">
                          <Badge tone={meta.tone}>{meta.label}</Badge>
                          {t.type === "sub_store" ? (
                            <Badge tone={isSubStoreFile ? "accent" : "neutral"}>
                              {isSubStoreFile ? `${formatShort} 带规则` : `纯节点 · ${formatShort}`}
                            </Badge>
                          ) : (
                            <Badge tone="neutral">{formatShort}</Badge>
                          )}
                          {t.auto_push && <Badge tone="ok">自动同步</Badge>}
                        </div>
                      </td>

                      <td className="px-3 py-3">
                        {t.last_remote_url ? (
                          <div className="flex flex-wrap items-center gap-2">
                            <Button
                              variant="secondary"
                              size="xs"
                              onClick={() =>
                                void copyValue(copyUrlKey, t.last_remote_url!, "订阅链接")
                              }
                            >
                              {copiedKey === copyUrlKey ? (
                                <Check className="h-3 w-3 text-ok" />
                              ) : (
                                <Copy className="h-3 w-3" />
                              )}
                              {copiedKey === copyUrlKey ? "已复制" : "复制订阅链接"}
                            </Button>
                            <a
                              href={t.last_remote_url}
                              target="_blank"
                              rel="noreferrer"
                              className="inline-flex max-w-[180px] items-center gap-1 truncate font-mono text-[11px] text-ink-muted hover:text-accent hover:underline"
                              title={t.last_remote_url}
                            >
                              <ExternalLink className="h-3 w-3 shrink-0" />
                              <span className="truncate">{t.last_remote_url}</span>
                            </a>
                          </div>
                        ) : (
                          <span className="text-ink-muted">首次推送后生成</span>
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
                            className="mt-1 flex max-w-[200px] items-center gap-1 text-[11px] text-danger"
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

      {/* Collapsible Push History */}
      <Disclosure
        title="最近推送历史记录"
        summary={historySummary}
        defaultOpen={false}
        className="bg-surface"
      >
        <div className="-mx-3.5 -my-3.5 overflow-x-auto">
          <table className="w-full text-left text-xs">
            <thead className="border-b border-hairline bg-recessed text-ink-secondary">
              <tr>
                <th className="px-4 py-2 font-medium">
                  <span className="inline-flex items-center gap-1.5">
                    <History className="h-3.5 w-3.5 text-ink-muted" />
                    时间
                  </span>
                </th>
                <th className="px-3 py-2 font-medium">目标名称</th>
                <th className="px-3 py-2 font-medium">状态</th>
                <th className="px-3 py-2 text-right font-medium">节点数</th>
                <th className="px-4 py-2 font-medium">详情</th>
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
                            {h.http_status}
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
      </Disclosure>

      {/* Add/Edit Sync Target Modal */}
      <Modal
        open={modalOpen}
        onClose={() => !saving && setModalOpen(false)}
        title={editing ? `编辑同步目标：${editing.name}` : "新增远端同步目标"}
        description="选择目标与客户端类型即可一键生成并推送完整订阅配置"
        size="lg"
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
              type="button"
              variant="outline"
              size="sm"
              loading={savingMode === "save"}
              disabled={saving}
              onClick={() => void submitTarget(false)}
            >
              {editing ? "保存修改" : "仅保存"}
            </Button>
            <Button
              type="submit"
              form="sync-target-form"
              variant="primary"
              size="sm"
              loading={savingMode === "save_push"}
              disabled={saving}
            >
              <Send className="h-3.5 w-3.5" />
              {editing ? "保存并推送" : "保存并立即推送"}
            </Button>
          </>
        }
      >
        <form id="sync-target-form" onSubmit={handleFormSubmit} className="space-y-4">
          {/* Clean 3-way Segmented Target Selector */}
          <div className="grid grid-cols-3 gap-1 rounded-md border border-hairline bg-recessed p-1 text-xs">
            {(
              [
                { id: "sub_store", label: "Sub-Store" },
                { id: "github_gist", label: "GitHub Gist" },
                { id: "github_repo", label: "GitHub 仓库" },
              ] as const
            ).map((opt) => (
              <button
                key={opt.id}
                type="button"
                onClick={() => handleTypeChange(opt.id)}
                className={cn(
                  "rounded px-3 py-2 font-medium transition-colors",
                  type === opt.id
                    ? "bg-surface text-accent shadow-sm"
                    : "text-ink-secondary hover:text-ink",
                )}
              >
                {opt.label}
              </button>
            ))}
          </div>

          {/* Primary Minimal Form Area */}
          {type === "sub_store" && (
            <div className="space-y-4">
              <Field
                label="Sub-Store 地址"
                htmlFor="st-ss-url"
                hint="填入 Sub-Store 后端地址（含路径前缀）"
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

              {subStoreMode === "file" ? (
                <>
                  <div className="space-y-1.5">
                    <div className="text-xs font-medium text-ink-secondary">客户端类型</div>
                    <div className="grid grid-cols-3 gap-2">
                      {SUB_STORE_CLIENTS.map((client) => {
                        const active = format === client.id;
                        return (
                          <button
                            key={client.id}
                            type="button"
                            onClick={() => handleFormatChange(client.id)}
                            className={cn(
                              "rounded-md border px-3 py-2.5 text-left transition-colors",
                              active
                                ? "border-accent bg-accent-muted"
                                : "border-hairline bg-recessed hover:border-hairline-strong",
                            )}
                          >
                            <div
                              className={cn(
                                "font-mono text-xs font-semibold",
                                active ? "text-accent" : "text-ink",
                              )}
                            >
                              {client.label}
                            </div>
                            <div className="mt-0.5 text-[10px] text-ink-muted">
                              {client.desc}
                            </div>
                          </button>
                        );
                      })}
                    </div>
                  </div>

                  {/* Friendly 1-Line Default Summary + Preview Button */}
                  <div className="flex flex-wrap items-center justify-between gap-2 rounded-md border border-accent/30 bg-accent/10 px-3 py-2.5 text-xs">
                    <div className="flex min-w-0 items-center gap-2 text-ink-secondary">
                      <Sparkles className="h-3.5 w-3.5 shrink-0 text-accent" />
                      <span className="leading-snug">
                        已默认开启全套分流规则（按 VPS 分组、AI、流媒体、Telegram、国内直连、广告拦截），节点变更自动同步
                      </span>
                    </div>
                    <Button
                      type="button"
                      variant="secondary"
                      size="xs"
                      loading={previewLoading}
                      disabled={previewLoading}
                      onClick={() => void handlePreviewProfile()}
                      className="shrink-0"
                    >
                      <Eye className="h-3 w-3" />
                      预览配置
                    </Button>
                  </div>
                </>
              ) : (
                <Field
                  label="纯节点格式"
                  htmlFor="st-ss-sub-format"
                  hint="纯节点模式供 Sub-Store 组合订阅加工导出，推荐 Clash YAML 无损解析全协议"
                >
                  <Select
                    id="st-ss-sub-format"
                    value={format}
                    onChange={(e) => handleFormatChange(e.target.value as SubFormat)}
                  >
                    <option value="clash">Clash Mihomo YAML（推荐）</option>
                    <option value="uri">明文 URI 列表</option>
                    <option value="base64">Base64 URI</option>
                    <option value="singbox">sing-box JSON</option>
                  </Select>
                </Field>
              )}
            </div>
          )}

          {type === "github_gist" && (
            <div className="space-y-3.5">
              <div className="grid gap-3.5 sm:grid-cols-2">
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
                <Field label="推送格式" htmlFor="st-gist-format">
                  <Select
                    id="st-gist-format"
                    value={format}
                    onChange={(e) => handleFormatChange(e.target.value as SubFormat)}
                  >
                    <option value="loon">Loon 完整配置</option>
                    <option value="clash">Clash Mihomo YAML</option>
                    <option value="singbox">sing-box JSON</option>
                    <option value="uri">明文 URI 列表</option>
                    <option value="base64">Base64 URI</option>
                  </Select>
                </Field>
              </div>
              <Field
                label="GitHub 访问令牌（需 gist 权限）"
                htmlFor="st-gh-token"
                hint={editing?.has_token ? "已保存令牌，留空保持不变" : undefined}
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
              {isFullProfileFormat(format) && (
                <div className="flex justify-end">
                  <Button
                    type="button"
                    variant="secondary"
                    size="xs"
                    loading={previewLoading}
                    onClick={() => void handlePreviewProfile()}
                  >
                    <Eye className="h-3 w-3" />
                    预览配置
                  </Button>
                </div>
              )}
            </div>
          )}

          {type === "github_repo" && (
            <div className="space-y-3.5">
              <div className="grid gap-3.5 sm:grid-cols-2">
                <Field label="仓库名称（owner/repo）" htmlFor="st-repo">
                  <Input
                    id="st-repo"
                    value={repo}
                    onChange={(e) => setRepo(e.target.value)}
                    placeholder="username/my-nodes"
                    className="font-mono text-xs"
                    required
                  />
                </Field>
                <Field label="推送格式" htmlFor="st-repo-format">
                  <Select
                    id="st-repo-format"
                    value={format}
                    onChange={(e) => handleFormatChange(e.target.value as SubFormat)}
                  >
                    <option value="loon">Loon 完整配置</option>
                    <option value="clash">Clash Mihomo YAML</option>
                    <option value="singbox">sing-box JSON</option>
                    <option value="uri">明文 URI 列表</option>
                    <option value="base64">Base64 URI</option>
                  </Select>
                </Field>
              </div>
              <Field
                label="GitHub 访问令牌（需 Contents 读写权限）"
                htmlFor="st-repo-token"
                hint={editing?.has_token ? "已保存令牌，留空保持不变" : undefined}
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
              {isFullProfileFormat(format) && (
                <div className="flex justify-end">
                  <Button
                    type="button"
                    variant="secondary"
                    size="xs"
                    loading={previewLoading}
                    onClick={() => void handlePreviewProfile()}
                  >
                    <Eye className="h-3 w-3" />
                    预览配置
                  </Button>
                </div>
              )}
            </div>
          )}

          {/* Show Member Picker in Primary Area ONLY when multiple members exist */}
          {members.length > 1 && (
            <Field label="适用成员" htmlFor="st-member-primary">
              <Select
                id="st-member-primary"
                value={memberId}
                onChange={(e) => setMemberId(e.target.value)}
                required
              >
                {members.map((m) => (
                  <option key={m.id} value={String(m.id)}>
                    {m.name}
                  </option>
                ))}
              </Select>
            </Field>
          )}

          {/* Inline Profile Preview Box (appears cleanly when triggered) */}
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
                      void copyValue("profile-preview", previewResult.content, "配置内容")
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
              <pre className="max-h-64 overflow-auto whitespace-pre rounded border border-hairline bg-canvas/70 p-3 font-mono text-[11px] leading-relaxed text-ink">
                {previewResult.content}
              </pre>
            </div>
          )}

          {/* Progressive Disclosure: Rules & Advanced Options */}
          <Disclosure
            title="规则与高级选项"
            summary={advancedSummary}
            open={advancedOpen}
            onOpenChange={setAdvancedOpen}
          >
            {/* Sub-Store Mode Switch */}
            {type === "sub_store" && (
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div>
                  <div className="text-xs font-medium text-ink">Sub-Store 推送模式</div>
                  <div className="text-[11px] text-ink-muted">
                    完整配置含分流规则；纯节点模式供 Sub-Store 组合订阅加工
                  </div>
                </div>
                <div className="inline-flex rounded-md border border-hairline bg-surface p-0.5 text-xs">
                  <button
                    type="button"
                    onClick={() => handleSubStoreModeChange("file")}
                    className={cn(
                      "rounded px-2.5 py-1 transition-colors",
                      subStoreMode === "file"
                        ? "bg-recessed font-medium text-accent"
                        : "text-ink-muted hover:text-ink",
                    )}
                  >
                    完整带规则配置
                  </button>
                  <button
                    type="button"
                    onClick={() => handleSubStoreModeChange("sub")}
                    className={cn(
                      "rounded px-2.5 py-1 transition-colors",
                      subStoreMode === "sub"
                        ? "bg-recessed font-medium text-accent"
                        : "text-ink-muted hover:text-ink",
                    )}
                  >
                    仅推送纯节点
                  </button>
                </div>
              </div>
            )}

            {/* Naming & Storage Details */}
            <div className="grid gap-3 sm:grid-cols-2">
              <Field label="目标名称" htmlFor="st-name">
                <Input
                  id="st-name"
                  value={name}
                  onChange={(e) => {
                    nameEditedRef.current = true;
                    setName(e.target.value);
                  }}
                  placeholder="Loon 完整订阅"
                  className="text-xs"
                />
              </Field>

              {type === "sub_store" ? (
                <Field
                  label={subStoreMode === "file" ? "Sub-Store 文件名" : "Sub-Store 订阅名"}
                  htmlFor="st-ss-name"
                >
                  <Input
                    id="st-ss-name"
                    value={subStoreName}
                    onChange={(e) => {
                      subStoreNameEditedRef.current = true;
                      setSubStoreName(e.target.value);
                    }}
                    placeholder="sbox-loon"
                    className="font-mono text-xs"
                  />
                </Field>
              ) : (
                <Field label="远端文件路径" htmlFor="st-file-path">
                  <Input
                    id="st-file-path"
                    value={filePath}
                    onChange={(e) => setFilePath(e.target.value)}
                    placeholder="sbox-nodes.txt"
                    className="font-mono text-xs"
                  />
                </Field>
              )}
            </div>

            {type !== "sub_store" && (
              <div className="grid gap-3 sm:grid-cols-2">
                {type === "github_repo" && (
                  <Field label="分支名称" htmlFor="st-branch">
                    <Input
                      id="st-branch"
                      value={branch}
                      onChange={(e) => setBranch(e.target.value)}
                      placeholder="main"
                      className="font-mono text-xs"
                    />
                  </Field>
                )}
                <Field
                  label="写入策略"
                  htmlFor="st-merge"
                  hint={canMergeByInstance ? "多机共用文件推荐按实例合并" : "当前格式采用整文件覆盖"}
                >
                  <Select
                    id="st-merge"
                    disabled={!canMergeByInstance}
                    value={canMergeByInstance ? mergeMode : "replace"}
                    onChange={(e) => setMergeMode(e.target.value as SyncMergeMode)}
                  >
                    <option value="merge_by_instance">按实例无损合并</option>
                    <option value="replace">整文件覆盖</option>
                  </Select>
                </Field>
              </div>
            )}

            {/* 7 Rule Preset Switches + Final Policy + Custom Rules/Template */}
            {showRulesPanel && (
              <div className="space-y-3.5 border-t border-hairline pt-3.5">
                <div className="text-xs font-medium text-ink">客户端订阅分流规则开关</div>
                <div className="grid gap-2 sm:grid-cols-2">
                  {RULE_TOGGLE_ITEMS.map((item) => (
                    <label
                      key={item.key}
                      className="flex items-start justify-between gap-2 rounded-md border border-hairline bg-surface px-3 py-2 text-xs"
                    >
                      <div className="min-w-0">
                        <div className="font-medium text-ink">{item.label}</div>
                        <div className="mt-0.5 text-[10px] text-ink-muted">{item.desc}</div>
                      </div>
                      <Switch
                        checked={profileRules[item.key]}
                        onChange={(checked) => patchRules({ [item.key]: checked })}
                        label={item.label}
                      />
                    </label>
                  ))}
                </div>

                <Field label="兜底策略" htmlFor="st-final-policy">
                  <Select
                    id="st-final-policy"
                    value={profileRules.final_policy}
                    onChange={(e) =>
                      patchRules({ final_policy: e.target.value as FinalPolicyMode })
                    }
                  >
                    <option value="proxy">走代理（黑名单模式）</option>
                    <option value="direct">直连（白名单模式）</option>
                  </Select>
                </Field>

                <Field
                  label="自定义追加规则（每行一条，最高优先级）"
                  htmlFor="st-custom-rules"
                >
                  <Textarea
                    id="st-custom-rules"
                    rows={3}
                    value={profileRules.custom_rules || ""}
                    onChange={(e) => patchRules({ custom_rules: e.target.value })}
                    placeholder={"DOMAIN-SUFFIX,example.com,DIRECT\nIP-CIDR,10.10.0.0/16,DIRECT"}
                    className="font-mono text-xs"
                  />
                </Field>

                <Field
                  label="外部规则模板链接（可选）"
                  htmlFor="st-tpl-url"
                  hint="支持 {{PROXIES}} 和 {{PROXY_NAMES}} 占位符自动注入节点"
                >
                  <Input
                    id="st-tpl-url"
                    type="url"
                    value={profileRules.custom_template_url || ""}
                    onChange={(e) => patchRules({ custom_template_url: e.target.value })}
                    placeholder="https://raw.githubusercontent.com/.../template.conf"
                    className="font-mono text-xs"
                  />
                </Field>

                <Field
                  label="自定义模板正文（可选，优先于外部链接）"
                  htmlFor="st-tpl-body"
                  hint="支持 {{PROXIES}} 和 {{PROXY_NAMES}} 占位符"
                >
                  <Textarea
                    id="st-tpl-body"
                    rows={4}
                    value={profileRules.custom_template || ""}
                    onChange={(e) => patchRules({ custom_template: e.target.value })}
                    placeholder={"[Proxy]\n{{PROXIES}}\n\n[Proxy Group]\nProxy = select, {{PROXY_NAMES}}, DIRECT"}
                    className="font-mono text-xs"
                  />
                </Field>
              </div>
            )}

            {/* Single-Member Binding + Proxy + Toggles */}
            <div className="space-y-3 border-t border-hairline pt-3.5">
              <div className="grid gap-3 sm:grid-cols-2">
                {members.length <= 1 && (
                  <Field label="适用成员" htmlFor="st-member-adv">
                    <Select
                      id="st-member-adv"
                      value={memberId}
                      onChange={(e) => setMemberId(e.target.value)}
                    >
                      {members.map((m) => (
                        <option key={m.id} value={String(m.id)}>
                          {m.name}
                        </option>
                      ))}
                    </Select>
                  </Field>
                )}

                <Field label="推送代理地址（可选）" htmlFor="st-proxy">
                  <Input
                    id="st-proxy"
                    value={proxyUrl}
                    onChange={(e) => setProxyUrl(e.target.value)}
                    placeholder="http://127.0.0.1:7890"
                    className="font-mono text-xs"
                  />
                </Field>
              </div>

              <div className="flex flex-wrap items-center justify-between gap-4 rounded-md border border-hairline bg-surface px-3 py-2 text-xs">
                <label className="flex items-center gap-2">
                  <Switch checked={autoPush} onChange={setAutoPush} label="节点变更自动推送" />
                  <span className="text-ink">节点或成员变更后自动推送</span>
                </label>
                <label className="flex items-center gap-2">
                  <Switch checked={enabled} onChange={setEnabled} label="启用同步目标" />
                  <span className="text-ink">启用目标</span>
                </label>
              </div>
            </div>
          </Disclosure>
        </form>
      </Modal>
    </div>
  );
}
