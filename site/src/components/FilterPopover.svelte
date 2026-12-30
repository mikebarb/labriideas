<!-- src/components/FilterPopover.svelte -->
<script lang="ts">
  interface Props {
    label: string;
    options: string[] | { value: string; isStale: boolean }[];
    selected: string[];
    onToggle: (val: string) => void;
    color?: string;
    stale?: string[];
    /**
     * Notifies the parent when this popover opens or closes.
     *
     * The parent uses it to compute the option list ONLY while the popover is
     * visible: getNarrowedPool() runs _applyConstraints over the whole
     * catalogue, so gating on open state removes that cost entirely for the
     * common case where no popover is on screen.
     *
     * One-way: the parent is told, never controls. `open` remains internal.
     *
     * Fires on EVERY close path (click-outside, focus-out, trigger toggle)
     * because all three route through setOpen().
     */
    onOpenChange?: (isOpen: boolean) => void;
  }

  let { label, options, selected, onToggle, color = 'bg-gray-100', stale = [], onOpenChange }: Props = $props();
  let open = $state(false);
  let filterText = $state('');

  // ─── V3-COMPATIBLE WRAPPER (added) ──────────────────────────────
  // Supports both the legacy `string[]` contract (used by V2) and the
  // new `{ value, isStale }[]` contract (used by V3).
  //
  // To revert to V2-only behavior:
  //   1. Remove this `displayOptions` derivation.
  //   2. Change the `{#each}` in the template back to:
  //        {#each filteredOptions as opt (opt)}
  //        ...selected.includes(opt)...
  //   3. Revert `filteredOptions` to operate on `options` directly.
  // ─────────────────────────────────────────────────────────────────
  let displayOptions = $derived(
    options.map(o => {
      const value = typeof o === 'string' ? o : o.value;
      const isStale = typeof o === 'string' 
        ? stale.includes(o) 
        : o.isStale;
      return { value, isStale };
    })
  );

  // ─── FILTERED LIST (CHANGED: selected items survive the filter) ───
  //
  // Previously this was a plain substring filter, which had a usability
  // bug: a SELECTED item that didn't contain the typed characters
  // vanished from the list while remaining active in the search — an
  // active filter with no visible representation.
  //
  // Now, when filterText is non-empty the displayed list is:
  //   1. ALL selected items, regardless of whether they match the
  //      filter text — at the top, in the list's current order.
  //   2. Non-selected items that match the filter text, in current order.
  //
  // A selected item that DOES match appears once (the two blocks are a
  // disjoint partition — no duplicates). Deselecting a ghosted item
  // drops it into block 2, where it disappears if it doesn't match —
  // correct feedback.
  //
  // The invariant this maintains, shared with SearchFilter3's
  // selected-first ordering: "whatever narrower view you are looking
  // at, selected items are always visible and always at top."
  //
  // The same filter runs whether the parent passes a live derived list
  // or a frozen snapshot (see SearchFilter3's open-snapshot design) —
  // it operates purely on what it is given, order-preserving either way.
  let filteredOptions: { value: string; isStale: boolean }[] = $derived.by(() => {
    const q = filterText.trim().toLowerCase();
    if (!q) return displayOptions;

    // Exact membership tests, same comparison the checkbox tick uses,
    // so the tick state and the grouping can never disagree.
    const sel = new Set(selected);
    const chosen = displayOptions.filter(o => sel.has(o.value));
    const rest = displayOptions.filter(
      o => !sel.has(o.value) && o.value.toLowerCase().includes(q)
    );
    return [...chosen, ...rest];
  });

  // ─── EMPTY STATE NOTE ─────────────────────────────────────────────
  // The template's "No matches found" test (filteredOptions.length === 0)
  // needs no change: under the rule above, the list is empty only when
  // there are NO selected items AND no matches — exactly the situation
  // the message describes. A filter matching nothing but with selections
  // present shows the selected block instead, which is correct.

  let searchInput: HTMLInputElement | undefined = $state();

  // Ref to the component's root element, for the focus-out test below.
  let rootEl: HTMLDivElement;

  function handleToggle(val: string) {
    onToggle(val);
  }

  /**
   * The only place `open` is written.
   *
   * There are now THREE mutation sites — the trigger click, the
   * click-outside handler, and the focus-out handler — and routing all
   * through here means a future fourth site cannot silently skip the
   * notification.
   *
   * The `open === next` guard matters: click-outside and focus-out fire
   * on overlapping interactions (e.g. a click on a non-focusable area
   * fires both), and notifying on those would make the parent recompute
   * state pointlessly.
   */
  function setOpen(next: boolean) {
    if (open === next) return;
    open = next;
    onOpenChange?.(next);
  }

  function clearAll(event: MouseEvent) {
    // Prevent the click from bubbling up to the parent <button> 
    // which would also open the popover.
    event.stopPropagation();
    
    // Create a copy and pass it up. We empty the list.
    selected.forEach(val => onToggle(val));
  }

  function handleClickOutside(node: HTMLElement) {
    const handleClick = (event: MouseEvent) => {
      if (!node.contains(event.target as Node)) {
        setOpen(false);
      }
    };
    document.addEventListener('click', handleClick, true);
    return {
      destroy() {
        document.removeEventListener('click', handleClick, true);
      }
    };
  }

  /**
   * NEW: close when FOCUS leaves the widget entirely.
   *
   * Purpose: make the keyboard path match the mouse path. Clicking into
   * the main search box closes this popover (click-outside); previously
   * TABbing into it did not, so a query could change while the popover
   * was open — a state the parent's option machinery had to handle
   * specially. With this handler, focus moving to the main search box
   * closes the popover exactly as a click does, so the parent's rule
   * becomes unconditional: the option list cannot go stale from query
   * changes, because the query can never change while a popover is open.
   *
   * Mechanics:
   *  - `relatedTarget` is where focus is GOING. Tabbing between rows
   *    inside the panel keeps it inside rootEl → the popover stays open.
   *  - Tabbing to the main search box, the Abstract button, another
   *    trigger, or the address bar lands outside → close.
   *  - A click on a non-focusable area fires focusout with a null
   *    relatedTarget → close. That duplicates the click-outside handler,
   *    harmlessly: the open === next guard absorbs it.
   *  - Like handleClickOutside, this goes through setOpen(), so
   *    onOpenChange fires and the parent clears any open-state data.
   */
  function handleFocusOut(event: FocusEvent) {
    const next = event.relatedTarget as Node | null;
    if (next && rootEl.contains(next)) return;
    setOpen(false);
  }

  $effect(() => {
    if (open) {
      Promise.resolve().then(() => {
        searchInput?.focus();
      });
      filterText = '';
    }
  });
