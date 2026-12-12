// src/lib/slimClient.ts
//
// Network + verification layer for derived transcript artefacts (stt-slim/1).
// Mirrors downloader.ts for MP3s, keeping network/hash logic out of UI components.

import { inflateGzipBytes, sha256Hex } from './gzip';
import {
  getManifestHash,
  getSlimFromOpfs,
  hasSlim,
  saveSlimToOpfs,
  setManifestEntry,
} from './slimStore';
import type { Track } from './types';

export interface SlimBlock {
  t: number;    // seek target in seconds — truth, not bucket arithmetic
  text: string; // prose for this block
}

export interface SlimPayload {
  schema: string;
  source_file: string;
  stt_sha256: string;
  text_sha256: string;
  abstract: string;
  abstract_sha256: string;
  reviewed: boolean;
  duration_seconds: number;
  blocks: SlimBlock[];
}

export interface LoadedSlim {
  payload: SlimPayload;
  rawGz: ArrayBuffer;
  computedHash: string;
  fromCache: boolean;
}

/**
 * Decodes raw gzip (or already-decompressed) bytes into a validated
 * stt-slim/1 payload and verifies its SHA-256 against expectedHash if given.
 */
export async function decodeAndVerifySlim(
  rawBuffer: ArrayBuffer,
  expectedHash?: string
): Promise<{ payload: SlimPayload; computedHash: string }> {
  const uncompressed = await inflateGzipBytes(rawBuffer);
  const computedHash = await sha256Hex(uncompressed);

  if (expectedHash && computedHash && computedHash !== expectedHash) {
    throw new Error(
      `Transcript integrity mismatch (expected ${expectedHash.slice(0, 8)}…, got ${computedHash.slice(0, 8)}…)`
    );
  }

  const text = new TextDecoder().decode(uncompressed);
  const json = JSON.parse(text);
  if (json?.schema !== 'stt-slim/1') {
    throw new Error(`Unexpected transcript format: ${json?.schema ?? '(none)'}`);
  }

  return { payload: json as SlimPayload, computedHash };
}

/**
 * Attempts to load and verify a transcript from OPFS without touching the network.
 */
export async function loadSlimFromCache(
  filename: string,
  expectedHash?: string
): Promise<LoadedSlim | null> {
  const key = expectedHash || getManifestHash(filename) || '';
  if (!key) return null;

  const rawGz = await getSlimFromOpfs(key);
  if (!rawGz) return null;

  try {
    const { payload, computedHash } = await decodeAndVerifySlim(rawGz, expectedHash || key);
    return { payload, rawGz, computedHash: computedHash || key, fromCache: true };
  } catch (err) {
    console.warn(`[SlimClient] Cached slim for ${filename} failed verification; will refetch:`, err);
    return null;
  }
}

/**
 * Fetches a slim artefact via /api/transcript → signed R2 URL, decompresses,
 * validates schema + hash, and returns both the parsed payload and original
 * gzip bytes (ready to cache as-is without re-compressing).
 */
export async function fetchSlimFromNetwork(
  filename: string,
  apiBase: string = import.meta.env.PUBLIC_API_BASE_URL,
  expectedHash?: string
): Promise<LoadedSlim> {
  const res = await fetch(`${apiBase}/api/transcript?file=${encodeURIComponent(filename)}`);
  if (!res.ok) {
    if (res.status === 404) {
      throw new Error('No transcript is published for this lecture.');
    }
    const body = await res.text().catch(() => '');
    throw new Error(`Could not reach the transcript service (${res.status}). ${body}`.trim());
  }

  const { url } = await res.json();
  const slimRes = await fetch(url);
  if (!slimRes.ok) {
    throw new Error(`Could not download the transcript (${slimRes.status}).`);
  }

  const rawGz = await slimRes.arrayBuffer();
  const { payload, computedHash } = await decodeAndVerifySlim(rawGz, expectedHash);
  return {
    payload,
    rawGz,
    computedHash: computedHash || expectedHash || '',
    fromCache: false,
  };
}

/**
 * Saves already-verified gzip bytes to OPFS and updates the manifest.
 * Fire-and-forget safe: logs and swallows quota/IO failures.
 */
export async function cacheSlimBytes(
  filename: string,
  slimHash: string,
  rawGz: ArrayBuffer
): Promise<void> {
  if (!slimHash) return;
  try {
    await saveSlimToOpfs(slimHash, rawGz);
    setManifestEntry(filename, slimHash);
  } catch (err) {
    console.warn(`[SlimClient] Failed to cache slim for ${filename}:`, err);
  }
}

/**
 * Background pre-caching for queued and currently-playing tracks.
 * Mirrors ensureTrackCached() in downloader.ts.
 *
 * No-ops when the track has no slim-hash or when that exact hash is already
 * present in OPFS. Never throws.
 */
export async function ensureSlimCached(
  track: Partial<Track> | null | undefined,
  apiBase: string = import.meta.env.PUBLIC_API_BASE_URL
): Promise<void> {
  const filename = track?.filename;
  const expectedHash = track?.['slim-hash'];
  if (!filename || !expectedHash) return;

  try {
    if (await hasSlim(expectedHash)) {
      // Ensure manifest points to this current hash so GC keeps it.
      setManifestEntry(filename, expectedHash);
      return;
    }

    const loaded = await fetchSlimFromNetwork(filename, apiBase, expectedHash);
    await cacheSlimBytes(filename, expectedHash, loaded.rawGz);
  } catch (err) {
    // Background caching must never disrupt playback or queue actions.
    console.warn(`[SlimClient] Background slim cache failed for ${filename}:`, err);
  }
}
