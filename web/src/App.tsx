import { lazy, Suspense, useCallback, useEffect, useState } from "react";
import { AlertCircle, Loader2, RefreshCw } from "lucide-react";
import { buildAppUrl, getRelativeRoute } from "@/lib/basePath";
import { ThemeProvider } from "@/contexts/ThemeContext";
import { AuthProvider, useAuth } from "@/contexts/AuthContext";
import { NodeProvider, useNode } from "@/contexts/NodeContext";
import { ToastProvider } from "@/components/ui/Toast";
import { Button } from "@/components/ui/primitives";
import { AppShell, getViewMode, ROUTE_TITLES, type AppRoute } from "@/components/AppShell";
import { NodeWorkbench } from "@/components/NodeWorkbench";
import { useDashboardStream } from "@/hooks/useDashboardStream";

const SetupPage = lazy(() => import("@/pages/SetupPage").then((m) => ({ default: m.SetupPage })));
const LoginPage = lazy(() => import("@/pages/LoginPage").then((m) => ({ default: m.LoginPage })));
const NodesPage = lazy(() => import("@/pages/NodesPage").then((m) => ({ default: m.NodesPage })));
const InboundsPage = lazy(() =>
  import("@/pages/InboundsPage").then((m) => ({ default: m.InboundsPage })),
);
const MembersPage = lazy(() =>
  import("@/pages/MembersPage").then((m) => ({ default: m.MembersPage })),
);
const CertificatesPage = lazy(() =>
  import("@/pages/CertificatesPage").then((m) => ({ default: m.CertificatesPage })),
);
const RoutingPage = lazy(() =>
  import("@/pages/RoutingPage").then((m) => ({ default: m.RoutingPage })),
);
const SubscriptionsPage = lazy(() =>
  import("@/pages/SubscriptionsPage").then((m) => ({ default: m.SubscriptionsPage })),
);
const CoreLogsPage = lazy(() =>
  import("@/pages/CoreLogsPage").then((m) => ({ default: m.CoreLogsPage })),
);
const SettingsPage = lazy(() =>
  import("@/pages/SettingsPage").then((m) => ({ default: m.SettingsPage })),
);

function PageFallback() {
  return (
    <div className="flex min-h-[240px] items-center justify-center text-ink-secondary">
      <div className="flex items-center gap-2 text-xs">
        <Loader2 className="h-4 w-4 animate-spin text-accent" />
        <span className="font-mono">加载模块中...</span>
      </div>
    </div>
  );
}

const VALID_ROUTES: ReadonlySet<AppRoute> = new Set([
  "/",
  "/members",
  "/subscriptions",
  "/settings",
  "/inbounds",
  "/certs",
  "/routing",
  "/core",
  "/node/dashboard",
  "/connections",
]);

function parseRoute(): AppRoute {
  const rel = getRelativeRoute();
  if (rel === "/nodes") return "/";
  if (rel === "/sync") return "/subscriptions";
  if (rel === "/dashboard") return "/core";
  return VALID_ROUTES.has(rel as AppRoute) ? (rel as AppRoute) : "/";
}

function NodeWorkspaceContainer({
  nodeId,
  route,
  onNavigate,
}: {
  nodeId: number;
  route: AppRoute;
  onNavigate: (next: AppRoute, search?: string) => void;
}) {
  const streamMetrics =
    route === "/core" || route === "/node/dashboard" || route === "/connections";
  const live = useDashboardStream(true, nodeId, streamMetrics);

  return (
    <NodeWorkbench route={route} onNavigate={onNavigate} live={live}>
      <Suspense fallback={<PageFallback />}>
        {route === "/inbounds" && <InboundsPage onNavigate={onNavigate} />}
        {route === "/routing" && <RoutingPage onNavigate={onNavigate} />}
        {route === "/certs" && <CertificatesPage onNavigate={onNavigate} />}
        {(route === "/core" || route === "/node/dashboard" || route === "/connections") && (
          <CoreLogsPage live={live} route={route} onNavigate={onNavigate} />
        )}
      </Suspense>
    </NodeWorkbench>
  );
}

