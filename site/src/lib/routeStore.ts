// src/lib/routeStore.ts
//
// Reactive route state for persisted components (notably <Player>, which uses
// transition:persist and therefore stays mounted across Astro ClientRouter
// navigations).
//
// Tracks two values:
//   - currentTranscriptFile : the ?file= lecture currently displayed on
//                             /transcript, or null on any other page.
//   - lastNonTranscriptUrl  : the most recent non-transcript path+query+hash,
//                             so clicking an active TranscriptBadge closes the
//                             transcript and returns to where the user was
//                             without breaking ClientRouter playback continuity.

import { writable } from 'svelte/store';

const RETURN_URL_KEY = 'labri_transcript_return_url';

function isTranscriptPath(pathname: string): boolean {
  return pathname.replace(/\/+$/, '') === '/transcript';
}

function readLocation(): { transcriptFile: string | null; nonTranscriptUrl: string | null } {
  if (typeof window === 'undefined') {
    return { transcriptFile: null, nonTranscriptUrl: null };
  }
  const { pathname, search, hash } = window.location;
  if (isTranscriptPath(pathname)) {
    const file = new URLSearchParams(search).get('file') || null;
    return { transcriptFile: file, nonTranscriptUrl: null };
  }
  return { transcriptFile: null, nonTranscriptUrl: `${pathname}${search}${hash}` || '/' };
}

function readStoredReturnUrl(): string {
  if (typeof sessionStorage === 'undefined') return '/';
  try {
    return sessionStorage.getItem(RETURN_URL_KEY) || '/';
  } catch {
    return '/';
  }
}

function writeStoredReturnUrl(url: string): void {
  if (typeof sessionStorage === 'undefined') return;
  try {
    sessionStorage.setItem(RETURN_URL_KEY, url);
  } catch {
    // Ignore storage quota/privacy-mode errors.
  }
}

const initial = readLocation();
if (initial.nonTranscriptUrl) {
  writeStoredReturnUrl(initial.nonTranscriptUrl);
}

export const currentTranscriptFile = writable<string | null>(initial.transcriptFile);
export const lastNonTranscriptUrl = writable<string>(
  initial.nonTranscriptUrl ?? readStoredReturnUrl()
);

function syncFromLocation(): void {
  const next = readLocation();
  currentTranscriptFile.set(next.transcriptFile);
  if (next.nonTranscriptUrl) {
    writeStoredReturnUrl(next.nonTranscriptUrl);
    lastNonTranscriptUrl.set(next.nonTranscriptUrl);
  }
}

// Register once in the browser. Astro's ClientRouter dispatches
// 'astro:page-load' on every soft navigation (and initial load); 'popstate'
// covers native browser Back/Forward transitions.
if (typeof window !== 'undefined') {
  document.addEventListener('astro:page-load', syncFromLocation);
  window.addEventListener('popstate', syncFromLocation);
}
