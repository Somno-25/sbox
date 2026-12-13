import { useEffect, useState } from "react";
import { Cloud, GitBranch, Layers } from "lucide-react";
import { cn } from "@/lib/cn";
import { UpstreamsProxiesTab } from "@/components/routing/UpstreamsProxiesTab";
import { WarpOutboundsTab } from "@/components/routing/WarpOutboundsTab";
import { VisualRoutingTab } from "@/components/routing/VisualRoutingTab";
import type { AppRoute } from "@/components/AppShell";

type RoutingTab = "rules" | "upstreams" | "warp";

interface RoutingPageProps {
  onNavigate?: (route: AppRoute, search?: string) => void;
}

function readRoutingTabFromURL(): RoutingTab {
  if (typeof window !== "undefined") {
    const t = new URLSearchParams(window.location.search).get("tab");
    if (t === "rules" || t === "upstreams" || t === "warp") return t;
  }
  return "rules";
}

export function RoutingPage({ onNavigate }: RoutingPageProps) {
  const [activeTab, setActiveTabState] = useState<RoutingTab>(() => readRoutingTabFromURL());
  const [refreshSignal, setRefreshSignal] = useState(0);

  const setActiveTab = (next: RoutingTab) => {
    setActiveTabState(next);
    const params = new URLSearchParams(window.location.search);
    params.set("tab", next);
    window.history.pushState(null, "", `${window.location.pathname}?${params.toString()}`);
  };

  useEffect(() => {
    const onPop = () => setActiveTabState(readRoutingTabFromURL());
    window.addEventListener("popstate", onPop);
    return () => window.removeEventListener("popstate", onPop);
  }, []);

  const notifyOutboundsChanged = () => {
    setRefreshSignal((n) => n + 1);
  };

  return (
    <div className="space-y-5">
      {/* Segmented 3-tab navigation bar (most-used Visual Routing Rules first) */}
      <div role="tablist" className="flex flex-wrap items-center gap-1 border-b border-hairline">
        {(
          [
            { id: "rules", label: "VPS 出站分流规则", icon: GitBranch },
            { id: "upstreams", label: "上游订阅与落地切换", icon: Layers },
            { id: "warp", label: "一键 WARP 与自定义出站", icon: Cloud },
          ] as const
        ).map((tab) => {
          const Icon = tab.icon;
          const active = activeTab === tab.id;
          return (
            <button
              key={tab.id}
              type="button"
              role="tab"
              aria-selected={active}
              onClick={() => setActiveTab(tab.id)}
              className={cn(
                "-mb-px inline-flex items-center gap-2 border-b-2 px-4 py-2.5 text-sm font-medium transition-colors",
                active
                  ? "border-accent text-accent"
                  : "border-transparent text-ink-secondary hover:text-ink",
              )}
            >
              <Icon className="h-4 w-4" />
              {tab.label}
            </button>
          );
        })}
      </div>

      {activeTab === "upstreams" && (
        <UpstreamsProxiesTab onOutboundsChanged={notifyOutboundsChanged} />
      )}
      {activeTab === "warp" && (
        <WarpOutboundsTab
          onOutboundsChanged={notifyOutboundsChanged}
          onSwitchTab={setActiveTab}
        />
      )}
      {activeTab === "rules" && (
        <VisualRoutingTab
          refreshSignal={refreshSignal}
          onNavigate={onNavigate}
          onSwitchTab={setActiveTab}
        />
      )}
    </div>
  );
}
