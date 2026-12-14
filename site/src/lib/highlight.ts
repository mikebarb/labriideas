// src/lib/highlight.ts
//
// Phrase highlighting and match counting for the expanded abstract panel.
//
// CONSISTENCY REQUIREMENT — this must mirror searchEngine._applyConstraints,
// which admits a track only when the whole trimmed query appears as a
// contiguous, case-insensitive substring of its haystack:
//
//     const haystack = [title, filename, speaker, ...cats, ...kws,
//                       ...(includeAbstract ? [track.abstract] : [])].join(' ');
//     return haystack.toLowerCase().includes(q);
//
// That is phrase-substring matching, not token AND-ing. So highlighting
// individual words (or stemming, or fuzzy matching) would mark text the
// engine never counted and miss text it did. One phrase, one pass, literal.
//
// The counter and the segment builder share ONE regex construction so the
// number on the badge always equals the number of marks in the expanded
// panel. They cannot drift.

export interface HighlightSegment {
  text: string;
  hit: boolean;
}

/**
 * Builds the case-insensitive phrase regex, escaping regex metacharacters
 * so a query like "Psalm 8?" is matched literally.
 *
 * Returns null for an empty phrase. A fresh RegExp is constructed per call
 * so the 'g' flag's lastIndex can never leak between uses.
 */
function buildPhraseRegex(phrase: string): RegExp | null {
  const needle = phrase.trim();
  if (!needle) return null;
  const escaped = needle.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
  return new RegExp(escaped, 'gi');
}

/**
 * Counts non-overlapping, case-insensitive occurrences of `phrase` in `text`.
 *
 * Uses the same regex construction as buildHighlightSegments(), so the count
 * and the rendered marks are guaranteed to agree.
 */
export function countOccurrences(text: string, phrase: string): number {
  if (!text) return 0;
  const re = buildPhraseRegex(phrase);
  if (!re) return 0;

  let count = 0;
  for (const _ of text.matchAll(re)) count++;
  return count;
}

/**
 * Splits `text` into contiguous segments, flagging every case-insensitive
 * occurrence of `phrase`.
 *
 * Uses a RegExp over the ORIGINAL string rather than lowercasing both sides
 * and comparing indices: String.toLowerCase() can change string length for
 * some Unicode sequences (e.g. 'İ' → 'i̇'), which would misalign every slice
 * after the first such character. Matching with the 'i' flag keeps indices
 * aligned with the source text.
 *
 * Returns a single non-hit segment when the phrase is empty, so callers can
 * render unconditionally without a branch.
 */
export function buildHighlightSegments(text: string, phrase: string): HighlightSegment[] {
  if (!text) return [];

  const re = buildPhraseRegex(phrase);
  if (!re) return [{ text, hit: false }];

  const segments: HighlightSegment[] = [];
  let last = 0;

  for (const match of text.matchAll(re)) {
    const start = match.index ?? 0;
    if (start > last) segments.push({ text: text.slice(last, start), hit: false });
    segments.push({ text: match[0], hit: true });
    last = start + match[0].length;
  }

  if (last < text.length) segments.push({ text: text.slice(last), hit: false });

  return segments.length > 0 ? segments : [{ text, hit: false }];
}
