import { CloudUpload } from "lucide-react";
import { useNode } from "@/contexts/NodeContext";
import { Badge } from "@/components/ui/primitives";
import { RemoteSyncTab } from "@/components/subscriptions/RemoteSyncTab";

export function SubscriptionsPage() {
  const { nodes } = useNode();
  const onlineCount = nodes.filter((n) => n.online).length;

  return (
    <div className="space-y-5">
      {/* Remote Sync Context Strip */}
      <div className="flex flex-wrap items-center justify-between gap-2.5 rounded-lg border border-hairline bg-surface px-4 py-2.5 text-xs text-ink-secondary">
        <div className="flex flex-wrap items-center gap-2">
          <CloudUpload className="h-4 w-4 shrink-0 text-accent" />
          <span>将全集群节点自动推送至 Sub-Store、GitHub Gist 或私有仓库，生成带客户端分流规则的订阅</span>
        </div>
        <Badge tone="accent" className="font-mono tabular-nums">
          覆盖全部 {nodes.length || 1} 个节点（{onlineCount || 1} 在线）
        </Badge>
      </div>

      <RemoteSyncTab />
    </div>
  );
}