function WorkspaceShell() {
  const [route, setRoute] = useState<AppRoute>(() => parseRoute());
  const { activeNodeId, activeNode, setActiveNodeId } = useNode();
  const viewMode = getViewMode(route);

  // Normalize unknown or alias URLs on initial load without adding a history entry.
  useEffect(() => {
    const rel = getRelativeRoute();
    const expectedPath = buildAppUrl(route);
    if (rel !== route && window.location.pathname !== expectedPath) {
      window.history.replaceState(null, "", expectedPath + window.location.search);
    }
  }, [route]);

  // Keep ?node=<id> synced in URL when in node mode so links & refreshes preserve the active VPS.
  useEffect(() => {
    if (viewMode !== "node") return;
    const params = new URLSearchParams(window.location.search);
    if (params.get("node") !== String(activeNodeId)) {
      params.set("node", String(activeNodeId));
      const nextUrl = `${buildAppUrl(route)}?${params.toString()}`;
      window.history.replaceState(null, "", nextUrl);
    }
  }, [viewMode, route, activeNodeId]);

  // Keep browser tab title accurate for the current page & node.
  useEffect(() => {
    const title = ROUTE_TITLES[route] || "sbox-panel";
    document.title =
      viewMode === "node" && activeNode
        ? `${activeNode.name} · ${title} · sbox-panel`
        : `${title} · sbox-panel`;
  }, [route, viewMode, activeNode]);

  useEffect(() => {
    const onPopState = () => {
      const nextRoute = parseRoute();
      setRoute(nextRoute);
      const qsNode = new URLSearchParams(window.location.search).get("node");
      if (qsNode) {
        const parsed = Number.parseInt(qsNode, 10);
        if (Number.isFinite(parsed) && parsed > 0) {
          setActiveNodeId(parsed);
        }
      }
    };
    window.addEventListener("popstate", onPopState);
    return () => window.removeEventListener("popstate", onPopState);
  }, [setActiveNodeId]);

  const navigate = useCallback(
    (next: AppRoute, search?: string) => {
      setRoute(next);
      const nextViewMode = getViewMode(next);
      const params = new URLSearchParams(search ? search.replace(/^\?/, "") : "");
      if (nextViewMode === "node" && !params.has("node") && activeNodeId > 0) {
        params.set("node", String(activeNodeId));
      }
      const qs = params.toString();
      const targetUrl = `${buildAppUrl(next)}${qs ? `?${qs}` : ""}`;
      if (window.location.pathname + window.location.search !== targetUrl) {
        window.history.pushState(null, "", targetUrl);
      }
      window.scrollTo({ top: 0, behavior: "instant" as ScrollBehavior });
    },
    [activeNodeId],
  );

  return (
    <AppShell route={route} onNavigate={navigate}>
      {/* Master Mode Pages */}
      {viewMode === "master" && (
        <Suspense fallback={<PageFallback />}>
          {route === "/" && <NodesPage onNavigate={navigate} />}
          {route === "/members" && <MembersPage />}
          {route === "/subscriptions" && <SubscriptionsPage onNavigate={navigate} />}
          {route === "/settings" && <SettingsPage />}
        </Suspense>
      )}

      {/* Node Mode Pages (Pure 4-Tab Workload Workbench, keyed by nodeId for instant switch) */}
      {viewMode === "node" && (
        <NodeWorkspaceContainer
          key={activeNodeId}
          nodeId={activeNodeId}
          route={route}
          onNavigate={navigate}
        />
      )}
    </AppShell>
  );
}

function AuthenticatedWorkspace() {
  return (
    <NodeProvider>
      <WorkspaceShell />
    </NodeProvider>
  );
}

function AuthGate() {
  const { loading, error, status, refresh } = useAuth();

  if (loading) {
    return (
      <div className="flex min-h-screen items-center justify-center bg-canvas text-ink-secondary">
        <div className="flex items-center gap-2.5 text-sm">
          <Loader2 className="h-4 w-4 animate-spin text-accent" />
          <span className="font-mono">正在连接 sbox-panel 控制面...</span>
        </div>
      </div>
    );
  }

  if (error && !status) {
    return (
      <div className="flex min-h-screen items-center justify-center bg-canvas p-4 text-ink">
        <div className="w-full max-w-md rounded-lg border border-hairline bg-surface p-6 text-center">
          <AlertCircle className="mx-auto h-7 w-7 text-danger" />
          <h1 className="mt-3 text-base font-semibold">无法连接至面板后端</h1>
          <p className="mt-1.5 text-xs text-ink-secondary">{error}</p>
          <Button
            variant="secondary"
            size="sm"
            className="mt-4"
            onClick={() => void refresh()}
          >
            <RefreshCw className="h-3.5 w-3.5" />
            重新检测
          </Button>
        </div>
      </div>
    );
  }

  if (!status?.initialized) {
    return (
      <Suspense fallback={<PageFallback />}>
        <SetupPage />
      </Suspense>
    );
  }

  if (!status.authenticated) {
    return (
      <Suspense fallback={<PageFallback />}>
        <LoginPage />
      </Suspense>
    );
  }

  return <AuthenticatedWorkspace />;
}

export function App() {
  return (
    <ThemeProvider>
      <ToastProvider>
        <AuthProvider>
          <AuthGate />
        </AuthProvider>
      </ToastProvider>
    </ThemeProvider>
  );
}
