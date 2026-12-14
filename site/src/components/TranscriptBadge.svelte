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
  // MATCH COUNT: an optional notification-style superscript showing how many
  // times the current search phrase occurs in the abstract. Only TrackCard
  // supplies it — the queue drawer, the player bar and the mobile pill have
  // no query in context, so a count there would be meaningless. A count of
  // zero renders nothing at all.
  //
  // TOGGLE BEHAVIOR:
  //   - Inactive (not viewing this lecture's transcript):
  //       plain icon → links to /transcript?file=<filename>
  //   - Active (currently viewing this lecture's transcript):
  //       icon with diagonal slash → links back to $lastNonTranscriptUrl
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
    /**
     * Number of occurrences of the search phrase in the abstract.
     * 0 (the default) renders no count at all.
     */
    matchCount?: number;
  }

  let {
    track,
    variant = 'light',
    size = 16,
    onNavigate,
    matchCount = 0,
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

  const label = $derived.by(() => {
    if (isActive) return 'Close transcript';
    if (abstractAvailable && matchCount > 0) {
      const noun = matchCount === 1 ? 'match' : 'matches';
      return `Abstract and transcript available — ${matchCount} ${noun} in the abstract`;
    }
    if (abstractAvailable) return 'Abstract and transcript available — open transcript';
    return 'Transcript available — open transcript';
  });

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

  // The count badge carries the same amber as the abstract state. The ring
  // separates it from the icon beneath without needing a new accent colour.
  const countClasses = $derived(
    variant === 'light'
      ? 'bg-amber-500 text-white ring-2 ring-white'
      : 'bg-amber-500 text-white ring-2 ring-neutral-900'
  );
</script>

{#if visible}
  <a
    {href}
    onclick={() => onNavigate?.()}
    class="relative inline-flex items-center justify-center transition shrink-0 {variantClasses}"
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

    <!-- Match count: notification-style superscript on the badge.
         aria-hidden because the accessible name already states the count in
         words — otherwise a screen reader would hear it twice. -->
    {#if matchCount > 0}
      <span
        aria-hidden="true"
        class="pointer-events-none absolute -top-1 -right-1 min-w-[1.05rem] h-[1.05rem] px-0.5 flex items-center justify-center rounded-full text-[9px] font-bold leading-none {countClasses}"
      >
        {matchCount > 9 ? '9+' : matchCount}
      </span>
    {/if}
  </a>
{/if}
