<!-- src/components/TranscriptView.svelte -->
<script lang="ts">
  import { onMount, tick } from 'svelte';
  import { getCachedCatalog } from '../lib/catalogStore.js';
  import { currentTrackStore, currentTimeStore, statusStore,  trackList } from '../lib/playerStore.js';
  import { ArrowLeft, Play, Pause, LoaderCircle } from '@lucide/svelte';
  import {
    cacheSlimBytes,
    fetchSlimFromNetwork,
    loadSlimFromCache,
    type SlimBlock,
    type SlimPayload,
  } from '../lib/slimClient';


  interface Props {
    apiBase: string;
  }
  let { apiBase }: Props = $props();

  // ─── State ───
  let filename = $state('');
  let payload: SlimPayload | null = $state(null);
  let track: any = $state(null);
  let isLoading = $state(true);
  let errorMessage = $state('');
  let loadedFromCache = $state(false);
  // One ref per rendered block, bound via bind:this. An array of refs is used
  // rather than querying by a data attribute: a missing or renamed
  // data-block-index would make querySelector return null and the autofocus
  // would fail silently, with no diagnostic anywhere.
  let blockEls: (HTMLElement | null)[] = $state([]);
  // Set true if the reader scrolls while autofocus is still retrying, so we
  // stop fighting them.
  let userScrolled = false;

  let isPlaying = $derived(
    $currentTrackStore?.filename === filename && $statusStore === 'playing'
  );

  // ─── Formatting ───
  // Display timestamp is formatted directly from the block's own `t`.
  // Never derived by bucket arithmetic — `t` is the truth.
  function formatClock(seconds: number): string {
    if (!isFinite(seconds) || seconds < 0) return '00:00';
    const total = Math.floor(seconds);
    const h = Math.floor(total / 3600);
    const m = Math.floor((total % 3600) / 60);
    const s = total % 60;
    const mm = h > 0 ? String(m).padStart(2, '0') : String(m);
    return h > 0
      ? `${h}:${mm}:${String(s).padStart(2, '0')}`
      : `${mm}:${String(s).padStart(2, '0')}`;
  }

  /**
   * The block containing the current playback position, for highlighting.
   * Only relevant when this lecture is the one playing.
   */
  const activeBlockIndex = $derived.by(() => {
    if (!payload || $currentTrackStore?.filename !== filename) return -1;
    const t = $currentTimeStore;
    let found = -1;
    for (let i = 0; i < payload.blocks.length; i++) {
      if (payload.blocks[i].t <= t + 0.5) found = i;
      else break;
    }
    return found;
  });

  onMount(async () => {
    const params = new URLSearchParams(window.location.search);
    filename = params.get('file') || '';

    if (!filename) {
      errorMessage = 'No lecture was specified.';
      isLoading = false;
      return;
    }

        try {
      // 1. Look up the catalogue entry (works offline from localStorage).
      const { tracks } = await getCachedCatalog();
      track = tracks.find((t: any) => t.filename === filename) ?? null;

      // 2. AUTHORITATIVE REMOVAL CHECK.
      if (track && !track['slim-hash']) {
        throw new Error('No transcript is published for this lecture.');
      }

      const expectedHash: string | undefined = track?.['slim-hash'] || undefined;

      // 3. Cache-first read. NOTE: no early `return` on the hit path — the
      //    one-shot autofocus below runs AFTER this try/catch/finally, so an
      //    early return would silently skip it for every cached transcript.
      const cached = await loadSlimFromCache(filename, expectedHash);
      if (cached) {
        payload = cached.payload;
        loadedFromCache = true;
      } else {
        // 4. Cache miss → fetch from R2 via signed URL.
        const loaded = await fetchSlimFromNetwork(filename, apiBase, expectedHash);
        payload = loaded.payload;
        loadedFromCache = false;

        // 5. Retention rule (I5).
        const inRetentionSet =
          $currentTrackStore?.filename === filename ||
          $trackList.some((t) => t.filename === filename);
        if (inRetentionSet) {
          const cacheKey = expectedHash || loaded.computedHash;
          cacheSlimBytes(filename, cacheKey, loaded.rawGz); // fire-and-forget
        }
      }
    } catch (err) {
      const isOfflineFailure =
        (typeof navigator !== 'undefined' && !navigator.onLine) ||
        (err instanceof TypeError && err.message.includes('Failed to fetch'));
      if (isOfflineFailure) {
        errorMessage =
          'You appear to be offline and this transcript is not cached locally. ' +
          'Add the lecture to your queue while online to read its transcript offline.';
      } else {
        errorMessage = err instanceof Error ? err.message : 'Could not load the transcript.';
      }
    } finally {
      isLoading = false;
    }
        // ─── One-shot autofocus ───
    //
    // Retried across a short window because Astro's ClientRouter performs
    // scroll restoration AFTER the island hydrates: a scroll issued only in
    // the first frame would be overridden and the page would silently sit at
    // the top. Any manual scroll cancels the remaining attempts so the reader
    // is never dragged back.
    if (payload) {
      await tick();

      const onUserIntent = () => {
        userScrolled = true;
        stopWatching();
      };
      const stopWatching = () => {
        window.removeEventListener('wheel', onUserIntent);
        window.removeEventListener('touchstart', onUserIntent);
        window.removeEventListener('keydown', onUserIntent);
      };

      window.addEventListener('wheel', onUserIntent, { passive: true });
      window.addEventListener('touchstart', onUserIntent, { passive: true });
      window.addEventListener('keydown', onUserIntent);

      const attempt = () => {
        if (!userScrolled) autofocusActiveBlock();
      };

      requestAnimationFrame(attempt); // after the current render
      setTimeout(attempt, 120);       // after the router's scroll restoration
      setTimeout(attempt, 350);       // after the view-transition settles
      setTimeout(stopWatching, 700);  // stop retrying either way
    }

  });

  /**
   * Seek to a block's timestamp.
   *
   * Dispatches 'play-track-at', which the Player handles in three cases:
   * already-current (seek in place), in-queue (seed the resume slot), or
   * streaming detour (load then seek). If no track is playing at all,
   * this starts the lecture at that point.
   */
  function seekTo(block: SlimBlock) {
    const target = track      ? { ...track, position: block.t }
      : ({ filename, title: filename, position: block.t } as any);

    window.dispatchEvent(
      new CustomEvent('play-track-at', {
        detail: { track: target, time: block.t, autoplay: true },
      })
    );
  }

  /**
   * Jump the transcript to the block matching the live playback position.
   *
   * Scope and timing:
   *  - One-shot per page load. Deliberately NOT a continuous $effect on
   *    activeBlockIndex, which would yank the page back on every minute
   *    boundary and make reading ahead impossible.
   *  - Only when audio is actually playing THIS lecture; otherwise the page
   *    opens at the top as before.
   *  - behavior:'auto' rather than 'smooth': a transition or scroll
   *    restoration can cancel a smooth animation mid-flight, leaving the
   *    page where it started.
   *
   * Returns true when a scroll was actually issued.
   */
  function autofocusActiveBlock(): boolean {
    if (!payload || activeBlockIndex < 0) return false;
    if ($currentTrackStore?.filename !== filename) return false;
    // 'buffering' counts as playing: the lecture is the active source and the
    // reader expects the same landing point.
    if ($statusStore !== 'playing' && $statusStore !== 'buffering') return false;

    const el = blockEls[activeBlockIndex];
    if (!el) return false;

    el.scrollIntoView({ block: 'center', behavior: 'auto' });
    return true;
  }

  function togglePlayback() {
    const target = track ?? ({ filename } as any);
    if ($currentTrackStore?.filename === filename) {
      window.dispatchEvent(new CustomEvent('toggle-play'));
      return;
    }
    window.dispatchEvent(
      new CustomEvent('play-track-at', { detail: { track: target, time: 0, autoplay: true } })
    );
  }
