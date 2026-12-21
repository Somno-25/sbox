import React, { useEffect, useState } from "react";
import {
  ArrowUpCircle,
  ChevronLeft,
  ChevronRight,
  CloudUpload,
  KeyRound,
  LogOut,
  Menu,
  Moon,
  Plus,
  Server,
  Settings,
  Sun,
  Users,
  X,
} from "lucide-react";
import { api } from "@/lib/api";
import { cn } from "@/lib/cn";
import {
  formatVersionTag,
  readCachedUpdateCheck,
  writeCachedUpdateCheck,
} from "@/lib/version";
import { useTheme } from "@/contexts/ThemeContext";
import { useAuth } from "@/contexts/AuthContext";
import { useNode } from "@/contexts/NodeContext";
import { Button, StatusDot } from "@/components/ui/primitives";
import { PanelUpgradeModal } from "@/components/PanelUpgradeModal";
import { AddNodeModal } from "@/components/AddNodeModal";
import type { PanelUpdateCheckResult } from "@/types/api";

export type ViewMode = "master" | "node";

export type MasterRoute = "/" | "/members" | "/subscriptions" | "/settings";

export type NodeRoute =
  | "/inbounds"
  | "/routing"
  | "/certs"
  | "/core"
  | "/node/dashboard"
  | "/connections";

export type AppRoute = MasterRoute | NodeRoute;

interface NavItem {
  route: MasterRoute;
  label: string;
  icon: React.ComponentType<{ className?: string }>;
}

export const MASTER_NAV_ITEMS: NavItem[] = [
  { route: "/", label: "集群总览", icon: Server },
  { route: "/subscriptions", label: "订阅与分发", icon: CloudUpload },
  { route: "/members", label: "成员管理", icon: Users },
  { route: "/settings", label: "面板设置", icon: Settings },
];

const MASTER_ROUTE_SET: ReadonlySet<AppRoute> = new Set([
  "/",
  "/members",
  "/subscriptions",
  "/settings",
]);

export function getViewMode(route: AppRoute): ViewMode {
  return MASTER_ROUTE_SET.has(route) ? "master" : "node";
}

export const ROUTE_TITLES: Record<AppRoute, string> = {
  "/": "集群总览",
  "/members": "成员管理",
  "/subscriptions": "订阅与分发",
  "/settings": "面板设置",
  "/inbounds": "入站节点",
  "/routing": "出站与分流",
  "/certs": "证书",
  "/core": "状态与日志",
  "/node/dashboard": "状态与日志",
  "/connections": "状态与日志",
};

interface AppShellProps {
  route: AppRoute;
  onNavigate: (route: AppRoute, search?: string) => void;
  children: React.ReactNode;
}

const SIDEBAR_COLLAPSED_KEY = "sbox_panel_sidebar_collapsed";

