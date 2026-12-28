<!-- src/components/SearchFilter3.svelte -->
<script lang="ts">
  import { onMount } from 'svelte';
  import { getCachedCatalog } from '../lib/catalogStore.js';
  import { getNarrowedPool, mergeOptions, type MultiSearchParams } from '../lib/searchEngine.js';
  import { debounce } from '../lib/debounce.ts';
  import FilterPopover from './FilterPopover.svelte';
  import type { Track } from '../lib/types';

  let allTracks: Track[] = $state([]);
  let isStale = $state(false);
  let isLoading = $state(true);
  
  let query: string = $state('');
  let selectedSpeakers: string[] = $state([]);
  let selectedCategories: string[] = $state([]);
  let selectedKeywords: string[] = $state([]);
  // Whether the published abstract participates in matching.
  // Persisted in the URL as `abs=1` so a shared search link reproduces
  // the same result set.
  let includeAbstract: boolean = $state(false);

  // ─── Lazy pool gating ───
  //
  // getNarrowedPool() runs _applyConstraints over the WHOLE catalogue. With
  // the Abstract toggle on, each track evaluation builds a ~2 KB haystack, so
  // ONE pool costs ~2,036 array allocations, joins, and lowercasing passes —
  // and three pools derive from this component.
  //
  // Gating on which popover is open removes that entirely for the common case
  // where none is. This is safe rather than merely tidy: FilterPopover renders
  // its option list inside `{#if open}`, and its trigger button derives only
  // from `selected` and `label` — so an options array of [] while closed is
  // not observable anywhere.
  //
  // Only one popover can be open at a time; the parent enforces it.
  let openPopover: 'speakers' | 'categories' | 'keywords' | null = $state(null);

  /**
   * Shared empty result. A stable identity avoids handing FilterPopover a new
   * array on every recomputation of a closed pool.
   */
  const NO_OPTIONS: { value: string; isStale: boolean }[] = [];

  /**
   * Stable partition: selected options first, then the rest — each
   * group keeping its existing relative order. Selected items are
   * matched by exact value, the same comparison the toggle handlers
   * use, so the checkbox state and the grouping can never disagree.
   *
   * With nothing selected, returns the input array unchanged (same
   * identity) so the closed-popover NO_OPTIONS stability is preserved.
   */
  function selectedFirst(
    options: { value: string; isStale: boolean }[],
    selected: string[]
  ): { value: string; isStale: boolean }[] {
    if (selected.length === 0) return options;
    const sel = new Set(selected);
    const chosen = options.filter(o => sel.has(o.value));
    const rest = options.filter(o => !sel.has(o.value));
    return [...chosen, ...rest];
  }

  // ─── Pool derivation cost ───
  //
  // getNarrowedPool() runs _applyConstraints over the WHOLE catalogue, and
  // each track evaluation builds a searchable haystack by allocating an array,
  // joining it, and lowercasing the result. With the Abstract toggle on that
  // haystack is ~2 KB per lecture, so ONE pool costs ~2,036 haystack builds
  // and several megabytes of short-lived garbage.
  //
  // Three pools derive from this component (speakers, categories, keywords),
  // and all three previously depended DIRECTLY on `query` — so every keystroke
  // paid that cost three times, to refresh lists the user may not be looking
  // at.
  //
  // Two defences:
  //   1. POOL_DEBOUNCE_MS — the pools trail the query, so a burst of typing
  //      rebuilds them once the typist pauses rather than on every character.
  //   2. Lazy gating (to follow): compute a pool only while its popover is
  //      open. Not yet applied — needs FilterPopover's open state.
  //
  // The RESULT list is unaffected: it is driven by `search3-updated`, which is
  // debounced separately at QUERY_DEBOUNCE_MS. Results therefore stay snappy
  // while the option lists settle a moment later.

  /**
   * Pool debounce interval, in milliseconds.
   *
   * Deliberately longer than QUERY_DEBOUNCE_MS (300): the option lists are
   * secondary to the results, and a pool rebuild is ~3 orders of magnitude
   * more expensive than a dispatch decision. 400 ms keeps them visibly current
   * without competing with the search itself.
   */
  const POOL_DEBOUNCE_MS = 400;

  /** The query the POOL lists reflect. Trails `query` by POOL_DEBOUNCE_MS. */
  let poolQuery: string = $state('');

  const debouncedPoolSync = debounce(() => {
    poolQuery = query;
  }, POOL_DEBOUNCE_MS);

  // ─── V3 Configuration Toggle ───────────────────────────────────
  // Switch this to 'stale-at-top' later if user feedback indicates 
  // they want stale items separated from available ones.
  const SORT_MODE = 'alphabetical'; 
  // ───────────────────────────────────────────────────────────────

  // Params for POOL derivation only — note `query: poolQuery`, not `query`.
  //
  // Every OTHER field is live: clicking a speaker checkbox must update the
  // pools immediately, because that is a deliberate discrete action and a
  // lag would read as a broken control. Only the query trails.
  let poolParams: MultiSearchParams = $derived.by(() => {
    return {
      query: poolQuery,
      speakers: selectedSpeakers,
      categories: selectedCategories,
      keywords: selectedKeywords,
      includeAbstract
    };
  });

  // V3 Display Logic: Build the { value, isStale }[] lists inline
  // We don't need to hold the raw pools in the top-level scope.
   let speakerOptions: { value: string; isStale: boolean }[] = $derived.by(() => {
    if (openPopover !== 'speakers') return NO_OPTIONS;
    return selectedFirst(
      mergeOptions(
        getNarrowedPool(allTracks, poolParams, 'speakers'),
        selectedSpeakers
      ),
      selectedSpeakers
    );
  });

  let categoryOptions: { value: string; isStale: boolean }[] = $derived.by(() => {
    if (openPopover !== 'categories') return NO_OPTIONS;
    return selectedFirst(
      mergeOptions(
        getNarrowedPool(allTracks, poolParams, 'categories'),
        selectedCategories
      ),
      selectedCategories
    );
  });

  let keywordOptions: { value: string; isStale: boolean }[] = $derived.by(() => {
    if (openPopover !== 'keywords') return NO_OPTIONS;
    return selectedFirst(
      mergeOptions(
        getNarrowedPool(allTracks, poolParams, 'keywords'),
        selectedKeywords
      ),
      selectedKeywords
    );
  });

  async function loadCatalog() {
    try {
      const { tracks, isStale: stale } = await getCachedCatalog();
      allTracks = tracks;
      isStale = stale;
    } catch (e) {
      console.error('Failed to load catalog', e);
    } finally {
      isLoading = false;
      hydrateFromUrl();
      publishState();
    }
  }

  function hydrateFromUrl() {
    if (typeof window === 'undefined') return;
    const params = new URLSearchParams(window.location.search);
    
    const q = (params.get('q') || '').trim();
    if (q) query = q;
    // Seed the pool query synchronously: a debounced seed would render every
    // option on first paint and then visibly retract them.
    poolQuery = query;
    
    const sp = params.get('speaker');
    if (sp) selectedSpeakers = sp.split(',').map(s => s.trim()).filter(Boolean);
    
    const cat = params.get('cat');
    if (cat) selectedCategories = cat.split(',').map(s => s.trim()).filter(Boolean);
    
    const kw = params.get('kw');
    if (kw) selectedKeywords = kw.split(',').map(s => s.trim()).filter(Boolean);

    const ab = params.get('abs');
    if (ab === '1') includeAbstract = true;
  }


 onMount(() => {
    loadCatalog();
    const handleCatalogUpdated = (event: Event) => {
      const tracks = (event as CustomEvent)?.detail?.tracks;
      if (Array.isArray(tracks)) {
        allTracks = tracks;
        isStale = false;
      }
    };
    window.addEventListener('catalog-updated', handleCatalogUpdated);
    return () => {
      window.removeEventListener('catalog-updated', handleCatalogUpdated);
      // A timer surviving teardown would fire into a departed component.
      // The URL already holds the latest query, so nothing is lost.
      debouncedDispatch.cancel();
      debouncedPoolSync.cancel();
    };
  });

   // ─── Publishing: URL write (cheap) vs state dispatch (expensive) ───
  //
  // These were one function. They are split because only the SECOND half is
  // expensive: `search3-updated` makes SearchResults3 re-run the constraint
  // gate over ~2,036 tracks, rank them with Fuse, and re-render every result
  // card (including each card's abstract match scan). A six-character query
  // currently does that six times.
  //
  // The URL write stays synchronous on every keystroke. That is deliberate:
  // it is cheap, it was already per-keystroke behaviour, and it means the
  // query is never lost from the address bar if the user navigates away
  // before the debounce timer fires — a soft ClientRouter navigation unmounts
  // this component and cancels the pending dispatch.

  /** Writes the current filter state to the address bar. Cheap; always sync. */
  function writeUrl(): void {
    const params = new URLSearchParams();
    if (query) params.set('q', query);
    if (selectedSpeakers.length) params.set('speaker', selectedSpeakers.join(','));
    if (selectedCategories.length) params.set('cat', selectedCategories.join(','));
    if (selectedKeywords.length) params.set('kw', selectedKeywords.join(','));
    if (includeAbstract) params.set('abs', '1');
    const newUrl = params.toString()
      ? `${window.location.pathname}?${params.toString()}`
      : window.location.pathname;
    window.history.replaceState({}, '', newUrl);
  }

  /** Tells SearchResults3 (and any other listener) to recompute. Expensive. */
  function dispatchUpdated(): void {
    window.dispatchEvent(new CustomEvent('search3-updated', {
      detail: {
        query,
        speakers: selectedSpeakers,
        categories: selectedCategories,
        keywords: selectedKeywords,
        includeAbstract
      }
    }));
  }

  /**
   * Query debounce interval, in milliseconds.
   *
   * 300 ms is the standard type-ahead figure (Algolia publish it for
   * autocomplete): long enough to collapse the gap between keystrokes within
   * a word, short enough to feel immediate when the typist pauses between
   * words. 150 ms fires mid-word for a competent typist; 500 ms feels sluggish
   * for a filter that is entirely local.
   */
  const QUERY_DEBOUNCE_MS = 300;

  /**
   * Debounced dispatch, for TEXT INPUT ONLY.
   *
   * Filter popover clicks, the Abstract toggle and Clear all must stay
   * immediate: a click is a discrete, deliberate action, and an unexplained
   * 300 ms lag after a checkbox reads as a broken control rather than as
   * throttling.
   *
   * Created once at component scope. Recreating it per render would discard
   * the pending timer on every state change.
   */
  const debouncedDispatch = debounce(dispatchUpdated, QUERY_DEBOUNCE_MS);

  /**
   * Full, immediate publish. Used by every discrete control.
   *
   * Cancels any pending query dispatch first: this call already carries the
   * latest query, so allowing the timer to fire afterwards would run the
   * entire search a second time with identical state.
   */
  function publishState(): void {
    debouncedDispatch.cancel();
    writeUrl();
    dispatchUpdated();
  }

  /**
   * Publish while typing: URL now, dispatch after the typist pauses.
   */
  function publishQueryDebounced(): void {
    writeUrl();
    debouncedDispatch.call();
  }
  
  /**
   * Called by each FilterPopover when it opens or closes.
   *
   * On open, flushes any pending pool sync first: the mouse path closes a
   * popover the moment you click outside it, so the only way a popover can be
   * open while the query changes is keyboard navigation (Tab from the
   * popover's filter input into the main search box). Without the flush, that
   * case renders a momentarily stale option list, then widens it 400 ms later.
   *
   * The `else if` guard matters on close: opening one popover fires the
   * previous one's click-outside handler on the same document click, so a
   * bare `openPopover = null` could null the incoming popover's state.
   */
  function handlePopoverOpenChange(
    dimension: 'speakers' | 'categories' | 'keywords',
    isOpen: boolean
  ): void {
    if (isOpen) {
      debouncedPoolSync.flush();
      openPopover = dimension;
    } else if (openPopover === dimension) {
      openPopover = null;
    }
  }

  function clearAll() {
    query = '';
    poolQuery = '';           // immediate — the debounce would leave stale options
    selectedSpeakers = [];
    selectedCategories = [];
    selectedKeywords = [];
    includeAbstract = false;
    openPopover = null;
    debouncedPoolSync.cancel();
    publishState();
  }

  function toggleSpeaker(s: string) {
    selectedSpeakers = selectedSpeakers.includes(s) 
      ? selectedSpeakers.filter(x => x !== s) 
      : [...selectedSpeakers, s];
    publishState();
  }

  function toggleCategory(c: string) {
    selectedCategories = selectedCategories.includes(c) 
      ? selectedCategories.filter(x => x !== c) 
      : [...selectedCategories, c];
    publishState();
  }

  function toggleKeyword(k: string) {
    selectedKeywords = selectedKeywords.includes(k) 
      ? selectedKeywords.filter(x => x !== k) 
      : [...selectedKeywords, k];
    publishState();
  }
