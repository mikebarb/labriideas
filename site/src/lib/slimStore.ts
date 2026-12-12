// src/lib/slimStore.ts
//
// OPFS cache for derived browser transcript artefacts (<stem>.slim.json.gz).
//
// Parallel to opfsStore.ts (which caches MP3s in 'labri-cache'):
//   - Directory : 'labri-slim' (isolated from audio blobs; zero collision)
//   - Key       : content-addressed by slim-hash ('<slim-hash>.slim.gz')
//   - Stored as : raw gzip bytes as served by R2 (no extra compression CPU,
//                 4-6x smaller than plain JSON on mobile storage)
//   - Manifest  : localStorage key 'labri_slim_manifest' mapping
//                 { "<mp3 filename>": "<slim-hash>" } for GC and lookup.

import { isOpfsSupported } from './opfsStore';

const SLIM_DIR = 'labri-slim';
const MANIFEST_KEY = 'labri_slim_manifest';

/** Filename → slim-hash mapping persisted in localStorage. */
export type SlimManifest = Record<string, string>;

function slimFilename(slimHash: string): string {
  return `${slimHash}.slim.gz`;
}

// ─── Manifest I/O (localStorage) ───

export function readSlimManifest(): SlimManifest {
  if (typeof localStorage === 'undefined') return {};
  try {
    const raw = localStorage.getItem(MANIFEST_KEY);
    if (!raw) return {};
    const parsed = JSON.parse(raw);
    if (parsed && typeof parsed === 'object' && !Array.isArray(parsed)) {
      return parsed as SlimManifest;
    }
  } catch (e) {
    console.warn('[SlimStore] Manifest corrupted, resetting:', e);
  }
  return {};
}

export function writeSlimManifest(manifest: SlimManifest): void {
  if (typeof localStorage === 'undefined') return;
  try {
    localStorage.setItem(MANIFEST_KEY, JSON.stringify(manifest));
  } catch (e) {
    console.warn('[SlimStore] Failed to write manifest:', e);
  }
}

export function setManifestEntry(filename: string, slimHash: string): void {
  const manifest = readSlimManifest();
  if (manifest[filename] === slimHash) return;
  manifest[filename] = slimHash;
  writeSlimManifest(manifest);
}

export function getManifestHash(filename: string): string | null {
  return readSlimManifest()[filename] ?? null;
}

export function removeManifestEntry(filename: string): string | null {
  const manifest = readSlimManifest();
  const prev = manifest[filename] ?? null;
  if (prev !== null) {
    delete manifest[filename];
    writeSlimManifest(manifest);
  }
  return prev;
}

// ─── OPFS File I/O ('labri-slim') ───

export async function saveSlimToOpfs(slimHash: string, gzBytes: ArrayBuffer | Blob): Promise<void> {
  if (!isOpfsSupported() || !slimHash) return;
  const root = await navigator.storage.getDirectory();
  const dir = await root.getDirectoryHandle(SLIM_DIR, { create: true });
  const fileHandle = await dir.getFileHandle(slimFilename(slimHash), { create: true });
  const writable = await fileHandle.createWritable();
  await writable.write(gzBytes);
  await writable.close();
}

export async function getSlimFromOpfs(slimHash: string): Promise<ArrayBuffer | null> {
  if (!isOpfsSupported() || !slimHash) return null;
  try {
    const root = await navigator.storage.getDirectory();
    const dir = await root.getDirectoryHandle(SLIM_DIR, { create: false });
    const fileHandle = await dir.getFileHandle(slimFilename(slimHash), { create: false });
    const file = await fileHandle.getFile();
    return await file.arrayBuffer();
  } catch {
    return null;
  }
}

export async function hasSlim(slimHash: string): Promise<boolean> {
  if (!isOpfsSupported() || !slimHash) return false;
  try {
    const root = await navigator.storage.getDirectory();
    const dir = await root.getDirectoryHandle(SLIM_DIR, { create: false });
    await dir.getFileHandle(slimFilename(slimHash), { create: false });
    return true;
  } catch {
    return false;
  }
}

