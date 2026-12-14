<!-- src/components/SearchResults3.svelte -->
<script lang="ts">
  import { onMount } from 'svelte';
  import { getCachedCatalog } from '../lib/catalogStore.js';
  import { filterTracksMulti } from '../lib/searchEngine.ts';
  import SearchResultsDisplay from './SearchResultsDisplay.svelte';
  import type { Track } from '../lib/types';

  interface Props {
    apiBase: string;
  }

  let { apiBase }: Props = $props();

  let allTracks: Track[] = $state([]);
  let isLoading = $state(true);
  let isStale = $state(false);
  let filteredTracks: Track[] = $state([]);

  let query: string = $state('');
  let selectedSpeakers: string[] = $state([]);
  let selectedCategories: string[] = $state([]);
  let selectedKeywords: string[] = $state([]);

  let includeAbstract: boolean = $state(false);
  // The phrase handed to the cards for abstract highlighting. Derived from the
  // trimmed query so each keystroke/URL hydration produces one value shared by
  // every rendered card, rather than each card re-trimming on its own.
  //
  // Independent of `includeAbstract` by design: if the toggle is off the
  // abstract cannot be WHY the track matched, so a phrase occurrence in the
  // prose is still useful to the reader, and tying it to the toggle would make
  // the highlight appear and disappear on an unrelated control.
  const highlightPhrase = $derived(query.trim());
  
  onMount(() => {
    loadCatalog();
    const handleCatalogUpdated = (event: Event) => {
      const tracks = (event as CustomEvent)?.detail?.tracks;
      if (Array.isArray(tracks)) {
        allTracks = tracks;
        isStale = false;
        applyLogic();
      }
    };
    window.addEventListener('search3-updated', handleUpdate as EventListener);
    window.addEventListener('catalog-updated', handleCatalogUpdated);
    return () => {
      window.removeEventListener('search3-updated', handleUpdate as EventListener);
      window.removeEventListener('catalog-updated', handleCatalogUpdated);
    };
  });

  function handleUpdate(event: Event) {
    const e = event as CustomEvent;
    query = e.detail.query;
    selectedSpeakers = e.detail.speakers;
    selectedCategories = e.detail.categories;
    selectedKeywords = e.detail.keywords;
    includeAbstract = e.detail.includeAbstract ?? false;
    applyLogic();
  }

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
      applyLogic();
    }
  }

  function hydrateFromUrl() {
    if (typeof window === 'undefined') return;
    const params = new URLSearchParams(window.location.search);

    const q = (params.get('q') || '').trim();
    if (q) query = q;

    const sp = params.get('speaker');
    if (sp) selectedSpeakers = sp.split(',').map(s => s.trim()).filter(Boolean);

    const cat = params.get('cat');
    if (cat) selectedCategories = cat.split(',').map(s => s.trim()).filter(Boolean);

    const kw = params.get('kw');
    if (kw) selectedKeywords = kw.split(',').map(s => s.trim()).filter(Boolean);

    const ab = params.get('abs');
    if (ab === '1') includeAbstract = true;
  }

  function applyLogic() {
    filteredTracks = filterTracksMulti(allTracks, {
      query,
      speakers: selectedSpeakers,
      categories: selectedCategories,
      keywords: selectedKeywords,
      includeAbstract
    });
  }
</script>

{#if isLoading}
  <div class="text-center py-8">
    <div class="text-sm text-gray-500 italic">Loading catalog...</div>
  </div>
{:else}
  <SearchResultsDisplay tracks={filteredTracks} {apiBase}  {highlightPhrase} {includeAbstract} />
{/if}
