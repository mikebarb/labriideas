<!-- src/components/TrackCard.svelte -->
<script lang="ts">
  import { sanitizeKeywords, companionKeywords, hasTranscript, hasAbstract } from '../lib/dataUtils.js';
  import { Download, Pencil, Play, Pause, LoaderCircle, Plus } from '@lucide/svelte';
  import TranscriptBadge from './TranscriptBadge.svelte';

  import { isAdmin as isAdminStore } from '../lib/appStatusStore';

  // Actions + download spinner come from the shared composable.
  import { useTrackActions } from '../lib/useTrackActions.svelte.js';
  // Global transition flag (the "switch lock")
  import { isTrackSwitching } from '../lib/transition.svelte.js';
  import { currentTrackStore, statusStore, trackList } from '../lib/playerStore.js';

  import { buildHighlightSegments, countOccurrences } from '../lib/highlight.js';

  interface Props {
    item: any;
    expanded?: boolean;
    ontoggle?: (filename: string) => void;
    children?: import('svelte').Snippet<[any]>;
    apiBase?: string;
     /**
     * Phrase to highlight inside the expanded abstract. '' (the default)
     * renders plain text, which is what the collapsed-card and RankedSearch
     * paths get.
     */
    highlightPhrase?: string;
     /**
     * True when the Abstract search toggle is on.
     *
     * The match count is shown only then: with the toggle off, the abstract
     * did not participate in matching, so a count beside the badge could be
     * misread as the reason the result appeared.
     */
    includeAbstract?: boolean;
  }

   let {
    item,
    expanded = false,
    ontoggle,
    children,
    apiBase = '',
    highlightPhrase = '',
    includeAbstract = false,
  }: Props = $props();

  const keywords = $derived(sanitizeKeywords(item.keywords ?? []));
  const categoryText = $derived(formatCategory(item.category));

  // Synthesized companion markers. These are derived from the
  // machine-managed catalogue tier — never stored in R2 metadata, and
  // never merged into track.keywords (so an admin save cannot write  // them back).
  const companionMarks = $derived(companionKeywords(item));
  const hasTranscriptFile = $derived(hasTranscript(item));
  const hasAbstractText = $derived(hasAbstract(item));

  // The published abstract, merged in from abstracts.json.gz.
  const abstractText = $derived(
    typeof item.abstract === 'string' ? item.abstract.trim() : ''
  );
  
  // Occurrences of the search phrase in the published abstract, rendered as
  // a superscript on the transcript badge. Lets the reader see that the
  // phrase appears in the prose without expanding the card.
  //
  // Guarded on includeAbstract: with the toggle off the abstract was not
  // part of the search haystack, so a count would imply a match reason that
  // does not exist. (To show the count whenever the phrase occurs, toggle or
  // not, drop the includeAbstract term from the guard — the count would then
  // always equal the number of highlights in the expanded panel.)
  const abstractMatchCount = $derived(
    includeAbstract && abstractText.length > 0 && highlightPhrase.trim().length > 0
      ? countOccurrences(abstractText, highlightPhrase)
      : 0
  );

  // Visual state (native $store auto-subscription — reliable here)
  const isPlaying = $derived($currentTrackStore?.filename === item.filename && $statusStore === 'playing');
  const isCurrent = $derived($currentTrackStore?.filename === item.filename);
  const isPlayerLoading = $derived($statusStore === 'loading' || $statusStore === 'buffering');
  const queued = $derived(!!$trackList.find(t => t.filename === item.filename));

  // ─── Loading state: the bulletproof switch-lock logic ───
  // Local pending: immediate spinner on THIS card only, set on click.
  let isPending = $state(false);

  // Store-based loading is only trusted when NO transition is in flight.
  // During a switch, currentTrackStore still holds the OLD track, so its
  // signal is ambiguous — only the clicked card (isPending) may spin.
  const isLoading = $derived(
    isPending || (!isTrackSwitching() && isCurrent && isPlayerLoading)
  );

  // When the transition completes, the store state is authoritative again.
  $effect(() => {
    if (!isTrackSwitching() && isPending) isPending = false;
  });

  // ─── Actions + download spinner from the shared composable ───
  const { isDownloading, handlePlay, handleQueue, handleDownload } =
    useTrackActions(() => item, () => apiBase);

  function handlePlayLocal(event: MouseEvent) {
    isPending = true; // Immediate feedback on THIS card
    handlePlay(event); // Composable raises the switch lock + dispatches play
  }

  // TrackCard stays decoupled from the editor; the parent decides
  // how the editor is mounted.
  function handleEdit(event: MouseEvent) {
    event.stopPropagation();
    window.dispatchEvent(new CustomEvent('edit-track', { detail: { track: item } }));
  }

  function formatCategory(category: string | string[] | undefined): string {
    if (!category) return '';
    if (Array.isArray(category)) return category.join(', ');
    return category;
  }
</script>

