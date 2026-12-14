// src/lib/catalogStore.ts

declare global {
  interface Window {
    __LABRI_CATALOG__: any[] | undefined;
    __LABRI_CATALOG_PROMISE__: Promise<any[]> | undefined;
  }
}

import { getAbstracts, getCachedAbstracts, revalidateAbstracts, 
         mergeAbstracts, clearAbstractsMemoryCache } from './abstractStore';
import { base64ToArrayBuffer, arrayBufferToBase64, inflateGzipJson } from './gzip';
import { normalizeETag } from './etag';

// ─── Online/Offline Revalidation ───
// When the browser comes back online, check if we have a cached
// catalog and trigger a revalidation. This ensures the catalog
// is fresh after a period of being offline.
if (typeof window !== 'undefined') {
  window.addEventListener('online', () => {
    // Only revalidate if we have a cached catalog to revalidate
    if (localStorage.getItem('catalog_data')) {
      backgroundRevalidate();
    }
  });
}

// ─── Encapsulated Cache I/O ───
// These helpers wrap localStorage so we can migrate to IndexedDB
// later (for PWA / Service Worker compatibility) without changing
// any callers.

async function readCatalogCache(): Promise<{ data: string; version: string } | null> {
  const data = localStorage.getItem('catalog_data');
  const version = localStorage.getItem('catalog_version');
  if (data && version) return { data, version };
  return null;
}

async function writeCatalogCache(data: string, version: string): Promise<void> {
  localStorage.setItem('catalog_data', data);
  localStorage.setItem('catalog_version', version);
}

async function clearCatalogCache(): Promise<void> {
  localStorage.removeItem('catalog_data');
  localStorage.removeItem('catalog_version');
}

// Public getter so the admin page or future SW can read the current version
export function getCatalogVersion(): string {
  return normalizeETag(localStorage.getItem('catalog_version'));
}

// Inflates a Base64 gzipped string into the catalog array and stores it in memory.
//
// The abstract index is a SEPARATE published artefact. It is fetched
// independently and merged in here so that every consumer of the
// catalogue — search, track cards, the player — sees `track.abstract`
// without each of them having to make a second request.
//
// The merge is deliberately non-destructive: the catalogue's own
// `abstract-hash` (the machine-managed third tier) is left exactly as
// the server wrote it. Only the runtime `abstract` property is added.
//
// Inflates a Base64 gzipped string into the catalog array, merges the
// provided abstracts map (or in-memory abstracts), and stores it in memory.
async function inflateBase64ToCatalog(
  base64: string,
  abstracts?: Map<string, { abstract: string; hash: string }>
): Promise<any[]> {
  const buffer = base64ToArrayBuffer(base64);
  const data = await inflateGzipJson(buffer);
  let catalog = data.tracks || [];

  const absMap = abstracts ?? window.__LABRI_ABSTRACTS__;
  if (absMap) {
    catalog = mergeAbstracts(catalog, absMap);
  }

  window.__LABRI_CATALOG__ = catalog;
  return catalog;
}

// -----------------------------------

/**
 * Gets the catalog.
 * 1. If already in memory (window), returns it instantly.
 * 2. If currently being fetched/decompressed by another component, waits for that to finish.
 * 3. Otherwise, executes the fetch/decompress pipeline.
 */
export async function getCatalog(): Promise<any[]> {
  if (window.__LABRI_CATALOG__ && window.__LABRI_CATALOG__.length > 0) {
    return window.__LABRI_CATALOG__;
  }

  if (window.__LABRI_CATALOG_PROMISE__) {
    return window.__LABRI_CATALOG_PROMISE__;
  }

  // Fetch catalog and abstracts in parallel so callers always receive
  // tracks with abstracts already merged.
  window.__LABRI_CATALOG_PROMISE__ = (async () => {
    const [tracks, abstracts] = await Promise.all([
      loadCatalogInternal(),
      getAbstracts(),
    ]);
    const merged = mergeAbstracts(tracks, abstracts);
    window.__LABRI_CATALOG__ = merged;
    return merged;
  })();

  try {
    return await window.__LABRI_CATALOG_PROMISE__;
  } finally {
    window.__LABRI_CATALOG_PROMISE__ = undefined;
  }
}

// ─── getCachedCatalog() ───
// Returns the catalog as fast as possible — from memory, then local
// cache, then server. Unlike getCatalog(), it does NOT block on the
// server check. Instead, it returns the cached version immediately
// and triggers a background revalidation to check for updates.
//
// Callers: user-facing search/display components that prioritize
// perceived performance over absolute freshness.
//
// Admin components (CatalogViewer, UploadManager) should continue
// to use getCatalog() which waits for a fresh server response.

