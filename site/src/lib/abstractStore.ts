// src/lib/abstractStore.ts
import { arrayBufferToBase64, inflateBase64Json, inflateGzipJson } from './gzip';
import { normalizeETag } from './etag';

declare global {
  interface Window {
    __LABRI_ABSTRACTS__: Map<string, { abstract: string; hash: string }> | undefined;
    __LABRI_ABSTRACTS_PROMISE__: Promise<Map<string, { abstract: string; hash: string }>> | undefined;
  }
}

export interface AbstractEntry {
  filename: string;
  abstract: string;
  'abstract-hash': string;
}

const CACHE_DATA_KEY = 'abstracts_data';
const CACHE_VERSION_KEY = 'abstracts_version';

function readCache(): { data: string; version: string } | null {
  const data = localStorage.getItem(CACHE_DATA_KEY);
  const version = localStorage.getItem(CACHE_VERSION_KEY);
  if (data && version) return { data, version };
  return null;
}

function writeCache(data: string, version: string): void {
  localStorage.setItem(CACHE_DATA_KEY, data);
  localStorage.setItem(CACHE_VERSION_KEY, version);
}

function clearCache(): void {
  localStorage.removeItem(CACHE_DATA_KEY);
  localStorage.removeItem(CACHE_VERSION_KEY);
}

function getAbstractsVersion(): string {
  return normalizeETag(localStorage.getItem(CACHE_VERSION_KEY));
}

function toMap(payload: any): Map<string, { abstract: string; hash: string }> {
  const map = new Map<string, { abstract: string; hash: string }>();
  const list: AbstractEntry[] = Array.isArray(payload?.abstracts) ? payload.abstracts : [];
  for (const entry of list) {
    if (!entry?.filename || typeof entry.abstract !== 'string') continue;
    map.set(entry.filename, {
      abstract: entry.abstract,
      hash: entry['abstract-hash'] ?? '',
    });
  }
  return map;
}

async function loadInternal(): Promise<Map<string, { abstract: string; hash: string }>> {
  const clientVersion = getAbstractsVersion();

  try {
    const res = await fetch(
      `${import.meta.env.PUBLIC_API_BASE_URL}/api/abstracts?version=${encodeURIComponent(clientVersion)}`
    );

    if (res.status === 304) {
      const cached = readCache();
      if (cached) {
        try {
          return toMap(await inflateBase64Json(cached.data));
        } catch {
          clearCache();
          return await loadInternal();
        }
      }
      clearCache();
      return await loadInternal();
    }

    if (!res.ok) throw new Error(`Server returned ${res.status}`);

    const arrayBuffer = await res.arrayBuffer();
    const newETag = normalizeETag(res.headers.get('ETag')) || `local-${Date.now()}`;
    writeCache(arrayBufferToBase64(arrayBuffer), newETag);

    return toMap(await inflateGzipJson(arrayBuffer));
  } catch (error) {
    console.warn('Abstract index load failed:', error);
    const cached = readCache();
    if (cached) {
      try {
        return toMap(await inflateBase64Json(cached.data));
      } catch {
        return new Map();
      }
    }
    return new Map();
  }
}

/**
 * Fresh server-checked fetch (used by getCatalog() / cold starts).
 */
export async function getAbstracts(): Promise<Map<string, { abstract: string; hash: string }>> {
  if (window.__LABRI_ABSTRACTS__) return window.__LABRI_ABSTRACTS__;
  if (window.__LABRI_ABSTRACTS_PROMISE__) return window.__LABRI_ABSTRACTS_PROMISE__;

  window.__LABRI_ABSTRACTS_PROMISE__ = loadInternal();
  try {
    const map = await window.__LABRI_ABSTRACTS_PROMISE__;
    window.__LABRI_ABSTRACTS__ = map;
    return map;
  } finally {
    window.__LABRI_ABSTRACTS_PROMISE__ = undefined;
  }
}

/**
 * Local-cache-first fast path (mirrors getCachedCatalog).
 *
 * Reads memory → localStorage → network so a page reload inflates cached
 * abstracts immediately in parallel with cached catalog tracks, without
 * waiting on a network round-trip. Never throws: degrades to empty Map.
 */
export async function getCachedAbstracts(): Promise<Map<string, { abstract: string; hash: string }>> {
  if (window.__LABRI_ABSTRACTS__) return window.__LABRI_ABSTRACTS__;
  if (window.__LABRI_ABSTRACTS_PROMISE__) return window.__LABRI_ABSTRACTS_PROMISE__;

  const cached = readCache();
  if (cached) {
    try {
      const map = toMap(await inflateBase64Json(cached.data));
      window.__LABRI_ABSTRACTS__ = map;
      return map;
    } catch (e) {
      console.warn('Local abstracts cache corrupted, clearing', e);
      clearCache();
    }
  }

  // Cold start (nothing in localStorage yet): fetch once from server.
  return getAbstracts();
}

/**
 * Checks /api/abstracts for a newer ETag in the background.
 * Returns the updated Map only if a new 200 response arrived; returns null
 * on 304 or network error so callers know whether a re-merge is needed.
 */
export async function revalidateAbstracts(): Promise<Map<string, { abstract: string; hash: string }> | null> {
  try {
    const clientVersion = getAbstractsVersion();
    const res = await fetch(
      `${import.meta.env.PUBLIC_API_BASE_URL}/api/abstracts?version=${encodeURIComponent(clientVersion)}`
    );
    if (res.status === 304) return null;
    if (!res.ok) return null;

    const arrayBuffer = await res.arrayBuffer();
    const newETag = normalizeETag(res.headers.get('ETag')) || `local-${Date.now()}`;
    writeCache(arrayBufferToBase64(arrayBuffer), newETag);

    const map = toMap(await inflateGzipJson(arrayBuffer));
    window.__LABRI_ABSTRACTS__ = map;
    return map;
  } catch {
    return null;
  }
}

/**
 * Merge the abstract index into a track array.
 *
 * Idempotent: attaches `abstract` for tracks present in the index and
 * strips stale `abstract` if a track's transcript/abstract was removed.
 * Never mutates the catalogue's machine-managed `abstract-hash`.
 */
export function mergeAbstracts<T extends { filename: string; abstract?: string }>(
  tracks: T[],
  abstracts: Map<string, { abstract: string; hash: string }>
): T[] {
  return tracks.map((track) => {
    const entry = abstracts.get(track.filename);
    if (entry) {
      return { ...track, abstract: entry.abstract };
    }
    if ('abstract' in track) {
      const { abstract: _removed, ...rest } = track;
      return rest as T;
    }
    return track;
  });
}

export function clearAbstractsMemoryCache(): void {
  window.__LABRI_ABSTRACTS__ = undefined;
}
