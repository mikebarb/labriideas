<!-- src/components/SearchResultsDisplay.svelte -->
<script lang="ts">
  import TrackCardGroup from './TrackCardGroup.svelte';

  interface Props {
    tracks: any[];
    apiBase: string;
    /**
     * Phrase to highlight inside expanded abstracts. Optional: this component
     * is also rendered by RankedSearch.svelte, which has its own input and
     * never surfaces the query into results — '' means "render plain text".
     */
    highlightPhrase?: string;
    /** True when the Abstract search toggle is on. Gates the match count. */
    includeAbstract?: boolean;
  }

  let { tracks, apiBase, highlightPhrase = '', includeAbstract = false }: Props = $props();
</script>

<div class="space-y-2">
  {#if tracks.length === 0}
    <div class="text-center py-8">
      <p class="text-gray-500 italic">No tracks match your filters.</p>
    </div>
  {:else}
    <p class="text-sm text-gray-500 mb-4">
      {tracks.length} {tracks.length === 1 ? 'track' : 'tracks'} found
    </p>
    <TrackCardGroup items={tracks} {apiBase} {highlightPhrase} {includeAbstract}/>
  {/if}
</div>
