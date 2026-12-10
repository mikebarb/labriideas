// src/lib/rankedEngine.ts
import Fuse from 'fuse.js';
import type { Track } from './types';
import { companionKeywords, sanitizeKeywords } from './dataUtils';

export interface RankedSearchOptions {
  /**
   * When true, the published abstract participates in matching.
   * Default false: abstracts are long prose and would otherwise match
   * common words across too many lectures.
   */
  includeAbstract?: boolean;
}

interface SearchDoc {
  track: Track;
  title: string;
  speaker: string;
  category: string;
  keywords: string[];
  abstract: string;
}

function categoryText(category: Track['category']): string {
  if (Array.isArray(category)) return category.join(' ');
  return category ?? '';
}

export function rankedSearch(
  tracks: Track[],
  query: string,
  options: RankedSearchOptions = {}
): Track[] {
  const includeAbstract = options.includeAbstract ?? false;
  const q = query.trim();
  if (!q) return tracks;

  const docs: SearchDoc[] = tracks.map((t) => ({
    track: t,
    title: t.title ?? '',
    speaker: t.speaker ?? '',
    category: categoryText(t.category),
    keywords: [...sanitizeKeywords(t.keywords), ...companionKeywords(t)],
    abstract: includeAbstract ? (t.abstract ?? '') : '',
  }));

  const keys = includeAbstract
    ? [
        { name: 'speaker', weight: 0.4 },
        { name: 'category', weight: 0.2 },
        { name: 'title', weight: 0.1 },
        { name: 'keywords', weight: 0.1 },
        { name: 'abstract', weight: 0.2 },
      ]
    : [
        { name: 'speaker', weight: 0.5 },
        { name: 'category', weight: 0.3 },
        { name: 'title', weight: 0.2 },
        { name: 'keywords', weight: 0.1 },
      ];

  const fuse = new Fuse(docs, {
    keys,
    threshold: 0.3,
    includeScore: true,
    ignoreLocation: true,
  });

  const scored: { track: Track; score: number }[] = fuse
    .search(q)
    .map((r) => ({ track: r.item.track, score: r.score ?? 1 }));

  // Exact-substring pass over abstracts: Fuse's 0.3 threshold can miss a
  // literal phrase inside a long abstract. Synthetic score 0.15 ensures
  // exact abstract matches always surface.
  if (includeAbstract) {
    const needle = q.toLowerCase();
    for (const doc of docs) {
      if (scored.some((s) => s.track.filename === doc.track.filename)) continue;
      if (doc.abstract.toLowerCase().includes(needle)) {
        scored.push({ track: doc.track, score: 0.15 });
      }
    }
    scored.sort((a, b) => a.score - b.score);
  }

  return scored.map((s) => s.track);
}