export async function getCachedCatalog(): Promise<{ tracks: any[]; isStale: boolean }> {
  // 1. Already in memory (already merged) → return instantly.
  if (window.__LABRI_CATALOG__ && window.__LABRI_CATALOG__.length > 0) {
    backgroundRevalidate();
    return { tracks: window.__LABRI_CATALOG__, isStale: false };
  }

  // 2. Another component is already loading → share that promise.
  if (window.__LABRI_CATALOG_PROMISE__) {
    const tracks = await window.__LABRI_CATALOG_PROMISE__;
    backgroundRevalidate();
    return { tracks, isStale: false };
  }

  // 3. Try localStorage first (fast path) — inflate catalog AND cached
  //    abstracts together so the very first render has abstracts attached.
  //    Store the promise on __LABRI_CATALOG_PROMISE__ so simultaneous
  //    mounters (AppShell, SearchFilter3, SearchResults3) share one merge.
  const cached = await readCatalogCache();
  if (cached) {
    try {
      window.__LABRI_CATALOG_PROMISE__ = (async () => {
        const abstracts = await getCachedAbstracts();
        return await inflateBase64ToCatalog(cached.data, abstracts);
      })();
      const tracks = await window.__LABRI_CATALOG_PROMISE__;
      window.__LABRI_CATALOG_PROMISE__ = undefined;
      backgroundRevalidate();
      return { tracks, isStale: true };
    } catch (e) {
      window.__LABRI_CATALOG_PROMISE__ = undefined;
      console.warn('Local cache corrupted, clearing', e);
      await clearCatalogCache();
    }
  }

  // 4. Cold start (no localStorage cache) — fetch catalog + abstracts together.
  const tracks = await getCatalog();
  return { tracks, isStale: false };
}

// ==================================================================================
// loadCatalogInternal()  
// load the catalog into memory. 
// Get it from the closest source that is not stale.
// Input: 
//    No parameters
//    Scans local storage, server cache and R2 storage in that order for a non-stale copy
//
// Output: No return
//    Update "catalog" in memory
//
// Logical Flow
//    Get our stored ETag/Version from local cache / local storage
//    Asks the server if our version is stale - sends our version
//    Response 304 = local version is not stale
//      -> process the local copy
//    Respone !304 = server sends valid compressed copy of catalog with ETag
//      -> saved compressed version & ETAG/Version to local cache / local storage
//      -> process downloaded copy
//    Inflate compress catalog into memory for Svelte to use
// ----------------------------------------------------------------------------------     
// Your exact pipeline, adapted to return data instead of setting a Svelte variable
async function loadCatalogInternal(): Promise<any[]> {
  const clientVersion = getCatalogVersion();
  console.log("catalogStore - clientVersion: ", clientVersion);
  
  try {
    const res = await fetch(`${import.meta.env.PUBLIC_API_BASE_URL}/api/catalog?version=${encodeURIComponent(clientVersion)}`);
    console.log("catalogStore - response: ", res  );
    // 304 means our cache is perfectly valid
    if (res.status === 304) {
      const cachedBase64 = localStorage.getItem('catalog_data');
      if (cachedBase64) {
        try {
            //console.log("catalogStore - cachedBase64: ", cachedBase64);
            return await inflateBase64ToCatalog(cachedBase64);
            //const buffer = base64ToArrayBuffer(cachedBase64);
            //console.log("catalogStore - buffer: ", buffer);
            //const data = await inflateCatalog(buffer);
            //console.log("catalogStore - data: ", data);
            //const catalog = data.tracks || [];
            //console.log("catalogStore - catalog: ", catalog);
            //window.__LABRI_CATALOG__ = catalog; // Save to memory
            //return catalog;
        } catch (inflateError){
            // SELF-HEALING: If the cached zip is corrupted, we catch the error here,
            // delete the bad cache, and fall through to fetch a fresh copy.
            console.warn("Local cache corrupted, clearing and re-fetching.", inflateError);
            localStorage.removeItem('catalog_data');
            localStorage.removeItem('catalog_version');
            // go through the process again but now we have
            // an empty cache, so will force a fresh download.
            return await loadCatalogInternal();
        }
      }
    }
    
    if (!res.ok) throw new Error(`Server returned ${res.status}`);

    // New version found (Status 200)
    const arrayBuffer = await res.arrayBuffer();
    const newETag = normalizeETag(res.headers.get('ETag'));
    // Save to localStorage
    const base64Data = arrayBufferToBase64(arrayBuffer);
    localStorage.setItem('catalog_data', base64Data);
    const versionToStore = newETag || `local-${Date.now()}`;
    localStorage.setItem('catalog_version', versionToStore);

    // USE HELPER (We pass the base64Data we just saved so we
    // don't have to read it back out of localStorage)
    return await inflateBase64ToCatalog(base64Data);
    
  } catch (error) {
    console.error("Catalog load error:", error);
    
    // Network failed, try offline cache
    const cachedBase64 = localStorage.getItem('catalog_data');
    if (cachedBase64) {
      try {
        return await inflateBase64ToCatalog(cachedBase64);
      } catch (e) {
        return []; // Absolute fallback
      }
    }
    return[];
  }
}

