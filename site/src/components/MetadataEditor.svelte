<script lang='ts'>
  import MetadataForm from './MetadataForm.svelte';
  // Authenticated transport: /api/update-metadata is behind the Go
  // server's authMiddleware — a bare fetch carries no Bearer token and
  // 401s at the gate. authClient.fetch attaches the token and
  // auto-clears it if the session has expired.
  import { authClient } from '../lib/authClient';
  // Catalog source for the editable-field whitelist (see below).
  import { getCachedCatalog, refreshCatalog } from '../lib/catalogStore';

  type Props = {
    track: any | null;
    onClose?: () => void;
    apiBase?: string;
  };
  let { track = null, onClose = () => {}, apiBase = '' }: Props = $props();

  let editableMetadata = $state({});
  let isSaving = $state(false);
  let isSaved = $state(false);
  let errorMessage = $state('');
  
  // STT (transcript) panel state. Separate from the metadata save state
  // because the two operations are independent: saving metadata does not
  // touch the transcript, and uploading/removing the transcript does not
  // touch descriptive metadata.
  let isUploadingSTT = $state(false);
  let isSTTFilePicked = $state(false);
  let pendingSTTFile: File | null = $state(null);
  let sttError = $state('');
  let sttMessage = $state('');
  let sttFileInput: HTMLInputElement | undefined = $state();

  // Live companion fields for the Transcript panel.
  //
  // `track` is a prop holding a snapshot supplied by the parent. After an
  // upload or removal the published catalogue changes but the prop does not,
  // so reading track[...] in the panel would keep showing the pre-write state
  // ("No transcript published" immediately after uploading one). This local
  // copy is refreshed from the catalogue after each write.
  let companion = $state({
    'stt-hash': '',
    'slim-hash': '',
    'abstract-hash': '',
    'stt-reviewed': '',
  });

  function syncCompanionFrom(t: any) {
    companion = {
      'stt-hash': t?.['stt-hash'] ?? '',
      'slim-hash': t?.['slim-hash'] ?? '',
      'abstract-hash': t?.['abstract-hash'] ?? '',
      'stt-reviewed': t?.['stt-reviewed'] ?? '',
    };
  }

  $effect(() => {
    if (track) {
      editableMetadata = { ...track };
      syncCompanionFrom(track);
      isSaved = false;
      errorMessage = '';
    }
  });
 
 // Cancel function to revert changes
  function handleCancel() {
    editableMetadata = { ...track };
    isSaved = false;
    errorMessage = '';
    onClose();
  }

  // ─── Editable-field whitelist (derived, not hardcoded) ───
  // The authoritative field list is CatalogSchema in
  // publisher/pkg/schema/schema.go. It propagates to the client through
  // the catalog itself: every field the schema defines appears as a key
  // on catalog tracks. So the whitelist is DERIVED from the served
  // catalog at save time — a schema change in Go flows here automatically
  // with no mirror to keep in sync.
  //
  // Two rules keep the derivation safe:
  //
  // 1. Derive from the CATALOG, never from the edited track. The track
  //    in the editor may carry runtime fields (position, isActive, url,
  //    localBlob, ...) added by the player/queue layers — using its keys
  //    would whitelist the exact pollution this filter exists to block.
  //    Catalog tracks come straight from the server and carry only
  //    schema-defined fields.
  //
  // 2. Union keys across ALL tracks — optional fields (e.g. 'topten')
  //    may be absent from any single track, and a first-track-only
  //    derivation would silently make them uneditable.
  //
  // 'filename' and 'hash' are removed after derivation: filename travels
  // in the request envelope (the server looks up the object by it), and
  // hash is server-managed identity (the OPFS content key). 'audio-hash'
  // stays: the Copy-Over-Self update must preserve the fingerprint or
  // duplicate detection breaks.
  //
  // SERVER_MANAGED_FIELDS lists every field that must never be included in
  // the metadata save payload because it is owned by the system, not the
  // admin.
  //
  // Originals:
  //   filename — the object key (also travels in the envelope, not the body)
  //   hash     — the R2 ETag (server observes it, never authors it)
  //
  // Companion tier (Step 5b added these to the schema; Step 5f is the first
  // editor change after they exist on every catalogue track):
  //   stt-hash      — SHA-256 of the canonical .stt.json.gz
  //   slim-hash     — SHA-256 of the derived .slim.json.gz
  //   abstract-hash — SHA-256 of the abstract text
  //   stt-reviewed  — "true" / "false" review flag
  //
  // The server's updateMetadataHandler already rejects these four fields
  // (defence in depth), but excluding them here is the first line: it keeps
  // the save payload clean of any field the admin can never edit, and makes
  // the contract explicit at the exact place a future change is most likely
  // to touch.

  const SERVER_MANAGED_FIELDS = new Set([
    'filename',
    'hash',
    'stt-hash',
    'slim-hash',
    'abstract-hash',
    'stt-reviewed',
    'abstract',
  ]);

  function deriveEditableFields(catalogTracks: any[]): string[] {
    const fieldSet = new Set<string>();
    for (const t of catalogTracks) {
      if (t && typeof t === 'object') {
        for (const key of Object.keys(t)) fieldSet.add(key);
      }
    }
    return [...fieldSet].filter(key => !SERVER_MANAGED_FIELDS.has(key));
  }

  async function handleSave() {
    if (!track || isSaved) return;
    
    isSaving = true;
    isSaved = false;
    errorMessage = '';

    // 1. Derive the whitelist from the (cached) catalog. Fetched at save
    //    time rather than on mount: no state to go stale, no race between
    //    catalog load and the Save click — and getCachedCatalog resolves
    //    from memory when the catalog is already warm (AppShell preloads
    //    it), so this is effectively free.
    let editableFields: string[];
    try {
      const { tracks } = await getCachedCatalog();
      editableFields = deriveEditableFields(tracks ?? []);
    } catch (err) {
      console.error('MetadataEditor: catalog unavailable for field derivation:', err);
      errorMessage = 'Could not load the catalog to determine editable fields. Nothing was saved.';
      isSaving = false;
      return;
    }

    // BLOCK, never fall through: an empty whitelist would send an empty
    // metadata map and WIPE the track's metadata on R2.
    if (editableFields.length === 0) {
      errorMessage = 'No editable fields could be derived (empty catalog). Nothing was saved.';
      isSaving = false;
      return;
    }

    // 2. Whitelist: build the payload from derived fields ONLY, and only
    //    when the field exists on this track (optional fields absent from
    //    this track are simply not sent). Runtime fields on the incoming
    //    track are dropped by never being copied.
    const metadataPayload: Record<string, any> = {};
    for (const field of editableFields) {
      if (field in editableMetadata) {
        metadataPayload[field] = (editableMetadata as any)[field];
      }
    }

    try {
      const response = await authClient.fetch(`${apiBase}/api/update-metadata`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          filename: track.filename,
          metadata: metadataPayload
        })
      });

      if (!response.ok) {
        // CHANGED: surface the status (and server message when present)
        // instead of discarding it — "401" vs "500" sends the admin down
        // completely different debugging paths.
        if (response.status === 401) {
          // Session expired (TTL or server restart). authClient.fetch has
          // already cleared the dead token. The form data is INTENTIONALLY
          // left intact — re-login and press Save again; nothing is lost.
          errorMessage = 'Session expired — sign in again, then press Save. Your edits are still here.';
        } else {
          const errorText = await response.text().catch(() => '');
          errorMessage = `Save failed (server returned ${response.status}${errorText ? `: ${errorText}` : ''})`;
        }
        isSaved = false;
        return;
      }
      isSaved = true;
    } catch (error: unknown) {
      // Network-level failure (offline, server unreachable) — also keeps
      // the form data intact for a later retry.
      console.error('Save failed:', error);
      errorMessage = error instanceof Error ? error.message : 'Save failed';
      isSaved = false;
    } finally {
      isSaving = false;
    }
  }

  // ─── Transcripft (STT) handlers ───
  //
  // These call the dedicated companion endpoints, not updateMetadata.
  // The endpoints own the full validation, projection, and R2 writes
  // (Step 5b), so the browser side is a thin caller exactly like
  // /api/upload-track and /api/update-metadata already are.

    async function handleSTTFileChange(event: Event) {
    const input = event.currentTarget as HTMLInputElement;
    const file = input.files?.[0] ?? null;
    sttError = '';
    sttMessage = '';

    if (!file) {
      pendingSTTFile = null;
      isSTTFilePicked = false;
      return;
    }

    // Block identical re-uploads by comparing SHA-256 against track['stt-hash'].
    if (track?.['stt-hash'] && globalThis.crypto?.subtle) {
      const digest = await crypto.subtle.digest('SHA-256', await file.arrayBuffer());
      const hex = Array.from(new Uint8Array(digest))
        .map(b => b.toString(16).padStart(2, '0'))
        .join('');
      if (hex === track['stt-hash']) {
        pendingSTTFile = null;
        isSTTFilePicked = false;
        sttMessage = 'This exact transcript is already published (unchanged) — nothing to upload.';
        return;
      }
    }

    pendingSTTFile = file;
    isSTTFilePicked = true;
  }

  async function handleUploadSTT() {
    if (!pendingSTTFile || !track) return;
    isUploadingSTT = true;
    sttError = '';
    sttMessage = '';

    try {
      const formData = new FormData();
      formData.append('sttFile', pendingSTTFile);
      formData.append('filename', track.filename);
      // NOTE: do NOT set Content-Type — the browser adds the multipart
      // boundary. authClient.fetch must pass FormData through unchanged
      // (it does for the existing /api/upload-track path in
      // UploadManager.svelte, so the same contract applies here).

      const response = await authClient.fetch(`${apiBase}/api/upload-stt`, {
        method: 'POST',
        body: formData,
      });

      if (!response.ok) {
        const text = await response.text().catch(() => '');
        if (response.status === 401) {
          authClient.clearToken();
          sttError = 'Session expired — sign in again, then retry the upload.';
        } else {
          sttError = `Upload failed (${response.status}${text ? `: ${text}` : ''})`;
        }
        return;
      }

      const data = await response.json();

      if (data.status === 'success') {
        const warn = Array.isArray(data.warnings) && data.warnings.length
          ? `  ⚠ ${data.warnings.join('; ')}`
          : '';
        sttMessage = `Transcript uploaded (${data.blocks} blocks).${warn}`;
        if (sttFileInput) sttFileInput.value = '';
        pendingSTTFile = null;
        isSTTFilePicked = false;
        // Re-fetch catalogue AND abstract index, then dispatch
        // 'catalog-updated'. Player.svelte subscribes and re-syncs companion
        // hashes onto queued/playing tracks, so the transcript badge appears
        // in the player bar and queue drawer without a reload — and the slim
        // is background-cached for offline reading straight away.
        //
        // Replaces clearCatalogMemoryCache(): clearing left the catalogue
        // EMPTY with no event, so nothing could react to the change.
        //
        // `isUploadingSTT` stays true until this resolves (the finally block
        // clears it), so the button spinner honestly covers the refresh.
        await refreshCatalog();
        const fresh = (window.__LABRI_CATALOG__ ?? []).find(
          (t: any) => t.filename === track.filename
        );
        if (fresh) syncCompanionFrom(fresh);
      } else if (data.status === 'partial') {
        sttError = data.detail || 'Partial upload — refresh and retry to complete.';
        await refreshCatalog();
        const fresh = (window.__LABRI_CATALOG__ ?? []).find(
          (t: any) => t.filename === track.filename
        );
        if (fresh) syncCompanionFrom(fresh);
      } else {
        sttError = `Unknown response status: ${data.status ?? '(missing)'}`;
      }
    } catch (err: unknown) {
      sttError = err instanceof Error ? err.message : 'Upload failed';
    } finally {
      isUploadingSTT = false;
    }
  }

  async function handleRemoveSTT() {
    if (!track) return;
    const confirmed = confirm(
      `Remove the transcript for:\n\n"${track.filename}"\n\n` +
      `The MP3 and its descriptive metadata are kept. The transcript and ` +
      `abstract will be removed from the catalogue and the abstract index.`
    );
    if (!confirmed) return;

    isUploadingSTT = true;
    sttError = '';
    sttMessage = '';

    try {
      const response = await authClient.fetch(`${apiBase}/api/delete-stt`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ filename: track.filename }),
      });

      if (!response.ok) {
        if (response.status === 401) {
          authClient.clearToken();
          sttError = 'Session expired — sign in again, then retry the removal.';
        } else {
          sttError = `Remove failed (${response.status})`;
        }
        return;
      }

      const data = await response.json();
      if (data.status === 'success') {
        sttMessage = 'Transcript removed.';
        // Same refresh-on-write rule as the upload path: the badge must
        // disappear and Player's sweep must purge the cached slim, neither of
        // which happens without 'catalog-updated'.
        await refreshCatalog();
        const fresh = (window.__LABRI_CATALOG__ ?? []).find(
          (t: any) => t.filename === track.filename
        );
        if (fresh) syncCompanionFrom(fresh);
      } else if (data.status === 'partial') {
        sttError = data.detail || 'Partial removal — refresh and retry to complete.';
        await refreshCatalog();
        const fresh = (window.__LABRI_CATALOG__ ?? []).find(
          (t: any) => t.filename === track.filename
        );
        if (fresh) syncCompanionFrom(fresh);
      } else {
        sttError = `Unknown response status: ${data.status ?? '(missing)'}`;
      }
    } catch (err: unknown) {
      sttError = err instanceof Error ? err.message : 'Remove failed';
    } finally {
      isUploadingSTT = false;
    }
  }

