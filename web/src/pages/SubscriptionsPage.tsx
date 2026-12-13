import { useCallback, useEffect, useMemo, useState } from "react";
import {
  Check,
  CloudUpload,
  Copy,
  Link2,
  QrCode as QrCodeIcon,
  Settings,
  ShieldOff,
  Users,
} from "lucide-react";
import { api } from "@/lib/api";
import { buildAppUrl } from "@/lib/basePath";
import { copyToClipboard } from "@/lib/clipboard";
import { useNode } from "@/contexts/NodeContext";
import { useToast } from "@/components/ui/Toast";
import { Badge, Button, Modal, Panel, Select } from "@/components/ui/primitives";
import { QrCode } from "@/components/QrCode";
import { RemoteSyncTab } from "@/components/subscriptions/RemoteSyncTab";
import type { AppRoute } from "@/components/AppShell";
import type { MemberItem, SubFormat } from "@/types/api";

interface SubscriptionsPageProps {
  onNavigate?: (route: AppRoute, search?: string) => void;
}

const DIRECT_SUB_FORMATS: { value: SubFormat; label: string }[] = [
  { value: "loon", label: "Loon 节点" },
  { value: "clash", label: "Clash YAML" },
  { value: "singbox", label: "sing-box JSON" },
  { value: "base64", label: "通用 Base64" },
  { value: "uri", label: "纯 URI 列表" },
];

