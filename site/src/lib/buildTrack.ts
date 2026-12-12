// src/lib/buildTrack.ts
import type { Track } from './types.ts';

/**
 * Builds a Track object from a catalog item, suitable for dispatching
 * via 'play-track' or 'add-to-queue'.
 *
 * Companion tier: carries the four machine-managed catalogue fields
 * (stt-hash, slim-hash, abstract-hash, stt-reviewed) through untouched so
 * TranscriptBadge (in QueueDrawer and Player) and background OPFS slim
 * caching work immediately on play/queue without waiting for a boot sync.
 *
 * Deliberately preserves `undefined` vs `""` rather than coercing with `?? ''`:
 *   - non-empty string → known published companion hash
 *   - ""               → catalogue authoritatively reports no companion
 *   - undefined        → unknown (legacy caller without companion fields)
 *
 * Deliberately does NOT copy the runtime `abstract` prose (Invariant I6),
 * keeping queue/player objects lightweight and avoiding duplicate prose in
 * localStorage.
 */
export function buildTrack(item: any): Track {
  const filename = item.filename ?? '';
  const title = item.title ?? filename;
  const speaker = item.speaker ?? '';
  return {
    id: item.id ?? filename,
    filename,
    hash: item.hash ?? '',
    'stt-hash': item['stt-hash'],
    'slim-hash': item['slim-hash'],
    'abstract-hash': item['abstract-hash'],
    'stt-reviewed': item['stt-reviewed'],
    playbackRate: 1.0,
    title,
    speaker,
    metadata: {
      title,
      artist: speaker,
      speaker
    },
    // Runtime state – populated by Player on first play
    position: 0,
    duration: 0,
    url: '',
    urlExpiresAt: 0
  };
}
