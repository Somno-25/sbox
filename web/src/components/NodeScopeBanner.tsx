import type { AppRoute } from "@/components/AppShell";

interface NodeScopeBannerProps {
  onNavigate?: (route: AppRoute) => void;
  offlineHint?: string;
}

// NodeWorkbench renders the unified node status & offline strip above all node tabs.
export function NodeScopeBanner(_props: NodeScopeBannerProps) {
  return null;
}