export async function removeSlimFromOpfs(slimHash: string): Promise<void> {
  if (!isOpfsSupported() || !slimHash) return;
  try {
    const root = await navigator.storage.getDirectory();
    const dir = await root.getDirectoryHandle(SLIM_DIR, { create: false });
    await dir.removeEntry(slimFilename(slimHash));
  } catch {
    // Missing entry is an idempotent no-op.
  }
}

export async function listSlimFiles(): Promise<string[]> {
  if (!isOpfsSupported()) return [];
  try {
    const root = await navigator.storage.getDirectory();
    const dir = await root.getDirectoryHandle(SLIM_DIR, { create: false });
    const names: string[] = [];
    // @ts-ignore - async iterator on FileSystemDirectoryHandle
    for await (const [name, handle] of dir.entries()) {
      if (handle.kind === 'file') names.push(name);
    }
    return names;
  } catch {
    return [];
  }
}

/**
 * Garbage-collects OPFS slim files and manifest entries that no longer belong
 * to the active retention set (queue ∪ currently-playing track), and reclaims
 * orphaned files left behind when a transcript was replaced or removed.
 *
 * @param activeTracks filename → slim-hash, where:
 *   - a non-empty string = the track's current transcript hash; KEEP that file
 *   - '' (empty string)  = authoritative "no transcript"; PURGE any cached copy
 *   - undefined          = unknown hash (no catalogue entry); trust the manifest
 *
 * INVARIANT: the manifest records an entry ONLY for a file present on disk.
 * Writing an entry for an intended-but-uncached hash (e.g. a lecture queued
 * while offline) would make the manifest claim content it does not hold, which
 * silently breaks any "available offline?" query built on it later.
 *
 * The directory listing is therefore taken FIRST, before the manifest is
 * rewritten. Existence is the fact; intent is not a substitute for it.
 */
export async function pruneSlimCache(
  activeTracks: Map<string, string | undefined>
): Promise<void> {
  // Cannot reason about disk state at all — leave everything untouched rather
  // than rewrite the manifest from an assumption.
  if (!isOpfsSupported()) return;

  // 1. Snapshot what is actually present.
  const existing = new Set<string>();
  let dir: FileSystemDirectoryHandle | null = null;
  try {
    const root = await navigator.storage.getDirectory();
    dir = await root.getDirectoryHandle(SLIM_DIR, { create: false });
    // @ts-ignore - async iterator on FileSystemDirectoryHandle
    for await (const [name, handle] of dir.entries()) {
      if (handle.kind === 'file') existing.add(name);
    }
  } catch {
    // Directory not created yet: nothing is cached, so an empty manifest is
    // the truth rather than a loss.
    dir = null;
  }

  // 2. Reconcile: keep a file only if it is both wanted and present.
  const oldManifest = readSlimManifest();
  const nextManifest: SlimManifest = {};
  const wanted = new Set<string>();

  for (const [filename, expectedHash] of activeTracks.entries()) {
    let hash = '';
    if (expectedHash === undefined) {
      hash = oldManifest[filename] ?? ''; // unknown → carry forward
    } else {
      hash = expectedHash;                // '' means authoritatively none
    }
    if (!hash) continue;

    const name = slimFilename(hash);
    if (!existing.has(name)) continue;    // intended but not cached → no entry

    wanted.add(name);
    nextManifest[filename] = hash;
  }

  writeSlimManifest(nextManifest);

  // 3. Delete anything present that is not wanted. This covers three cases
  //    with one rule: removed from queue, replaced by a newer hash, and
  //    unnamed orphans.
  if (!dir) return;
  for (const name of existing) {
    if (wanted.has(name)) continue;
    try {
      await dir.removeEntry(name);
    } catch (e) {
      console.warn(`[SlimStore] Failed to prune ${name}:`, e);
    }
  }
}



