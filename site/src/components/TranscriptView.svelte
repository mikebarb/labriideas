<!-- src/components/TranscriptView.svelte -->
<script lang="ts">
  import { onMount } from 'svelte';
  import { getCachedCatalog } from '../lib/catalogStore.js';
  import { currentTrackStore, currentTimeStore, statusStore } from '../lib/playerStore.js';
  import { ArrowLeft, Play, Pause, LoaderCircle } from '@lucide/svelte';

  interface Props {
    apiBase: string;
  }
  let { apiBase }: Props = $props();

  // ─── The stt-slim/1 payload ───
  // Derived from the canonical pack by the publisher. Deliberately
  // minimal: no tokens, no probabilities, no audit data.
  interface SlimBlock {
    t: number;      // seek target in seconds — the truth, not a rounded minute
    text: string;   // prose for this block
  }
  interface SlimPayload {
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

  // ─── State ───
  let filename = $state('');
  let payload: SlimPayload | null = $state(null);
  let track: any = $state(null);
  let isLoading = $state(true);
  let errorMessage = $state('');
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
      // 1. Look up the catalogue entry — we need `hash` for OPFS
      //    caching and the descriptive metadata for the header.
      const { tracks } = await getCachedCatalog();
      track = tracks.find((t: any) => t.filename === filename) ?? null;

      // 2. Ask the server for a signed URL to the derived slim artefact.
      const res = await fetch(
        `${apiBase}/api/transcript?file=${encodeURIComponent(filename)}`
      );
      if (!res.ok) {
        const body = await res.text().catch(() => '');
        throw new Error(
          res.status === 404
            ? 'No transcript is published for this lecture.'
            : `Could not reach the transcript service (${res.status}). ${body}`
        );
      }
      const { url } = await res.json();

      // 3. Fetch and decompress the slim artefact directly from R2.
      const slimRes = await fetch(url);
      if (!slimRes.ok) throw new Error(`Could not download the transcript (${slimRes.status}).`);

      const buffer = await slimRes.arrayBuffer();
      let json: any;
      try {
        json = JSON.parse(new TextDecoder().decode(buffer));
      } catch {
        const ds = new DecompressionStream('gzip');
        const stream = new Response(buffer).body!.pipeThrough(ds);
        const blob = await new Response(stream).blob();
        json = JSON.parse(await blob.text());
      }

      if (json?.schema !== 'stt-slim/1') {
        throw new Error(`Unexpected transcript format: ${json?.schema ?? '(none)'}`);
      }
      payload = json as SlimPayload;
    } catch (err) {
      errorMessage = err instanceof Error ? err.message : 'Could not load the transcript.';
    } finally {
      isLoading = false;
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