export function AppShell({ route, onNavigate, children }: AppShellProps) {
  const [collapsed, setCollapsed] = useState<boolean>(() => {
    try {
      return localStorage.getItem(SIDEBAR_COLLAPSED_KEY) === "1";
    } catch {
      return false;
    }
  });
  const setCollapsedPersist = (next: boolean) => {
    setCollapsed(next);
    try {
      localStorage.setItem(SIDEBAR_COLLAPSED_KEY, next ? "1" : "0");
    } catch {
      // Ignore storage errors
    }
  };
  const [mobileOpen, setMobileOpen] = useState(false);
  const [fallbackVersion, setFallbackVersion] = useState("");
  const [updateCheck, setUpdateCheck] = useState<PanelUpdateCheckResult | null>(() =>
    readCachedUpdateCheck(),
  );
  const [upgradeModalOpen, setUpgradeModalOpen] = useState(false);
  const [addNodeOpen, setAddNodeOpen] = useState(false);

  const { theme, toggleTheme } = useTheme();
  const { status, logout } = useAuth();
  const { nodes, activeNode, activeNodeId, setActiveNodeId } = useNode();

  const viewMode = getViewMode(route);
  const displayVersion = formatVersionTag(status?.panel_version || fallbackVersion);
  const onlineCount = nodes.filter((n) => n.online).length;

  useEffect(() => {
    if (status?.panel_version) return;
    let cancelled = false;
    api
      .getPanelVersion()
      .then((res) => {
        if (!cancelled && res.current_version) {
          setFallbackVersion(res.current_version);
        }
      })
      .catch(() => {
        // Ignore version fallback errors
      });
    return () => {
      cancelled = true;
    };
  }, [status?.panel_version]);

  useEffect(() => {
    if (updateCheck) return;
    let cancelled = false;
    const timer = window.setTimeout(() => {
      api
        .checkPanelUpdate()
        .then((res) => {
          if (!cancelled) {
            setUpdateCheck(res);
            writeCachedUpdateCheck(res);
          }
        })
        .catch(() => {
          // Silent background update check
        });
    }, 1500);
    return () => {
      cancelled = true;
      window.clearTimeout(timer);
    };
  }, [updateCheck]);

  const handleSelectMaster = (target: MasterRoute) => {
    onNavigate(target);
    setMobileOpen(false);
  };

  const handleSelectNode = (nodeId: number) => {
    setActiveNodeId(nodeId);
    if (viewMode === "master") {
      onNavigate("/inbounds");
    }
    setMobileOpen(false);
  };

  const renderSidebarContent = (isCompact: boolean) => (
    <div className="flex h-full flex-col">
      {/* Brand header */}
      <div
        className={cn(
          "flex h-14 items-center border-b border-hairline px-3.5",
          isCompact ? "justify-center" : "justify-between",
        )}
      >
        <button
          type="button"
          onClick={() => handleSelectMaster("/")}
          className="flex items-center gap-2.5 text-left focus:outline-none"
          title="返回集群总览"
        >
          <svg className="h-7 w-7 shrink-0" viewBox="0 0 32 32" aria-hidden="true">
            <rect
              width="32"
              height="32"
              rx="6"
              className="fill-recessed stroke-hairline-strong"
              strokeWidth="1.2"
            />
            <path
              d="M8.5 21L13.8 11.5L18.2 18L23 11"
              fill="none"
              className="stroke-accent"
              strokeWidth="2.3"
              strokeLinecap="round"
              strokeLinejoin="round"
            />
            <circle cx="23" cy="11" r="2.2" className="fill-ok" />
          </svg>
          {!isCompact && (
            <div className="min-w-0">
              <div className="flex items-center gap-1.5">
                <span className="font-mono text-sm font-semibold tracking-tight text-ink">
                  sbox-panel
                </span>
                {displayVersion && (
                  <span className="rounded border border-hairline bg-recessed px-1.5 py-0.2 font-mono text-[10px] font-medium text-accent">
                    {displayVersion}
                  </span>
                )}
              </div>
              <div className="truncate font-mono text-[10px] text-ink-muted">
                {nodes.length > 0
                  ? `${onlineCount}/${nodes.length} 节点在线`
                  : "sing-box 控制面板"}
              </div>
            </div>
          )}
        </button>

        {!isCompact && (
          <button
            type="button"
            onClick={() => setCollapsedPersist(true)}
            className="hidden rounded p-1 text-ink-muted hover:bg-surface-hover hover:text-ink lg:inline-flex"
            title="收起侧栏"
            aria-label="收起侧栏"
          >
            <ChevronLeft className="h-4 w-4" />
          </button>
        )}
      </div>

      {/* Permanent 2-Group Navigation: Global Control + VPS Nodes */}
      <nav
        className="flex-1 space-y-5 overflow-y-auto px-2.5 py-4"
        aria-label="主控与节点导航"
      >
        {/* Group 1: Global Control */}
        <div>
          {!isCompact && (
            <div className="mb-1.5 px-2.5 text-[11px] font-medium text-ink-muted">
              全局控制
            </div>
          )}
          <div className="space-y-0.5">
            {MASTER_NAV_ITEMS.map((item) => {
              const Icon = item.icon;
              const active = viewMode === "master" && route === item.route;
              return (
                <button
                  key={item.route}
                  type="button"
                  onClick={() => handleSelectMaster(item.route)}
                  title={isCompact ? item.label : undefined}
                  className={cn(
                    "flex w-full items-center justify-between gap-2.5 rounded-md px-2.5 py-2 text-sm transition-colors",
                    isCompact && "justify-center px-0",
                    active
                      ? "bg-accent-muted font-medium text-accent"
                      : "text-ink-secondary hover:bg-surface-hover hover:text-ink",
                  )}
                >
                  <span className="flex items-center gap-2.5 truncate">
                    <Icon className="h-4 w-4 shrink-0" />
                    {!isCompact && <span className="truncate">{item.label}</span>}
                  </span>
                  {!isCompact && item.route === "/" && nodes.length > 0 && (
                    <span className="rounded border border-hairline bg-recessed px-1.5 py-0.2 font-mono text-[10px] text-ink-secondary tabular-nums">
                      {onlineCount}/{nodes.length}
                    </span>
                  )}
                </button>
              );
            })}
          </div>
        </div>

        {/* Group 2: VPS Nodes Direct Switcher */}
        <div className="border-t border-hairline pt-4">
          {!isCompact && (
            <div className="mb-1.5 flex items-center justify-between px-2.5">
              <span className="text-[11px] font-medium text-ink-muted">VPS 节点</span>
              <button
                type="button"
                onClick={() => {
                  setAddNodeOpen(true);
                  setMobileOpen(false);
                }}
                className="inline-flex items-center gap-0.5 rounded px-1.5 py-0.5 text-[11px] font-medium text-accent transition-colors hover:bg-accent-muted"
                title="添加远程 VPS 节点"
              >
                <Plus className="h-3 w-3" />
                <span>添加</span>
              </button>
            </div>
          )}

          <div className="space-y-0.5">
            {nodes.map((node) => {
              const active = viewMode === "node" && activeNodeId === node.id;
              const monogram = node.name.slice(0, 2).toUpperCase();
              return (
                <button
                  key={node.id}
                  type="button"
                  onClick={() => handleSelectNode(node.id)}
                  title={
                    isCompact
                      ? `${node.name} (${node.public_ipv4 || (node.online ? "在线" : "离线")})`
                      : undefined
                  }
                  className={cn(
                    "flex w-full items-center justify-between gap-2 rounded-md transition-colors",
                    isCompact ? "justify-center py-1.5" : "px-2.5 py-2 text-left",
                    active
                      ? "bg-accent-muted font-medium text-accent"
                      : "text-ink-secondary hover:bg-surface-hover hover:text-ink",
                  )}
                >
                  {isCompact ? (
                    <span className="relative flex h-7 w-7 items-center justify-center rounded border border-hairline bg-recessed font-mono text-[10px] font-semibold">
                      {monogram}
                      <span className="absolute -right-0.5 -top-0.5">
                        <StatusDot state={node.online ? "ok" : "idle"} className="h-2 w-2" />
                      </span>
                    </span>
                  ) : (
                    <>
                      <span className="flex min-w-0 items-center gap-2">
                        <StatusDot state={node.online ? "ok" : "idle"} />
                        <span className="truncate font-mono text-xs">{node.name}</span>
                        {node.is_local ? (
                          <span className="shrink-0 rounded border border-hairline bg-recessed px-1 py-0 text-[10px] font-normal text-ink-muted">
                            本机
                          </span>
                        ) : !node.online ? (
                          <span className="shrink-0 text-[10px] font-normal text-ink-muted">
                            离线
                          </span>
                        ) : null}
                      </span>
                      <span
                        className="shrink-0 font-mono text-[10px] text-ink-muted tabular-nums"
                        title={`${node.inbound_count} 条入站`}
                      >
                        {node.inbound_count}
                      </span>
                    </>
                  )}
                </button>
              );
            })}

            {isCompact && (
              <button
                type="button"
                onClick={() => setAddNodeOpen(true)}
                title="添加远程 VPS 节点"
                className="flex w-full items-center justify-center rounded-md py-1.5 text-ink-muted transition-colors hover:bg-surface-hover hover:text-accent"
              >
                <Plus className="h-4 w-4" />
              </button>
            )}
          </div>
        </div>
      </nav>

      {/* Footer account strip */}
      <div className="border-t border-hairline p-2.5">
        {isCompact ? (
          <div className="flex flex-col items-center gap-1.5">
            <button
              type="button"
              onClick={() => setCollapsedPersist(false)}
              className="hidden rounded p-1.5 text-ink-muted hover:bg-surface-hover hover:text-ink lg:inline-flex"
              title="展开侧栏"
              aria-label="展开侧栏"
            >
              <ChevronRight className="h-4 w-4" />
            </button>
            <button
              type="button"
              onClick={() => void logout()}
              className="rounded p-1.5 text-ink-muted hover:bg-surface-hover hover:text-danger"
              title="退出登录"
              aria-label="退出登录"
            >
              <LogOut className="h-4 w-4" />
            </button>
          </div>
        ) : (
          <div className="flex items-center justify-between gap-2 rounded-md bg-recessed px-2.5 py-2">
            <div className="flex min-w-0 items-center gap-2">
              <div className="flex h-7 w-7 shrink-0 items-center justify-center rounded border border-hairline bg-surface font-mono text-xs font-semibold text-accent">
                {(status?.username || "A").slice(0, 1).toUpperCase()}
              </div>
              <div className="min-w-0">
                <div className="truncate text-xs font-medium text-ink">
                  {status?.username || "admin"}
                </div>
                <div className="flex items-center gap-1 text-[10px] text-ink-muted">
                  <KeyRound className="h-2.5 w-2.5" />
                  <span>{status?.totp_enabled ? "2FA 已启用" : "单因素登录"}</span>
                </div>
              </div>
            </div>
            <button
              type="button"
              onClick={() => void logout()}
              className="rounded p-1.5 text-ink-muted hover:bg-surface hover:text-danger"
              title="退出登录"
              aria-label="退出登录"
            >
              <LogOut className="h-3.5 w-3.5" />
            </button>
          </div>
        )}
      </div>
    </div>
  );

  return (
    <div className="flex min-h-screen bg-canvas text-ink">
      {/* Desktop sidebar */}
      <aside
        className={cn(
          "hidden shrink-0 border-r border-hairline bg-surface transition-[width] duration-150 lg:block",
          collapsed ? "w-16" : "w-60",
        )}
      >
        <div className="sticky top-0 h-screen">{renderSidebarContent(collapsed)}</div>
      </aside>

      {/* Mobile drawer */}
      {mobileOpen && (
        <div className="fixed inset-0 z-40 flex lg:hidden">
          <div
            className="fixed inset-0 bg-black/55 backdrop-blur-[1px]"
            onClick={() => setMobileOpen(false)}
          />
          <aside className="relative z-50 w-64 border-r border-hairline bg-surface">
            <button
              type="button"
              onClick={() => setMobileOpen(false)}
              className="absolute right-3 top-3.5 rounded p-1 text-ink-muted hover:text-ink"
              aria-label="关闭菜单"
            >
              <X className="h-4 w-4" />
            </button>
            {renderSidebarContent(false)}
          </aside>
        </div>
      )}

      {/* Main viewport */}
      <div className="flex min-w-0 flex-1 flex-col">
        {/* Clean, minimal top header bar */}
        <header className="sticky top-0 z-20 flex h-14 items-center justify-between gap-2.5 border-b border-hairline bg-surface/95 px-4 backdrop-blur-sm sm:px-6">
          <div className="flex min-w-0 items-center gap-2.5">
            <button
              type="button"
              onClick={() => setMobileOpen(true)}
              className="rounded-md p-1.5 text-ink-secondary hover:bg-surface-hover hover:text-ink lg:hidden"
              aria-label="打开导航菜单"
            >
              <Menu className="h-5 w-5" />
            </button>

            {viewMode === "node" && activeNode ? (
              <div className="flex min-w-0 items-center gap-2 text-sm sm:text-base">
                <span className="max-w-[140px] truncate font-mono font-semibold text-ink sm:max-w-[200px]">
                  {activeNode.name}
                </span>
                <span className="text-ink-muted">/</span>
                <h1 className="truncate font-medium text-ink-secondary">
                  {ROUTE_TITLES[route]}
                </h1>
              </div>
            ) : (
              <h1 className="truncate text-sm font-semibold text-ink sm:text-base">
                {ROUTE_TITLES[route]}
              </h1>
            )}
          </div>

          <div className="flex items-center gap-2">
            {updateCheck?.has_update && updateCheck.latest_version && (
              <button
                type="button"
                onClick={() => setUpgradeModalOpen(true)}
                className="inline-flex items-center gap-1.5 rounded-md border border-accent/45 bg-accent/10 px-2.5 py-1 font-mono text-xs font-medium text-accent transition-colors hover:bg-accent/20"
                title="点击查看新版发布日志并原地升级"
              >
                <ArrowUpCircle className="h-3.5 w-3.5" />
                <span>↑ {formatVersionTag(updateCheck.latest_version)} 可升级</span>
              </button>
            )}

            <Button
              type="button"
              variant="ghost"
              size="icon"
              onClick={toggleTheme}
              title={theme === "dark" ? "切换到浅色界面" : "切换到深色界面"}
              aria-label="切换配色模式"
            >
              {theme === "dark" ? <Sun className="h-4 w-4" /> : <Moon className="h-4 w-4" />}
            </Button>
          </div>
        </header>

        <main className="mx-auto w-full max-w-7xl flex-1 px-4 py-5 sm:px-6 sm:py-6">
          {children}
        </main>
      </div>

      <PanelUpgradeModal
        open={upgradeModalOpen}
        onClose={() => setUpgradeModalOpen(false)}
        initialCheck={updateCheck}
        onCheckResult={(res) => setUpdateCheck(res)}
      />

      <AddNodeModal open={addNodeOpen} onClose={() => setAddNodeOpen(false)} />
    </div>
  );
}