</script>

<!-- CHANGED: onfocusout added to the root element (see handleFocusOut).
     bind:this gives the handler its own reference, separate from the
     use: action's node parameter, so the two mechanisms stay independent. -->
<div class="relative" use:handleClickOutside onfocusout={handleFocusOut} bind:this={rootEl}>
  <button
  type="button"
  onclick={() => setOpen(!open)}
  class="border px-3 py-1.5 rounded text-sm font-medium bg-white hover:bg-gray-50 flex items-center gap-2 min-w-26 justify-between"
>
  <!-- LEFT SIDE: Clear (X) and Label -->
  <span class="flex items-center gap-2 truncate">
    {#if selected.length > 0}
      <span
        role="button"
        tabindex="0"
        onclick={clearAll}
        onkeydown={(e) => { if (e.key === 'Enter' || e.key === ' ') clearAll(e as unknown as MouseEvent); }}
        title="Clear all selections"
        class="text-gray-400 hover:text-red-600 rounded-full w-5 h-5 flex items-center justify-center text-xs font-bold bg-gray-100 cursor-pointer"
      >
        ✕
      </span>
    {/if}
    
    <span class="truncate">{label}</span>
    
    {#if selected.length > 0}
      <span class="inline-block px-1.5 py-0.5 rounded-full {color} text-xs">
        {selected.length}
      </span>
    {/if}
  </span>
    
  <!-- RIGHT SIDE: Chevron (v) -->
  <span class="text-gray-400">▾</span>
</button>

  {#if open}
    <div class="absolute top-full left-0 mt-1 w-64 bg-white border rounded shadow-xl z-50 p-2 max-h-72 overflow-y-auto">
      <input
        type="text"
        bind:this={searchInput}
        bind:value={filterText}
        placeholder={`Search ${label.toLowerCase()}...`}
        class="w-full border rounded p-1.5 text-sm mb-2 focus:outline-none focus:ring-1 focus:ring-blue-400"
      />

      {#if filteredOptions.length === 0}
        <p class="text-xs text-gray-400 italic p-2">No matches found</p>
      {:else}
        {#each filteredOptions as { value, isStale } (value)}
          <label 
            class="flex items-center gap-2 p-1.5 hover:bg-gray-50 cursor-pointer text-sm rounded transition-opacity"
            class:opacity-50={isStale}
            title={isStale ? 'No tracks match with current filters' : ''}
          >
            <input
              type="checkbox"
              checked={selected.includes(value)}
              onchange={() => handleToggle(value)}
              class="cursor-pointer"
            />
            <span class="truncate">{value}</span>
          </label>
        {/each}
      {/if}
    </div>
  {/if}
</div>