export function SubscriptionsPage({ onNavigate }: SubscriptionsPageProps) {
  const { nodes } = useNode();
  const toast = useToast();
  const onlineCount = nodes.filter((n) => n.online).length;

  const [members, setMembers] = useState<MemberItem[]>([]);
  const [loadingMembers, setLoadingMembers] = useState(true);
  const [publicSubEnabled, setPublicSubEnabled] = useState(true);
  const [format, setFormat] = useState<SubFormat>("loon");
  const [copiedId, setCopiedId] = useState<number | null>(null);
  const [qrTarget, setQrTarget] = useState<{ name: string; url: string } | null>(null);

  const loadDirectSubData = useCallback(async () => {
    setLoadingMembers(true);
    try {
      const [memRes, settingsRes] = await Promise.all([
        api.listMembers(),
        api.getSettings().catch(() => null),
      ]);
      setMembers(Array.isArray(memRes.members) ? memRes.members : []);
      if (settingsRes) {
        setPublicSubEnabled(settingsRes.public_sub_enabled !== false);
      }
    } catch {
      // Non-fatal: RemoteSyncTab still works independently
    } finally {
      setLoadingMembers(false);
    }
  }, []);

  useEffect(() => {
    void loadDirectSubData();
  }, [loadDirectSubData]);

  const enabledMembers = useMemo(() => members.filter((m) => m.enabled), [members]);

  const buildDirectSubUrl = useCallback(
    (token: string) => {
      const origin = typeof window !== "undefined" ? window.location.origin : "";
      return `${origin}${buildAppUrl(`/sub/${token}`)}?format=${format}`;
    },
    [format],
  );

  const handleCopy = async (member: MemberItem) => {
    const url = buildDirectSubUrl(member.sub_token);
    const ok = await copyToClipboard(url);
    if (ok) {
      setCopiedId(member.id);
      toast.success(`已复制 ${member.name} 的直连订阅`, url);
      window.setTimeout(() => setCopiedId((prev) => (prev === member.id ? null : prev)), 2000);
    } else {
      toast.error("复制失败，请手动选中复制");
    }
  };

  return (
    <div className="space-y-5">
      {/* Unified Distribution Context Strip */}
      <div className="flex flex-wrap items-center justify-between gap-2.5 rounded-lg border border-hairline bg-surface px-4 py-2.5 text-xs text-ink-secondary">
        <div className="flex flex-wrap items-center gap-2">
          <CloudUpload className="h-4 w-4 shrink-0 text-accent" />
          <span>
            统一订阅分发入口：支持免维护直连订阅，也可自动推送至 Sub-Store / GitHub 生成带完整客户端分流规则的配置
          </span>
        </div>
        <Badge tone="accent" className="font-mono tabular-nums">
          覆盖全部 {nodes.length || 1} 个节点（{onlineCount || 1} 在线）
        </Badge>
      </div>

      {/* Direct Member Subscription Links & QR */}
      <Panel
        title="直连订阅链接"
        description="适合免配置直接导入客户端；如需给 Loon / Clash / sing-box 自动附带完整客户端分流规则，推荐使用下方 Sub-Store 推送"
        actions={
          publicSubEnabled && enabledMembers.length > 0 ? (
            <div className="flex items-center gap-2">
              <span className="text-[11px] text-ink-muted">订阅格式</span>
              <Select
                value={format}
                onChange={(e) => setFormat(e.target.value as SubFormat)}
                className="h-8 w-36 text-xs"
                aria-label="选择直连订阅格式"
              >
                {DIRECT_SUB_FORMATS.map((opt) => (
                  <option key={opt.value} value={opt.value}>
                    {opt.label}
                  </option>
                ))}
              </Select>
            </div>
          ) : undefined
        }
      >
        {!publicSubEnabled ? (
          <div className="flex flex-wrap items-center justify-between gap-3 rounded-md border border-hairline bg-recessed px-3.5 py-3 text-xs text-ink-secondary">
            <div className="flex items-center gap-2">
              <ShieldOff className="h-4 w-4 shrink-0 text-ink-muted" />
              <span>
                公开直连订阅入口 <code className="font-mono text-ink">/sub/&#123;token&#125;</code>{" "}
                当前已在「面板设置」中关闭，仅保留下方主动推送分发。
              </span>
            </div>
            {onNavigate && (
              <Button variant="outline" size="xs" onClick={() => onNavigate("/settings")}>
                <Settings className="h-3 w-3" />
                前往开启
              </Button>
            )}
          </div>
        ) : loadingMembers ? (
          <div className="py-4 text-center text-xs text-ink-muted">正在加载成员订阅链接...</div>
        ) : enabledMembers.length === 0 ? (
          <div className="flex flex-wrap items-center justify-between gap-3 rounded-md border border-dashed border-hairline bg-recessed px-3.5 py-3 text-xs text-ink-secondary">
            <div className="flex items-center gap-2">
              <Users className="h-4 w-4 shrink-0 text-ink-muted" />
              <span>当前暂无已启用成员，请先在「成员管理」创建或启用至少一位成员。</span>
            </div>
            {onNavigate && (
              <Button variant="secondary" size="xs" onClick={() => onNavigate("/members")}>
                前往成员管理
              </Button>
            )}
          </div>
        ) : (
          <div className="divide-y divide-hairline rounded-md border border-hairline bg-recessed/50">
            {enabledMembers.map((member) => {
              const subUrl = buildDirectSubUrl(member.sub_token);
              return (
                <div
                  key={member.id}
                  className="flex flex-col gap-2.5 px-3.5 py-2.5 sm:flex-row sm:items-center sm:justify-between"
                >
                  <div className="min-w-0 flex-1">
                    <div className="flex flex-wrap items-center gap-2">
                      <Link2 className="h-3.5 w-3.5 shrink-0 text-accent" />
                      <span className="font-mono text-xs font-semibold text-ink">
                        {member.name}
                      </span>
                      {member.note && (
                        <span className="truncate text-[11px] text-ink-muted">{member.note}</span>
                      )}
                    </div>
                    <div
                      className="mt-1 truncate font-mono text-[11px] text-ink-secondary"
                      title={subUrl}
                    >
                      {subUrl}
                    </div>
                  </div>
                  <div className="flex shrink-0 items-center gap-1.5">
                    <Button
                      variant="secondary"
                      size="xs"
                      onClick={() => void handleCopy(member)}
                    >
                      {copiedId === member.id ? (
                        <Check className="h-3 w-3 text-ok" />
                      ) : (
                        <Copy className="h-3 w-3" />
                      )}
                      {copiedId === member.id ? "已复制" : "复制订阅"}
                    </Button>
                    <Button
                      variant="outline"
                      size="xs"
                      onClick={() => setQrTarget({ name: member.name, url: subUrl })}
                    >
                      <QrCodeIcon className="h-3 w-3" />
                      二维码
                    </Button>
                  </div>
                </div>
              );
            })}
          </div>
        )}
      </Panel>

      {/* Remote Push Targets (Sub-Store / Gist / Repo) */}
      <RemoteSyncTab />

      {/* Direct Subscription QR Modal */}
      <Modal
        open={qrTarget !== null}
        onClose={() => setQrTarget(null)}
        title={`订阅二维码 · ${qrTarget?.name ?? ""}`}
        description="使用 Loon、Shadowrocket 或其他支持订阅导入的客户端扫码即可订阅全集群节点"
        size="md"
        footer={
          <Button variant="secondary" size="sm" onClick={() => setQrTarget(null)}>
            关闭
          </Button>
        }
      >
        {qrTarget && (
          <div className="flex flex-col items-center gap-3 py-2">
            <QrCode value={qrTarget.url} size={220} label={`${qrTarget.name} 订阅二维码`} />
            <div className="w-full break-all rounded-md border border-hairline bg-recessed px-3 py-2 font-mono text-[11px] text-ink-secondary">
              {qrTarget.url}
            </div>
          </div>
        )}
      </Modal>
    </div>
  );
}