</script>

{#if track}
  <div class="bg-slate-800 p-6 rounded-lg border border-cyan-500/50 shadow-xl flex flex-col min-h-0 overflow-hidden">
    <h3 class="text-lg font-bold text-cyan-400 mb-4">Edit: {track.filename}</h3>
    
    <!-- SHARED COMPONENT -->
      <div class="flex-1 overflow-y-auto pr-2">
      <MetadataForm 
        bind:metadata={editableMetadata}
        hiddenFields={['id', 'hash', 'audio-hash', 'stt-hash', 'slim-hash', 'abstract-hash', 'stt-reviewed']}
        readonlyFields={['filename', 'abstract']}
      />
    </div>

    <!-- ─── Transcript (STT) panel ───
         Read-only display of the four companion fields plus upload /
         replace / remove controls for the canonical pack. All four
         companion keys are in the catalogue on every track: empty
         string means "no transcript", non-empty means one is published.
    -->
    <div class="mt-4 p-3 bg-slate-900/60 border border-slate-700 rounded text-xs shrink-0">
      <h4 class="text-sm font-bold text-cyan-400 mb-2">Transcript</h4>

      {#if companion['stt-hash']}
        <!-- Existing transcript: show the short identity + controls -->
        <div class="grid grid-cols-[7rem_1fr] gap-x-2 gap-y-1 text-slate-400 mb-2">
          <span>STT hash</span><span class="font-mono text-slate-300">{companion['stt-hash'].substring(0, 16)}…</span>
          <span>Slim hash</span><span class="font-mono text-slate-300">{(companion['slim-hash'] ?? '').substring(0, 16)}{#if track['slim-hash']}…{/if}</span>
          <span>Abstract</span>
          <span class="text-slate-300">
            {#if companion['abstract-hash']}
              present ({(companion['abstract-hash']).substring(0, 16)}…)
            {:else}
              none
            {/if}
          </span>
          <span>Review</span>
          <span>
            {#if companion['stt-reviewed'] === 'true'}
              <span class="text-green-400">Reviewed</span>
            {:else if companion['stt-reviewed'] === 'false'}
              <span class="text-yellow-400">Unreviewed</span>
            {:else}
              <span class="text-slate-500">(unknown)</span>
            {/if}
          </span>
        </div>

        <div class="flex gap-2 mt-2">
          <input
            type="file"
            accept=".stt.json,application/json"
            onchange={handleSTTFileChange}
            bind:this={sttFileInput}
            disabled={isUploadingSTT}
            class="block text-xs text-slate-400 file:mr-2 file:py-1 file:px-2 file:rounded file:border-0 file:text-xs file:bg-cyan-500 file:text-slate-900 hover:file:bg-cyan-400 cursor-pointer flex-1"
          />
          {#if isSTTFilePicked}
            <button
              onclick={handleUploadSTT}
              disabled={isUploadingSTT}
              class="bg-cyan-500 hover:bg-cyan-400 disabled:opacity-50 text-slate-900 font-bold py-1 px-3 rounded text-xs shrink-0"
            >
              {isUploadingSTT ? '…' : 'Replace'}
            </button>
          {/if}
          <button
            onclick={handleRemoveSTT}
            disabled={isUploadingSTT}
            class="bg-red-900/60 hover:bg-red-800 text-red-200 font-bold py-1 px-3 rounded text-xs shrink-0"
          >
            Remove
          </button>
        </div>
      {:else}
        <!-- No transcript: prompt the admin to add one -->
        <p class="text-slate-500 italic mb-2">No transcript published.</p>
        <div class="flex gap-2">
          <input
            type="file"
            accept=".stt.json,application/json"
            onchange={handleSTTFileChange}
            bind:this={sttFileInput}
            disabled={isUploadingSTT}
            class="block text-xs text-slate-400 file:mr-2 file:py-1 file:px-2 file:rounded file:border-0 file:text-xs file:bg-cyan-500 file:text-slate-900 hover:file:bg-cyan-400 cursor-pointer flex-1"
          />
          {#if isSTTFilePicked}
            <button
              onclick={handleUploadSTT}
              disabled={isUploadingSTT}
              class="bg-cyan-500 hover:bg-cyan-400 disabled:opacity-50 text-slate-900 font-bold py-1 px-3 rounded text-xs shrink-0"
            >
              {isUploadingSTT ? '…' : 'Upload'}
            </button>
          {/if}
        </div>
      {/if}

      {#if sttError}
        <p class="mt-2 text-xs text-red-400">❌ {sttError}</p>
      {/if}
      {#if sttMessage}
        <p class="mt-2 text-xs text-cyan-400">{sttMessage}</p>
      {/if}
    </div>

    <div class="mt-6 flex gap-4 shrink-0">
      <button 
        onclick={handleCancel}
        disabled={isSaving}
        class="flex-1 bg-slate-700 hover:bg-slate-600 text-slate-200 font-bold py-2 px-4 rounded transition-colors">
        Close
      </button>

      <button 
        onclick={handleSave}
        disabled={isSaving || isSaved}
        class="flex-1 bg-cyan-500 hover:bg-cyan-400 disabled:opacity-60 disabled:cursor-not-allowed text-slate-900 font-bold py-2 px-4 rounded transition-colors">
        {#if isSaving}
          Saving...
        {:else if isSaved}
          ✅ Saved
        {:else}
          Save Metadata
        {/if}
      </button>
    </div>

    {#if errorMessage}
      <p class="mt-4 text-center text-sm font-medium text-red-400">
        ❌ {errorMessage}
      </p>
    {/if}
  </div>
{:else}
  <div class="text-slate-500 text-sm italic">Select a track to edit.</div>
{/if}
