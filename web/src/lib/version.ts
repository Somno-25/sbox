import type { PanelUpdateCheckResult } from "@/types/api";

const UPDATE_CACHE_KEY = "sbox_panel_update_check_v1";
const UPDATE_CACHE_TTL_MS = 10 * 60 * 1000;

interface CachedUpdateCheck {
  checkedAt: number;
  data: PanelUpdateCheckResult;
}

/**
 * Strips leading "v"/"V" and whitespace for consistent version comparison.
 */
export function normalizeVersion(raw?: string | null): string {
  if (!raw) return "";
  return raw.trim().replace(/^v+/i, "");
}

/**
 * Formats a version string for display (e.g. "1.3.0" -> "v1.3.0", "dev" -> "dev").
 */
export function formatVersionTag(raw?: string | null): string {
  const trimmed = (raw || "").trim();
  if (!trimmed) return "";
  if (/^dev\b/i.test(trimmed)) return trimmed;
  return `v${normalizeVersion(trimmed)}`;
}

export function readCachedUpdateCheck(): PanelUpdateCheckResult | null {
  try {
    const raw = sessionStorage.getItem(UPDATE_CACHE_KEY);
    if (!raw) return null;
    const parsed = JSON.parse(raw) as CachedUpdateCheck;
    if (!parsed || typeof parsed.checkedAt !== "number" || !parsed.data) return null;
    if (Date.now() - parsed.checkedAt > UPDATE_CACHE_TTL_MS) return null;
    return parsed.data;
  } catch {
    return null;
  }
}

export function writeCachedUpdateCheck(data: PanelUpdateCheckResult | null): void {
  try {
    if (!data) {
      sessionStorage.removeItem(UPDATE_CACHE_KEY);
      return;
    }
    const payload: CachedUpdateCheck = { checkedAt: Date.now(), data };
    sessionStorage.setItem(UPDATE_CACHE_KEY, JSON.stringify(payload));
  } catch {
    // Ignore storage errors in restricted contexts
  }
}

const CORE_LATEST_CACHE_KEY = "sbox_panel_core_latest_v1";
const CORE_LATEST_TTL_MS = 15 * 60 * 1000;

export function readCachedCoreLatest(): string | null {
  try {
    const raw = sessionStorage.getItem(CORE_LATEST_CACHE_KEY);
    if (!raw) return null;
    const parsed = JSON.parse(raw) as { checkedAt?: number; tag?: string };
    if (!parsed || typeof parsed.checkedAt !== "number" || !parsed.tag) return null;
    if (Date.now() - parsed.checkedAt > CORE_LATEST_TTL_MS) return null;
    return parsed.tag;
  } catch {
    return null;
  }
}

export function writeCachedCoreLatest(tag: string | null): void {
  try {
    if (!tag) {
      sessionStorage.removeItem(CORE_LATEST_CACHE_KEY);
      return;
    }
    sessionStorage.setItem(
      CORE_LATEST_CACHE_KEY,
      JSON.stringify({ checkedAt: Date.now(), tag }),
    );
  } catch {
    // Ignore storage errors
  }
}

/**
 * Compares two semver-like strings (e.g. "1.14.5" vs "v1.14.6").
 * Returns >0 if a > b, <0 if a < b, 0 if equal or non-numeric.
 */
export function compareVersions(a?: string | null, b?: string | null): number {
  const parse = (raw?: string | null) =>
    normalizeVersion(raw)
      .split("-")[0]
      .split(".")
      .map((part) => Number.parseInt(part, 10))
      .filter((n) => Number.isFinite(n));
  const pa = parse(a);
  const pb = parse(b);
  if (pa.length === 0 || pb.length === 0) return 0;
  const len = Math.max(pa.length, pb.length);
  for (let i = 0; i < len; i++) {
    const va = pa[i] ?? 0;
    const vb = pb[i] ?? 0;
    if (va !== vb) return va - vb;
  }
  return 0;
}
