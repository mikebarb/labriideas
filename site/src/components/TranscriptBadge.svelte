<!-- src/components/TranscriptBadge.svelte -->
<script lang="ts">
  // Shared icon badge for transcript / abstract availability with modal
  // open/close toggle behavior.
  //
  // INVARIANT (I1): abstract-hash non-empty ⇒ slim-hash non-empty.
  // Two base icons:
  //   - FileText   : abstract AND transcript are published
  //   - ScrollText : transcript only (no abstract)
  //   - (nothing)  : neither published
  //
  // TOGGLE BEHAVIOR:
  //   - Inactive (not currently viewing this lecture's transcript):
  //       plain icon → links to /transcript?file=<filename>
  //   - Active (currently viewing this lecture's transcript):
  //       icon with diagonal slash → links back to $lastNonTranscriptUrl
  //       (closing the transcript view and returning to where the user came from)
  //
  // NAVIGATION CONTRACT: rendered as a plain <a href> with NO
  // stopPropagation() and NO preventDefault(). Astro's ClientRouter
  // intercepts clicks via a delegated document listener, keeping the
  // persisted <Player> playing uninterrupted across open AND close.
  import { FileText, ScrollText } from '@lucide/svelte';
  import { hasAbstract, hasTranscript } from '../lib/dataUtils';
  import { currentTranscriptFile, lastNonTranscriptUrl } from '../lib/routeStore';
  import type { Track } from '../lib/types';

  interface Props {
    track: Partial<Track> | null | undefined;
    /** Visual theme matching the host surface. */
    variant?: 'light' | 'dark' | 'pill';
    /** Icon pixel size. */
    size?: number;
    /** Optional side effect on click (e.g. collapse mobile fullscreen player). */
    onNavigate?: () => void;
  }

  let {
    track,
    variant = 'light',
    size = 16,
    onNavigate,
  }: Props = $props();

  const transcriptAvailable = $derived(track ? hasTranscript(track as Track) : false);
  const abstractAvailable = $derived(track ? hasAbstract(track as Track) : false);
  const visible = $derived(Boolean(track?.filename) && (transcriptAvailable || abstractAvailable));

  // True when the user is currently viewing THIS track's transcript page.
  const isActive = $derived(
    Boolean(track?.filename) && $currentTranscriptFile === track?.filename
  );

  // Open this lecture's transcript when inactive; return to prior page when active.
  const href = $derived(
    !track?.filename
      ? '#'
      : isActive
        ? $lastNonTranscriptUrl
        : `/transcript?file=${encodeURIComponent(track.filename)}`
  );

  const label = $derived(
    isActive
      ? 'Close transcript'
      : abstractAvailable
        ? 'Abstract and transcript available — open transcript'
        : 'Transcript available — open transcript'
  );

  const variantClasses = $derived.by(() => {
    if (variant === 'dark' || variant === 'pill') {
      const baseColor = abstractAvailable
        ? 'text-amber-300 hover:text-amber-200'
        : 'text-emerald-400 hover:text-emerald-300';
      const activeBg = isActive
        ? 'bg-white/15 ring-1 ring-white/30'
        : 'hover:bg-white/10';
      return `${baseColor} ${activeBg} p-1.5 rounded-full`;
    }
    // Light surface (TrackCard)
    if (abstractAvailable) {
      return isActive
        ? 'bg-amber-100 text-amber-900 border border-amber-400 p-2 rounded-lg'
        : 'bg-amber-50 hover:bg-amber-100 text-amber-800 border border-amber-200 p-2 rounded-lg';
    }
    return isActive
      ? 'bg-emerald-100 text-emerald-900 border border-emerald-400 p-2 rounded-lg'
      : 'bg-emerald-50 hover:bg-emerald-100 text-emerald-800 border border-emerald-200 p-2 rounded-lg';
  });
</script>

{#if visible}
  <a
    {href}
    onclick={() => onNavigate?.()}
    class="inline-flex items-center justify-center transition shrink-0 {variantClasses}"
    aria-label={label}
    aria-current={isActive ? 'page' : undefined}
    title={label}
  >
    <span class="relative inline-flex items-center justify-center">
      {#if abstractAvailable}
        <FileText {size} class={isActive ? 'opacity-65' : ''} />
      {:else}
        <ScrollText {size} class={isActive ? 'opacity-65' : ''} />
      {/if}

      {#if isActive}
        <!-- Diagonal slash overlay matching Lucide's 24x24 viewBox -->
        <svg
          width={size}
          height={size}
          viewBox="0 0 24 24"
          fill="none"
          class="absolute inset-0 pointer-events-none"
          aria-hidden="true"
        >
          <line
            x1="3"
            y1="3"
            x2="21"
            y2="21"
            stroke="currentColor"
            stroke-width="2.25"
            stroke-linecap="round"
          />
        </svg>
      {/if}
    </span>
  </a>
{/if}
