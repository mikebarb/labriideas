// src/lib/dataUtils.ts
import type { Track } from './types';

/**
 * Sanitizes raw keyword metadata into a clean, normalized string array.
 * Handles strings, arrays, and nested language objects.
 *
 * UPDATED: Now guarantees uniqueness. The previous implementation
 * could return duplicate keywords if the source metadata contained
 * them, which caused Svelte 5 "each_key_duplicate" runtime errors
 * when keywords were rendered in keyed {#each} blocks.
 */
export function sanitizeKeywords(raw: unknown): string[] {
  if (!raw) return [];
  
  let list: string[] = [];
  
  // Case 1: It's an array (could be strings, or arrays of arrays)
  if (Array.isArray(raw)) {
    list = raw.filter((item): item is string => typeof item === 'string');
  } 
  // Case 2: It's a comma-separated string
  else if (typeof raw === 'string' && raw.trim() !== '') {
    list = raw.split(',').map(s => s.trim());
  }
  // Case 3: It's a nested object (e.g., { en: ["prayer", "faith"] })
  else if (raw && typeof raw === 'object') {
    Object.values(raw).forEach(value => {
      if (Array.isArray(value)) {
        list.push(...value.filter((v): v is string => typeof v === 'string'));
      } else if (typeof value === 'string') {
        list.push(value);
      }
    });
  }

  // Normalize, filter, and deduplicate
  const normalized = list
    .map(k => k.trim().toLowerCase())
    .filter(k => k.length >= 2 && /^[a-z0-9\s\-]+$/.test(k));
  
  return [...new Set(normalized)];
}

export function extractAllKeywords(tracks: Track[]): string[] {
  const kwSet = new Set<string>();
  tracks.forEach((track) => {
    const cleanKeywords = sanitizeKeywords(track.keywords);
    cleanKeywords.forEach(k => kwSet.add(k));
  });
  return Array.from(kwSet).sort();
}

/**
 * Synthetic search keywords derived from a track's companion state.
 * Never written to R2 metadata and never merged into track.keywords,
 * so admin metadata saves cannot persist them back to the catalogue.
 */
export const TRANSCRIBED_KEYWORD = 'transcribed';
export const ABSTRACT_KEYWORD = 'abstract';

/** A transcript exists when the derived slim artefact has been published. */
export function hasTranscript(track: Track): boolean {
  return Boolean(track['slim-hash']);
}

/** An abstract exists when the abstract index has published one. */
export function hasAbstract(track: Track): boolean {
  return Boolean(track['abstract-hash']);
}

/** Synthesized companion markers for one track. */
export function companionKeywords(track: Track): string[] {
  const out: string[] = [];
  if (hasTranscript(track)) out.push(TRANSCRIBED_KEYWORD);
  if (hasAbstract(track)) out.push(ABSTRACT_KEYWORD);
  return out;
}

/**
 * Full keyword set used for search matching: sanitized R2 keywords plus
 * synthesized companion markers. Always returns a NEW array so
 * track.keywords is never mutated.
 */
export function searchKeywords(track: Track): string[] {
  return [...sanitizeKeywords(track.keywords), ...companionKeywords(track)];
}
