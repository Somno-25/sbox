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
