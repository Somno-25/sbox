import { useCallback, useEffect, useRef, useState } from "react";
import { api, buildSSEUrl, isAbortError } from "@/lib/api";
import type {
  ClusterSummary,
  CoreStatus,
  DashboardStreamPayload,
  MetricsSnapshot,
  NodeView,
  SystemInfo,
} from "@/types/api";

export interface ThroughputPoint {
  ts: number;
  up: number;
  down: number;
}

const HISTORY_LENGTH = 60;
const BASE_RETRY_MS = 2500;
const MAX_RETRY_MS = 30000;

function createEmptyHistory(): ThroughputPoint[] {
  const now = Date.now();
  return Array.from({ length: HISTORY_LENGTH }, (_, i) => ({
    ts: now - (HISTORY_LENGTH - 1 - i) * 1000,
    up: 0,
    down: 0,
  }));
}

export interface DashboardLiveState {
  nodeId: number;
  loading: boolean;
  connected: boolean;
  error: string | null;
  node: NodeView | null;
  core: CoreStatus | null;
  metrics: MetricsSnapshot | null;
  system: SystemInfo | null;
  cluster: ClusterSummary | null;
  history: ThroughputPoint[];
  refresh: () => Promise<void>;
}

/**
 * Fetches node summary once when entering a node workbench, and only holds a persistent
 * SSE `/dashboard/stream` connection when `streamMetrics` is true (Status & Logs / Connections).
 * This avoids saturating the browser's HTTP/1.1 6-connection-per-origin limit on other tabs.
 */
export function useDashboardStream(
  enabled: boolean,
  nodeId: number,
  streamMetrics = false,
): DashboardLiveState {
  const [loading, setLoading] = useState(true);
  const [connected, setConnected] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [node, setNode] = useState<NodeView | null>(null);
  const [core, setCore] = useState<CoreStatus | null>(null);
  const [metrics, setMetrics] = useState<MetricsSnapshot | null>(null);
  const [system, setSystem] = useState<SystemInfo | null>(null);
  const [cluster, setCluster] = useState<ClusterSummary | null>(null);
  const [history, setHistory] = useState<ThroughputPoint[]>(() => createEmptyHistory());
  const sourceRef = useRef<EventSource | null>(null);
  const abortRef = useRef<AbortController | null>(null);
  const reqSeqRef = useRef(0);

  const refresh = useCallback(async () => {
    abortRef.current?.abort();
    const ctrl = new AbortController();
    abortRef.current = ctrl;
    const seq = ++reqSeqRef.current;
    try {
      const data = await api.getDashboardSummary(nodeId, ctrl.signal);
      if (seq !== reqSeqRef.current || ctrl.signal.aborted) return;
      setNode(data.node ?? null);
      setCore(data.core);
      setMetrics(data.metrics);
      setSystem(data.system);
      if (data.cluster) setCluster(data.cluster);
      setError(null);
    } catch (err) {
      if (seq !== reqSeqRef.current || ctrl.signal.aborted || isAbortError(err)) return;
      setError(err instanceof Error ? err.message : "加载状态失败");
    } finally {
      if (seq === reqSeqRef.current && !ctrl.signal.aborted) {
        setLoading(false);
      }
    }
  }, [nodeId]);

  useEffect(() => {
    if (!enabled) {
      abortRef.current?.abort();
      setConnected(false);
      return;
    }

    // Immediately clear previous node's state so stale info never lingers on node switch.
    setLoading(true);
    setConnected(false);
    setError(null);
    setNode(null);
    setCore(null);
    setMetrics(null);
    setSystem(null);
    setHistory(createEmptyHistory());
    void refresh();

    return () => {
      abortRef.current?.abort();
    };
  }, [enabled, nodeId, refresh]);

  useEffect(() => {
    if (!enabled || !streamMetrics) {
      setConnected(false);
      sourceRef.current?.close();
      sourceRef.current = null;
      return;
    }

    let closed = false;
    let reconnectTimer: number | null = null;
    let retryDelay = BASE_RETRY_MS;

    const closeSource = () => {
      sourceRef.current?.close();
      sourceRef.current = null;
    };

    const connect = () => {
      if (closed) return;
      closeSource();
      const es = new EventSource(buildSSEUrl("/dashboard/stream", nodeId));
      sourceRef.current = es;

      es.onopen = () => {
        if (closed) return;
        retryDelay = BASE_RETRY_MS;
        setConnected(true);
        setError(null);
      };

      const handleMetrics = (ev: MessageEvent) => {
        if (closed) return;
        try {
          const payload = JSON.parse(ev.data) as DashboardStreamPayload;
          if (payload.node_id && payload.node_id !== nodeId) return;
          if (payload.core) setCore(payload.core);
          if (payload.cluster) setCluster(payload.cluster);
          if (payload.metrics) {
            setMetrics(payload.metrics);
            setHistory((prev) => [
              ...prev.slice(-(HISTORY_LENGTH - 1)),
              {
                ts: Date.now(),
                up: Math.max(0, payload.metrics.up_speed || 0),
                down: Math.max(0, payload.metrics.down_speed || 0),
              },
            ]);
          }
          setConnected(true);
        } catch {
          // Ignore malformed frame
        }
      };

      es.addEventListener("metrics", handleMetrics);
      es.onmessage = handleMetrics;

      es.onerror = () => {
        if (closed) return;
        setConnected(false);
        es.close();
        if (sourceRef.current === es) {
          sourceRef.current = null;
        }
        if (!closed) {
          const delay = retryDelay;
          retryDelay = Math.min(MAX_RETRY_MS, retryDelay * 2);
          reconnectTimer = window.setTimeout(connect, delay);
        }
      };
    };

    const handleBeforeUnload = () => {
      closed = true;
      closeSource();
    };
    window.addEventListener("beforeunload", handleBeforeUnload);
    connect();

    return () => {
      closed = true;
      window.removeEventListener("beforeunload", handleBeforeUnload);
      if (reconnectTimer !== null) window.clearTimeout(reconnectTimer);
      closeSource();
    };
  }, [enabled, nodeId, streamMetrics]);

  return {
    nodeId,
    loading,
    connected,
    error,
    node,
    core,
    metrics,
    system,
    cluster,
    history,
    refresh,
  };
}