</script>

<div class="max-w-3xl mx-auto px-4 py-6">
  <!-- Header -->
  <button
    onclick={() => window.history.back()}
    class="inline-flex items-center gap-1 text-sm text-gray-500 hover:text-gray-800 mb-4"
  >
    <ArrowLeft size={16} /> Back
  </button>

  {#if isLoading}
    <div class="flex items-center gap-2 text-gray-500 italic">
      <LoaderCircle size={18} class="animate-spin" /> Loading transcript…
    </div>
  {:else if errorMessage}
    <div class="border border-red-300 bg-red-50 text-red-800 rounded p-4">
      {errorMessage}
    </div>
  {:else if payload}
    <h1 class="text-2xl font-bold text-gray-900 mb-1">
      {track?.title ?? payload.source_file}
    </h1>
    <p class="text-sm text-gray-500 mb-3">{track?.speaker ?? ''}</p>

    <div class="flex items-center gap-3 mb-6 pb-4 border-b border-gray-200">
      <button
        onclick={togglePlayback}
        class="bg-green-600 hover:bg-green-700 text-white px-4 py-2 rounded-lg font-bold transition flex items-center gap-2"
      >
        {#if isPlaying}
          <Pause size={18} fill="currentColor" /> Pause
        {:else}
          <Play size={18} fill="currentColor" /> Play
        {/if}
      </button>
      <span class="text-xs text-gray-400">
        {payload.blocks.length} blocks · {formatClock(payload.duration_seconds)}
        {#if !payload.reviewed}
          ·<span class="text-amber-600">unreviewed</span>
        {/if}
        {#if loadedFromCache}
          · <span class="text-emerald-600">offline ready</span>
        {/if}
      </span>
    </div>

    {#if payload.abstract}
      <div class="bg-gray-50 border border-gray-200 rounded p-4 mb-6">
        <p class="text-xs uppercase tracking-wide text-gray-400 mb-1">Abstract</p>
        <p class="text-sm text-gray-700 leading-relaxed whitespace-pre-line">{payload.abstract}</p>
      </div>
    {/if}

        <!-- Blocks -->
    <div class="space-y-1">
      {#each payload.blocks as block, i (i)}
        <button
          bind:this={blockEls[i]}
          onclick={() => seekTo(block)}
          class="w-full text-left flex gap-4 py-2 px-2 rounded transition hover:bg-gray-50 {i === activeBlockIndex ? 'bg-green-50 ring-1 ring-green-300' : ''}"
          aria-label="Play from {formatClock(block.t)}"
        >
          <span class="text-xs font-mono text-gray-400 tabular-nums w-12 shrink-0 pt-0.5">
            {formatClock(block.t)}
          </span>
          <span class="text-sm text-gray-800 leading-relaxed whitespace-pre-line">
            {block.text}
          </span>
        </button>
      {/each}
    </div>
  {/if}
</div>