<div class="border rounded bg-white transition-all hover:border-gray-300 {expanded ? 'bg-gray-50' : ''}">
  <!-- Header: arrow on left, title/speaker in middle, play button on right -->
  <div class="w-full p-4 flex items-center gap-3 min-h-11">
    
    <!-- Expand/collapse arrow (left) -->
    <button
      class="text-gray-400 p-1 rounded hover:bg-gray-200 transition shrink-0"
    onclick={() => ontoggle?.(item.filename)}>
      {expanded ? '▼' : '▶'}
    </button>
  
    <!--
    <button class="flex-1 min-w-0 text-left" onclick={() => ontoggle?.(item.filename)}>
      <p class="font-medium text-gray-900 wrap-break-words line-clamp-2">{item.title ?? item.filename}</p>
      <p class="text-sm text-gray-500 truncate">{item.speaker}</p>
    </button>
    -->
    <button class="flex-1 min-w-0 text-left" onclick={() => ontoggle?.(item.filename)}>
      <p class="font-medium text-base text-gray-900 leading-snug pb-0 line-clamp-2">{item.title ?? item.filename}</p>
      <p class="text-sm text-gray-500 truncate pb-0">{item.speaker}</p>
    </button>

    <!-- Companion badges: derived from the catalogue's machine-managed
         third tier. Rendered as small, muted markers so they read as
         status rather than as editable metadata. -->
    <!-- Unified transcript / abstract badge: visible without expanding,
         plain <a> so ClientRouter keeps playback uninterrupted. -->
    <TranscriptBadge
      track={item}
      variant="light"
      size={18}
      matchCount={abstractMatchCount}
    />

    <!-- NEWPLAY BUTTON -->
    <button
      onclick={handlePlayLocal}
      disabled={isLoading}
      class="bg-green-600 hover:bg-green-700 text-white px-4 py-2 rounded-lg font-bold transition shrink-0
             disabled:opacity-60 disabled:cursor-not-allowed flex items-center gap-2"
      aria-label={isPlaying ? 'Pause track' : 'Play track'}
    >
      {#if isLoading}
        <LoaderCircle size={18} class="animate-spin" /> Loading
      {:else if isPlaying}
        <Pause size={18} fill="currentColor" /> Pause
      {:else}
        <Play size={18} fill="currentColor" /> Play
      {/if}
    </button>
  </div>

  <!-- Expanded content: keywords/category on left, snippet buttons on right -->
  <!-- Expanded content: category/keywords + actions on one row,
       published abstract as a full-width block beneath it. -->
  {#if expanded}
    <div class="px-4 pb-4 border-t border-gray-200 pt-4 ml-7">

      <!-- Row 1: metadata left, actions right -->
      <div class="flex items-start justify-between gap-4">

        <!-- Keywords and category (left) -->
        <div class="flex flex-col gap-2 flex-1 min-w-0">
          {#if categoryText}
            <span class="inline-block text-xs bg-blue-100 text-blue-800 px-2 py-1 rounded">
              {categoryText}
            </span>
          {/if}
          {#if keywords.length > 0}
            <div class="flex flex-wrap gap-1">
              {#each keywords as kw (kw)}
                <span class="text-xs bg-gray-100 text-gray-600 px-2 py-0.5 rounded border border-gray-200">
                  #{kw}
                </span>
              {/each}
            </div>
          {/if}
        </div>

        <!-- Action buttons (right-aligned) -->
        <div class="flex items-center gap-2 shrink-0">
          <!--
            QUEUE BUTTON: adds the track to the queue and triggers a
            background download to OPFS. Does NOT auto-play. Grayed out
            with a checkmark when the track is already queued.
          -->
          <button
            onclick={handleQueue}
            disabled={queued}
            class="bg-gray-100 hover:bg-gray-200 text-gray-700 p-2 rounded-lg transition
                    disabled:opacity-50 disabled:cursor-not-allowed"
            aria-label={queued ? 'Already in queue' : 'Add to queue'}
          >
            {#if queued}
              <span class="text-xs">✓</span>
            {:else}
              <Plus size={16} />
            {/if}
          </button>

          {#if $isAdminStore}
            <button
              onclick={handleEdit}
              class="bg-gray-100 hover:bg-gray-200 text-gray-700 p-2 rounded-lg transition"
              aria-label="Edit track"
            >
              <Pencil size={16} />
            </button>

            <button
              onclick={handleDownload}
              disabled={isDownloading}
              class="bg-gray-100 hover:bg-gray-200 text-gray-700 p-2 rounded-lg transition
                      disabled:opacity-50 disabled:cursor-wait"
              aria-label="Download track"
            >
              {#if isDownloading}
                <div class="w-4 h-4 border-2 border-gray-500 border-t-transparent rounded-full animate-spin"></div>
              {:else}
                <Download size={16} />
              {/if}
            </button>
          {/if}

          <!-- Optional extra buttons (children snippet) -->
          {#if children}
            {@render children(item)}
          {/if}
        </div>
      </div>

      <!-- Row 2: published abstract, full width.
           Merged at runtime from abstracts.json.gz; the catalogue carries
           only abstract-hash. Placed OUTSIDE the flex row above because
           prose needs the full width and must not compete with the
           keyword column for space.

           Segments, not {@html}: abstract content renders as text nodes, so
           it can never become markup. {#each} keeps whitespace-pre-line
           working because the segments are the <p>'s own text children.
           The tags are deliberately written on one line — a newline between
           the {#if} branches would become a text node and inject stray
           spaces mid-abstract. -->
      {#if abstractText}
        {@const abstractSegments = buildHighlightSegments(abstractText, highlightPhrase)}
        <div class="mt-4 pt-3 border-t border-gray-200">
          <p class="text-xs uppercase tracking-wide text-gray-400 mb-1">Abstract</p>
          <p class="text-sm text-gray-700 leading-relaxed whitespace-pre-line">
            {#each abstractSegments as seg, i (i)}{#if seg.hit}<mark class="bg-yellow-200 text-gray-900 rounded-sm px-0.5">{seg.text}</mark>{:else}{seg.text}{/if}{/each}
          </p>
        </div>
      {/if}
    </div>
  {/if}

</div>