</script>

<div class="space-y-3">
  {#if isLoading}
    <div class="text-sm text-gray-500 italic">Loading catalog...</div>
  {:else}
    <input
      type="text"
      value={query}
      oninput={(e) => {
        // The bound value updates IMMEDIATELY on every keystroke — only the
        // dispatch waits. A debounced input value would make typing itself
        // feel laggy, which is the classic mis-fix for this problem.
        query = e.currentTarget.value;
        publishQueryDebounced();   // URL now, results after 300 ms
        debouncedPoolSync.call();  // option lists after 400 ms
      }}
      onkeydown={(e) => {
        // Enter: search now rather than making the user wait out the timer.
        // Guarded on isPending so a no-op Enter does not trigger a redundant
        // full search.
        if (e.key === 'Enter' && debouncedDispatch.isPending()) {
          e.preventDefault();
          debouncedDispatch.flush();
          // Flush the pools too, or they would lag behind a deliberate submit.
          debouncedPoolSync.flush();
        }
        // Escape: let the field's own behaviour stand (some users expect it
        // to clear); no custom handling here.
      }}
      placeholder="Search anything... (then refine below)"
      class="w-full border-2 rounded p-2 text-base"
    />

    <div class="flex flex-wrap gap-2">
      <FilterPopover
        label="Speaker"
        options={speakerOptions}
        selected={selectedSpeakers}
        onToggle={toggleSpeaker}
        color="bg-blue-100"
        onOpenChange={(isOpen) => handlePopoverOpenChange('speakers', isOpen)}
      />
      <FilterPopover
        label="Category"
        options={categoryOptions}
        selected={selectedCategories}
        onToggle={toggleCategory}
        color="bg-purple-100"
        onOpenChange={(isOpen) => handlePopoverOpenChange('categories', isOpen)}
      />
      <FilterPopover
        label="Keyword"
        options={keywordOptions}
        selected={selectedKeywords}
        onToggle={toggleKeyword}
        color="bg-orange-100"
        onOpenChange={(isOpen) => handlePopoverOpenChange('keywords', isOpen)}
      />
      <!--
        Abstract search toggle.
        Off by default: abstracts are long prose, so including them makes
        common words match almost every transcribed lecture. When ON, the
        abstract text is also searched as an exact-substring pass, so a
        phrase the user actually typed is always found.
      -->
      <button
        type="button"
        onclick={() => { includeAbstract = !includeAbstract; publishState(); }}
        class="text-xs px-2 py-1 rounded border transition self-center {includeAbstract
 ? 'bg-cyan-100 border-cyan-400 text-cyan-900 font-semibold'
                 : 'bg-gray-100 border-gray-300 text-gray-600 hover:bg-gray-200'}"
        aria-pressed={includeAbstract}
        title="Search the published abstract text as well as titles, speakers and keywords"
      >
        {includeAbstract ? '✓ Abstract' : 'Abstract'}
      </button>
      
      {#if query || selectedSpeakers.length || selectedCategories.length || selectedKeywords.length}
        <button
          type="button"
          onclick={clearAll}
          class="text-sm text-gray-500 hover:text-red-600 underline self-center"
        >
          Clear all
        </button>
      {/if}
    </div>
    {#if isStale}
      <div class="text-xs text-gray-400">Updating catalog in background...</div>
    {/if}
  {/if}
</div>