// ─── Background Revalidation ───
// Checks the server for a newer catalog version without blocking
// the UI. If a new version is found, it updates the memory cache
// and localStorage. This is fire-and-forget — the caller doesn't
// wait for the result.

// Single-flight, but SHARED rather than bail-out. Concurrent callers join
// one in-flight revalidation instead of returning immediately with nothing
// done. That distinction matters because refreshCatalog() must be able to
// await a revalidation it did not start; a bare boolean would let it resolve
// before any fetch had happened.
let revalidationInFlight: Promise<void> | null = null;

function backgroundRevalidate(): Promise<void> {
  if (revalidationInFlight) return revalidationInFlight;

  revalidationInFlight = (async () => {
    try {
      const clientVersion = getCatalogVersion();

      // Revalidate catalog and abstracts in parallel.
      const [catalogRes, updatedAbstracts] = await Promise.all([
        fetch(`${import.meta.env.PUBLIC_API_BASE_URL}/api/catalog?version=${encodeURIComponent(clientVersion)}`)
          .catch(() => null),
        revalidateAbstracts(),
      ]);

      let catalogChanged = false;
      let newCatalogBase64: string | null = null;

      if (catalogRes && catalogRes.status !== 304 && catalogRes.ok) {
        const arrayBuffer = await catalogRes.arrayBuffer();
        const newETag = normalizeETag(catalogRes.headers.get('ETag')) || `local-${Date.now()}`;
        newCatalogBase64 = arrayBufferToBase64(arrayBuffer);
        await writeCatalogCache(newCatalogBase64, newETag);
        catalogChanged = true;
      }

      if (catalogChanged && newCatalogBase64) {
        await inflateBase64ToCatalog(
          newCatalogBase64,
          updatedAbstracts ?? window.__LABRI_ABSTRACTS__
        );
        window.dispatchEvent(new CustomEvent('catalog-updated', {
          detail: { tracks: window.__LABRI_CATALOG__ }
        }));
      } else if (updatedAbstracts && window.__LABRI_CATALOG__) {
        // Catalog itself was 304, but a new abstract index arrived: re-merge
        // and notify mounted search components.
        window.__LABRI_CATALOG__ = mergeAbstracts(window.__LABRI_CATALOG__, updatedAbstracts);
        window.dispatchEvent(new CustomEvent('catalog-updated', {
          detail: { tracks: window.__LABRI_CATALOG__ }
        }));
      }
    } catch (err) {
      if (!(err instanceof TypeError && err.message === 'Failed to fetch')) {
        console.warn('Background revalidation failed:', err);
      }
    }
  })();

  // Clear the handle when settled, resolved or rejected.
  void revalidationInFlight.then(
    () => { revalidationInFlight = null; },
    () => { revalidationInFlight = null; }
  );

  return revalidationInFlight;
}

// Call this if an admin updates the catalog and you need to force a refresh.
// Both caches are cleared: the catalogue itself and the abstract index,
// because an admin upload can change either (an STT upload writes both).
export function clearCatalogMemoryCache() {
  window.__LABRI_CATALOG__ = undefined;
  clearAbstractsMemoryCache();
}

/**
 * Forces an immediate catalogue + abstract-index refresh and dispatches
 * `catalog-updated` when anything changed.
 *
 * This is `backgroundRevalidate` made awaitable and public. The admin write
 * paths — transcript upload and transcript removal — need the refresh to have
 * COMPLETED before they can honestly report success, and the event is what
 * lets Player.svelte re-sync companion hashes onto queued and playing tracks.
 *
 * WHY IT IS NEEDED: an admin write patches catalog.json.gz and
 * abstracts.json.gz in R2, but nothing tells the browser. Its cached copy
 * keeps reporting the old slim-hash, so TranscriptBadge renders nothing and
 * the offline slim is never fetched. A page reload fixed it because mount
 * refetches; this closes the gap without one.
 *
 * RESIDUAL EDGE: if a revalidation started an instant before the caller's
 * write reached the server, its response may predate the write. Awaiting any
 * in-flight promise first means our own fetch starts after the call, which
 * makes that window as small as it can be without a server-side sequence
 * number. Acceptable: the next mount or reconnection catches up.
 */
export async function refreshCatalog(): Promise<void> {
  // Wait out a revalidation that began before this call, so ours cannot be
  // collapsed into a response that predates the write.
  if (revalidationInFlight) {
    await revalidationInFlight.catch(() => undefined);
  }
  await backgroundRevalidate();
}
