"use client";

const memCache = new Map<string, { ts: number; data: unknown }>();
const STORAGE_PREFIX = "rebench_swr_v1:";

export interface CacheEntry<T> {
  data: T;
  ts: number;
  fresh: boolean;
}

export function getCached<T>(key: string, maxAgeMs = 15_000): CacheEntry<T> | null {
  const now = Date.now();
  const mem = memCache.get(key);
  if (mem) {
    return {
      data: mem.data as T,
      ts: mem.ts,
      fresh: now - mem.ts < maxAgeMs,
    };
  }
  if (typeof window !== "undefined") {
    try {
      const raw = window.sessionStorage.getItem(STORAGE_PREFIX + key);
      if (raw) {
        const parsed = JSON.parse(raw) as { ts?: number; data?: T };
        if (parsed && typeof parsed.ts === "number" && parsed.data !== undefined) {
          memCache.set(key, { ts: parsed.ts, data: parsed.data });
          return {
            data: parsed.data,
            ts: parsed.ts,
            fresh: now - parsed.ts < maxAgeMs,
          };
        }
      }
    } catch {
      // Ignore storage parse or quota errors
    }
  }
  return null;
}

export function setCached<T>(key: string, data: T): void {
  const ts = Date.now();
  memCache.set(key, { ts, data });
  if (typeof window !== "undefined") {
    try {
      const serialized = JSON.stringify({ ts, data });
      // Guard sessionStorage against huge payloads (> 512KB)
      if (serialized.length <= 512 * 1024) {
        window.sessionStorage.setItem(STORAGE_PREFIX + key, serialized);
      }
    } catch {
      // Ignore storage quota errors
    }
  }
}

export function invalidateCache(prefix: string): void {
  for (const k of Array.from(memCache.keys())) {
    if (k.startsWith(prefix)) {
      memCache.delete(k);
    }
  }
  if (typeof window !== "undefined") {
    try {
      const fullPrefix = STORAGE_PREFIX + prefix;
      const toRemove: string[] = [];
      for (let i = 0; i < window.sessionStorage.length; i++) {
        const k = window.sessionStorage.key(i);
        if (k && k.startsWith(fullPrefix)) {
          toRemove.push(k);
        }
      }
      for (const k of toRemove) {
        window.sessionStorage.removeItem(k);
      }
    } catch {
      // Ignore storage errors
    }
  }
}

export function isPageVisible(): boolean {
  if (typeof document === "undefined") return true;
  return document.visibilityState !== "hidden";
}
