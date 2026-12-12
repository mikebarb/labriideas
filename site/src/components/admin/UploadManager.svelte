<script>
  import SparkMD5 from 'spark-md5';
  import { onMount, onDestroy } from 'svelte';
  import MetadataForm from '../MetadataForm.svelte';
  import { getCatalog, refreshCatalog } from '../../lib/catalogStore';
  // NEW: authenticated transport. /api/upload-track is behind authMiddleware,
  // so the upload MUST carry the Bearer token or it 401s at the gate.
  import { authClient } from '../../lib/authClient';

  // Catalog is internal state (the .astro page passes nothing in) —
  // loaded via the store on mount, used for duplicate checks and as the
  // metadata-form template.
  let catalog = $state({ tracks: [] });
  let isCatalogLoading = $state(true);

  // Machine-managed companion fields present on catalogue tracks.
  // Never authored by admins on upload (written exclusively by /api/upload-stt).
  const COMPANION_FIELDS = ['stt-hash', 'slim-hash', 'abstract-hash', 'stt-reviewed', 'abstract'];

  let fileInput;        // Main multi-file input (.mp3 and/or .stt.json)
  let partnerFileInput; // Secondary input for attaching the missing partner file

  let selectedFile = $state(null);    // Selected .mp3 File (if any)
  let selectedSTTFile = $state(null); // Selected .stt.json File (if any)
  let fileAudioHash = $state("");
  let isCalculatingHash = $state(false);
  let duplicateWarning = $state("");

  // Pairing state resolved by applyFileSelection():
  //   'none'          → nothing selected
  //   'mp3-only'      → new MP3 without transcript (existing behaviour)
  //   'pair'          → new MP3 + matching .stt.json uploaded together
  //   'stt-only'      → .stt.json for an MP3 that already exists in catalogue
  //   'stt-needs-mp3' → .stt.json selected, but MP3 is absent from catalogue (blocked)
  let uploadMode = $state('none');
  let sttTargetFilename = $state(""); // Exact <stem>.mp3 target for /api/upload-stt
  let pairingNotice = $state("");     // Informational note (e.g. "MP3 already exists; STT only")
  let pairingError = $state("");      // Blocking pairing error (stem mismatch, wrong type, etc.)
  let sttWarnings = $state([]);       // Non-blocking quality warnings returned by /api/upload-stt

  let metadata = $state({});
  let isUploading = $state(false);
  let uploadProgress = $state(0);
  let statusMessage = $state("");

  let previewUrl = $state(""); // Stores the temporary local blob URL
  let previewTrack = $state(null); // Stores the temporary track object for the player

  // Fetch the catalog as soon as the component loads
  onMount(async () => {
    try {
      // Use the store! It handles GZIP, Memory Cache, LocalStorage, and ETags.
      const tracksArray = await getCatalog(); 
      catalog = { tracks: tracksArray }; 
      console.log("Catalog loaded with", catalog.tracks.length, "tracks.");
    } catch (error) {
      console.error("Error fetching catalog:", error);
      duplicateWarning = "⚠️ Could not load existing catalog. Duplicate checks are disabled.";
    } finally {
      isCatalogLoading = false;
    }
  });

  // On destroy, stop audio and revoke the URL so you don't leak memory
  onDestroy(() => {
    if (previewTrack) {
      window.dispatchEvent(new CustomEvent('preview-discarded', {
        detail: { filename: previewTrack.filename }
      }));
    }
    if (previewUrl) URL.revokeObjectURL(previewUrl);
  });

   // Helper to generate a blank metadata object with ALL schema keys
  function generateBlankMetadata(filename, audioHash) {
    const blank = {
      filename: filename,
      'audio-hash': audioHash,
      title: filename.replace(/\.[^/.]+$/, ""),
      artist: ""
    };

    // If catalog is loaded, copy its keys to ensure we show ALL possible fields
    if (catalog.tracks && catalog.tracks.length > 0) {
      const templateTrack = catalog.tracks[0];
      for (const key of Object.keys(templateTrack)) {
        if (!(key in blank)) {
          blank[key] = ""; // Initialize missing schema fields as empty
        }
      }
    }

    // Remove internal system fields and machine-managed companion fields
    // so they never appear as editable inputs or travel on /api/upload-track.
    delete blank.id;
    delete blank.hash;
    for (const key of COMPANION_FIELDS) {
      delete blank[key];
    }

    return blank;
  }

  // Reset the uploader to its initial state
  function handleCancelUpload() {
    // Stop the preview BEFORE revoking: an already-loaded element keeps
    // playing a revoked blob (the player handles the explicit stop).
    if (previewTrack) {
      window.dispatchEvent(new CustomEvent('preview-discarded', {
        detail: { filename: previewTrack.filename }
      }));
    }

    // Release the preview blob URL BEFORE clearing state.
    if (previewUrl) URL.revokeObjectURL(previewUrl);
    previewUrl = "";
    previewTrack = null;

    selectedFile = null;
    selectedSTTFile = null;
    fileAudioHash = "";
    metadata = {};
    duplicateWarning = "";
    uploadMode = 'none';
    sttTargetFilename = "";
    pairingNotice = "";
    pairingError = "";
    sttWarnings = [];
    statusMessage = "";
    isCalculatingHash = false;

    // Reset both native HTML file inputs so they are ready for a new selection
    if (fileInput) fileInput.value = '';
    if (partnerFileInput) partnerFileInput.value = '';
  }

  // Classifies a chosen File as 'mp3' or 'stt' and returns its exact-case stem.
  // Case is preserved byte-for-byte per Invariant 11; never normalised.
  function parseUploadFile(file) {
    const name = file.name;
    const lower = name.toLowerCase();
    if (lower.endsWith('.stt.json') && name.length > 9) {
      return { kind: 'stt', stem: name.slice(0, -9) };
    }
    if (lower.endsWith('.mp3') && name.length > 4) {
      return { kind: 'mp3', stem: name.slice(0, -4) };
    }
    return { kind: 'unknown', stem: '' };
  }

  // Stops and revokes any active local audio preview.
  function clearLocalPreview() {
    if (previewTrack) {
      window.dispatchEvent(new CustomEvent('preview-discarded', {
        detail: { filename: previewTrack.filename }
      }));
    }
    if (previewUrl) URL.revokeObjectURL(previewUrl);
    previewUrl = "";
    previewTrack = null;
  }

  // Computes lowercase 64-char hex SHA-256 over raw file bytes, matching
  // Go's stt.SHA256Hex (Invariant 14). Returns "" if Web Crypto is
  // unavailable (e.g. non-localhost plain HTTP), degrading gracefully.
  async function calculateSHA256Hex(file) {
    if (!globalThis.crypto?.subtle) return "";
    const buffer = await file.arrayBuffer();
    const digest = await crypto.subtle.digest('SHA-256', buffer);
    return Array.from(new Uint8Array(digest))
      .map(b => b.toString(16).padStart(2, '0'))
      .join('');
  }

  // 1a. Primary multi-file input handler (1 or 2 files: .mp3 and/or .stt.json)
  async function handleFileChange(event) {
    const files = Array.from(event.target.files || []);
    if (files.length === 0) return;

    // Reset partner picker when starting a fresh primary selection
    if (partnerFileInput) partnerFileInput.value = '';

    let mp3File = null;
    let sttFile = null;

    for (const file of files) {
      const info = parseUploadFile(file);
      if (info.kind === 'mp3') {
        if (mp3File) {
          pairingError = "❌ Please select at most one .mp3 file at a time.";
          uploadMode = 'none';
          return;
        }
        mp3File = file;
      } else if (info.kind === 'stt') {
        if (sttFile) {
          pairingError = "❌ Please select at most one .stt.json file at a time.";
          uploadMode = 'none';
          return;
        }
        sttFile = file;
      } else {
        pairingError = `❌ Unsupported file "${file.name}". Select an .mp3 file and/or a matching .stt.json pack.`;
        uploadMode = 'none';
        return;
      }
    }

    await applyFileSelection(mp3File, sttFile);
  }

  // 1b. Partner input handler: merges a newly picked .mp3 or .stt.json
  //     with whichever file is already selected, without losing progress.
  async function handlePartnerFileChange(event) {
    const file = event.target.files?.[0];
    if (!file) return;

    const info = parseUploadFile(file);
    if (info.kind === 'mp3') {
      await applyFileSelection(file, selectedSTTFile);
    } else if (info.kind === 'stt') {
      await applyFileSelection(selectedFile, file);
    } else {
      pairingError = `❌ Unsupported file "${file.name}". Select a matching .mp3 or .stt.json file.`;
    }
    if (partnerFileInput) partnerFileInput.value = '';
  }

  // 1c. Resolves the 4-case pairing rules for (mp3File, sttFile).
  async function applyFileSelection(mp3File, sttFile) {
    // Clear previous messages/state before re-evaluating
    duplicateWarning = "";
    pairingNotice = "";
    pairingError = "";
    sttWarnings = [];
    statusMessage = "";
    selectedFile = mp3File;
    selectedSTTFile = sttFile;

    const mp3Info = mp3File ? parseUploadFile(mp3File) : null;
    const sttInfo = sttFile ? parseUploadFile(sttFile) : null;

    // Hard gate when both files are chosen: exact-case stem must match.
    if (mp3Info && sttInfo && mp3Info.stem !== sttInfo.stem) {
      clearLocalPreview();
      metadata = {};
      uploadMode = 'none';
      sttTargetFilename = "";
      pairingError = `❌ Filename stem mismatch: "${mp3File.name}" and "${sttFile.name}" must share the exact same stem (case-sensitive).`;
      return;
    }

    const stem = mp3Info ? mp3Info.stem : sttInfo.stem;
    const targetMP3 = mp3File ? mp3File.name : `${stem}.mp3`;
    sttTargetFilename = targetMP3;

    const existingTrack = !isCatalogLoading && catalog.tracks
      ? catalog.tracks.find(track => track.filename === targetMP3)
      : null;

    // CASE A: STT is present AND target MP3 already exists in R2/catalog.
    // Even if the admin also selected the MP3, we upload ONLY the transcript
    // rather than blocking with a duplicate-MP3 error.
    if (sttFile && existingTrack) {
      clearLocalPreview();
      metadata = {};
      fileAudioHash = "";
      uploadMode = 'stt-only';

      // Skip identical re-uploads (matches bulk-upload's stt-hash skip rule
      // and UploadManager's duplicate MP3 check). Prevents wasted Render
      // bandwidth and catches accidentally picking an unmodified pack.
      if (existingTrack['stt-hash']) {
        const localSTTHash = await calculateSHA256Hex(sttFile);
        if (localSTTHash && localSTTHash === existingTrack['stt-hash']) {
          duplicateWarning = `⚠️ "${sttFile.name}" is identical to the transcript already published for "${targetMP3}" (unchanged) — nothing to upload.`;
          return;
        }
      }

      const replaceNote = existingTrack['stt-hash']
        ? ' This will replace the existing transcript.'
        : '';
      pairingNotice = mp3File
        ? `ℹ️ "${targetMP3}" already exists in the catalog — MP3 upload skipped; only "${sttFile.name}" will be uploaded.${replaceNote}`
        : `✅ Matched existing catalog track "${targetMP3}". Ready to upload "${sttFile.name}".${replaceNote}`;
      return;
    }

    // CASE B: STT only, and target MP3 is NOT in catalog → block and prompt
    // for the matching MP3 (no orphan transcripts allowed).
    if (sttFile && !mp3File && !existingTrack) {
      clearLocalPreview();
      metadata = {};
      fileAudioHash = "";
      uploadMode = 'stt-needs-mp3';
      pairingError = `⛔ "${targetMP3}" is not in the catalog yet. A transcript cannot be uploaded without its MP3 — select "${targetMP3}" below to upload both as a pair.`;
      return;
    }

    // CASE C & D: MP3 is present (either alone, or paired with a matching STT
    // for a brand-new track). Run audio hashing, duplicate checks, metadata
    // form population, and local audio preview.
    uploadMode = sttFile ? 'pair' : 'mp3-only';
    if (sttFile) {
      pairingNotice = `✅ Paired "${mp3File.name}" + "${sttFile.name}". Both will be uploaded together.`;
    }

    try {
      statusMessage = "Calculating file hash...";
      isCalculatingHash = true;

      fileAudioHash = await calculateAudioHash(mp3File);

      isCalculatingHash = false;
      statusMessage = "";

      if (isCatalogLoading) {
        duplicateWarning = "⏳ The catalog is still loading. Duplicate check skipped.";
      } else if (catalog.tracks && catalog.tracks.length > 0) {
        const matchedByFilename = catalog.tracks.find(track => track.filename === mp3File.name);

        let matchedByHash = null;
        if (!matchedByFilename && fileAudioHash !== "error") {
          matchedByHash = catalog.tracks.find(track => track['audio-hash'] === fileAudioHash);
        }

        if (matchedByFilename) {
          duplicateWarning = `⚠️ Warning: A file named "${mp3File.name}" already exists in the catalog!`;
        } else if (matchedByHash) {
          duplicateWarning = `⚠️ Warning: The audio content of this file is identical to an existing track: "${matchedByHash.filename}"!`;
        }
      }
    } catch (error) {
      console.error("❌ ERROR during file processing:", error);
      statusMessage = "";
      duplicateWarning = "⚠️ Could not calculate audio hash. Duplicate check skipped.";
      fileAudioHash = "error";
    } finally {
      isCalculatingHash = false;

      // Preserve any edits already typed if the admin just attached a partner
      // .stt.json to an MP3 they had already loaded.
      if (metadata.filename !== mp3File.name) {
        metadata = generateBlankMetadata(mp3File.name, fileAudioHash || "unknown");
      }

      // Rebuild local preview blob URL cleanly (single revoke/create).
      clearLocalPreview();
      previewUrl = URL.createObjectURL(mp3File);
      previewTrack = {
        filename: `preview-${mp3File.name}`,
        title: metadata.title || mp3File.name,
        speaker: metadata.artist || 'Local preview',
        localBlob: previewUrl
      };
    }
  }
 
  async function calculateAudioHash(file) {
    return new Promise((resolve, reject) => {
      const reader = new FileReader();
      reader.onload = function(e) {
        const buffer = e.target.result;
        const view = new Uint8Array(buffer);
        
        let startOffset = 0;
        let endOffset = buffer.byteLength;

        // 1. Skip ID3v2 header (Front)
        if (String.fromCharCode(view[0], view[1], view[2]) === 'ID3') {
          // Calculate synchsafe integer size
          const size = (view[6] << 21) | (view[7] << 14) | (view[8] << 7) | view[9];
          startOffset = size + 10;
        }

        // 2. Skip ID3v1 tag (Back - 128 bytes)
        if (buffer.byteLength > 128) {
          const tagStart = buffer.byteLength - 128;
          if (String.fromCharCode(view[tagStart], view[tagStart+1], view[tagStart+2]) === 'TAG') {
            endOffset = buffer.byteLength - 128;
          }
        }

        // 3. Extract only the audio slice
        const audioBuffer = buffer.slice(startOffset, endOffset);

        // 4. Hash the audio slice using SparkMD5
        const spark = new SparkMD5.ArrayBuffer();
        spark.append(audioBuffer);        
        resolve(spark.end());
      };
      reader.onerror = reject;
      reader.readAsArrayBuffer(file);
    });
  }
  
    // Uploads a new MP3 + metadata via XHR so the progress bar tracks large bodies.
  // Returns { ok, status, unauthorized, body, error }.
  function uploadMP3WithProgress(file, metadataPayload) {
    return new Promise((resolve) => {
      const formData = new FormData();
      formData.append("audioFile", file);
      formData.append("metadata", JSON.stringify({
        filename: metadataPayload.filename,
        metadata: metadataPayload
      }));

      const xhr = new XMLHttpRequest();

      xhr.upload.addEventListener("progress", (e) => {
        if (e.lengthComputable) {
          uploadProgress = Math.round((e.loaded / e.total) * 100);
        }
      });

      xhr.onload = () => {
        if (xhr.status === 200) {
          let body = {};
          try { body = JSON.parse(xhr.responseText); } catch {}
          resolve({ ok: true, status: 200, body });
        } else if (xhr.status === 401) {
          resolve({ ok: false, status: 401, unauthorized: true });
        } else {
          resolve({ ok: false, status: xhr.status, error: xhr.responseText || `server returned ${xhr.status}` });
        }
      };

      xhr.onerror = () => {
        resolve({ ok: false, status: 0, error: "Network error during MP3 upload." });
      };

      // open() first, then set headers — setRequestHeader throws before open().
      xhr.open("POST", `${import.meta.env.PUBLIC_API_BASE_URL}/api/upload-track`);
      for (const [key, value] of Object.entries(authClient.authHeader())) {
        xhr.setRequestHeader(key, value);
      }
      xhr.send(formData);
    });
  }

  // Uploads a canonical .stt.json pack for an existing MP3 via /api/upload-stt.
  // Server owns validation, slim projection, R2 PUTs, metadata & catalog/abstracts updates.
  async function uploadSTTToServer(targetFilename, sttFile) {
    const formData = new FormData();
    formData.append("filename", targetFilename);
    formData.append("sttFile", sttFile);

    const response = await authClient.fetch(`${import.meta.env.PUBLIC_API_BASE_URL}/api/upload-stt`, {
      method: "POST",
      body: formData
    });

    if (response.status === 401) {
      return { ok: false, status: 401, unauthorized: true };
    }
    if (!response.ok) {
      const text = await response.text().catch(() => '');
      return { ok: false, status: response.status, error: text || `server returned ${response.status}` };
    }

    const data = await response.json();
    return { ok: true, status: 200, body: data };
  }

  // Refreshes the in-memory catalog after any write so consecutive uploads
  // in the same session see the newly uploaded track/companion immediately.
  async function refreshLocalCatalog() {
    // Re-fetch the published catalogue AND abstract index, then dispatch
    // 'catalog-updated'. The dispatch is the part that matters beyond this
    // component: Player.svelte subscribes and re-syncs companion hashes onto
    // queued and playing tracks, so transcript badges appear without a reload.
    //
    // The previous clearCatalogMemoryCache() + getCatalog() pair refreshed
    // this component's local copy but dispatched nothing, leaving every other
    // subscriber holding the pre-upload hashes until the next page load.
    await refreshCatalog();

    // Re-read for this component's own duplicate checks and metadata template.
    // refreshCatalog() has just repopulated the memory cache, so this is a
    // memory hit, not a second network round trip.
    try {
      const tracksArray = await getCatalog();
      catalog = { tracks: tracksArray };
    } catch (err) {
      console.warn("Could not refresh catalog after upload:", err);
    }
  }

  // Handle Submit & Upload for all active modes: 'mp3-only', 'stt-only', 'pair'
  async function handleUpload() {
    if (isUploading || isCatalogLoading || duplicateWarning || pairingError) return;
    if (uploadMode === 'none' || uploadMode === 'stt-needs-mp3') return;

    isUploading = true;
    uploadProgress = 0;
    sttWarnings = [];

    try {
      // ── MODE 1: STT only (MP3 already in catalog) ──────────────────
      if (uploadMode === 'stt-only') {
        statusMessage = `Uploading transcript for "${sttTargetFilename}"...`;
        const sttRes = await uploadSTTToServer(sttTargetFilename, selectedSTTFile);

        if (sttRes.unauthorized) {
          authClient.clearToken();
          statusMessage = "🔒 Session expired — sign in again, then press Upload.";
          return;
        }
        if (!sttRes.ok) {
          statusMessage = `❌ Transcript upload failed (${sttRes.status}): ${sttRes.error}`;
          return;
        }

        const data = sttRes.body || {};
        sttWarnings = Array.isArray(data.warnings) ? data.warnings : [];
        if (data.status === 'partial') {
          statusMessage = `⚠️ Partial transcript upload: ${data.detail || 'refresh and retry to complete.'}`;
        } else {
          statusMessage = `✅ Transcript uploaded (${data.blocks} blocks)! Catalog and abstracts updated.`;
        }
        await refreshLocalCatalog();
        return;
      }

      // ── MODE 2 & 3: MP3 only, or MP3 + STT pair ────────────────────
      statusMessage = "Uploading MP3 to R2...";
      const metadataPayload = { ...metadata };
      const mp3Res = await uploadMP3WithProgress(selectedFile, metadataPayload);

      if (mp3Res.unauthorized) {
        authClient.clearToken();
        statusMessage = "🔒 Session expired — sign in again. Your metadata is still filled in; re-login then press Upload.";
        return;
      }
      if (!mp3Res.ok) {
        statusMessage = `❌ MP3 upload failed (${mp3Res.status}): ${mp3Res.error}`;
        return;
      }

      const mp3PartialNote = mp3Res.body?.status === 'partial'
        ? ` (Note: ${mp3Res.body.detail})`
        : '';

      // If no companion pack was attached, we are done.
      if (uploadMode === 'mp3-only' || !selectedSTTFile) {
        statusMessage = `✅ Upload complete! Catalog updated.${mp3PartialNote}`;
        await refreshLocalCatalog();
        return;
      }

      // Pair mode: MP3 succeeded; now publish the companion pack.
      statusMessage = "MP3 uploaded — now uploading transcript...";
      const sttRes = await uploadSTTToServer(metadata.filename, selectedSTTFile);
      await refreshLocalCatalog();

      if (sttRes.unauthorized) {
        authClient.clearToken();
        // MP3 is already in R2; switch to stt-only so re-pressing Upload
        // retries ONLY the transcript without re-uploading the MP3.
        uploadMode = 'stt-only';
        selectedFile = null;
        metadata = {};
        statusMessage = "⚠️ MP3 uploaded, but session expired before transcript upload — sign in again and press Upload to finish the transcript.";
        return;
      }
      if (!sttRes.ok) {
        // Honest partial outcome (Principle P4): MP3 is live, STT failed.
        // Switch to stt-only so the admin can fix/re-pick .stt.json and retry.
        uploadMode = 'stt-only';
        selectedFile = null;
        metadata = {};
        statusMessage = `⚠️ MP3 uploaded${mp3PartialNote}, but transcript failed (${sttRes.status}): ${sttRes.error}`;
        return;
      }

      const data = sttRes.body || {};
      sttWarnings = Array.isArray(data.warnings) ? data.warnings : [];
      if (data.status === 'partial') {
        statusMessage = `⚠️ MP3 uploaded${mp3PartialNote}; transcript partial: ${data.detail}`;
      } else {
        statusMessage = `✅ Pair upload complete! MP3 and transcript (${data.blocks} blocks) published.${mp3PartialNote}`;
      }
    } catch (err) {
      console.error("Upload error:", err);
      statusMessage = `❌ Upload error: ${err instanceof Error ? err.message : 'Network error'}`;
    } finally {
      isUploading = false;
    }
  }

</script>

<div class="bg-slate-800 p-6 rounded-lg border border-slate-700 shadow-xl">
  <h3 class="text-xl font-bold text-cyan-400 mb-2">Upload Track / Transcript</h3>
  <p class="text-xs text-slate-400 mb-4">
    Select an <span class="font-mono text-slate-300">.mp3</span>, a matching
    <span class="font-mono text-slate-300">.stt.json</span> transcript pack, or both together.
  </p>

  <!-- 1. Multi-File Input (.mp3 and/or .stt.json) -->
  <!-- Note: accept uses ".json" alongside ".mp3" because Windows Explorer
       matches only the final extension; parseUploadFile enforces ".stt.json". -->
  <div class="mb-4">
    <input
      type="file"
      multiple
      accept=".mp3,.json,audio/mpeg,application/json"
      onchange={handleFileChange}
      disabled={isCatalogLoading || isUploading}
      bind:this={fileInput}
      class="block w-full text-sm text-slate-400 file:mr-4 file:py-2 file:px-4 file:rounded file:border-0 file:text-sm file:font-semibold file:bg-cyan-500 file:text-slate-900 hover:file:bg-cyan-400 cursor-pointer"
    />
  </div>

  <!-- Hidden secondary picker triggered by the partner-prompt buttons below -->
  <input
    type="file"
    accept={uploadMode === 'stt-needs-mp3' ? '.mp3,audio/mpeg' : '.json,application/json'}
    onchange={handlePartnerFileChange}
    bind:this={partnerFileInput}
    class="hidden"
  />

  <!-- Selected files summary strip -->
  {#if selectedFile || selectedSTTFile}
    <div class="mb-4 p-3 bg-slate-900/60 border border-slate-700 rounded text-xs space-y-1">
      <div class="flex items-center justify-between gap-2">
        <span class="text-slate-400">MP3:</span>
        <span class="font-mono text-slate-200 truncate flex-1 text-right">
          {selectedFile ? selectedFile.name : (uploadMode === 'stt-only' ? `${sttTargetFilename} (already in catalog)` : '(not selected)')}
        </span>
      </div>
      <div class="flex items-center justify-between gap-2">
        <span class="text-slate-400">Transcript:</span>
        <span class="font-mono text-slate-200 truncate flex-1 text-right">
          {selectedSTTFile ? selectedSTTFile.name : '(none attached)'}
        </span>
      </div>

      <!-- Partner prompts: let the admin attach the missing half without starting over -->
      {#if uploadMode === 'stt-needs-mp3'}
        <div class="pt-2">
          <button
            type="button"
            onclick={() => partnerFileInput?.click()}
            disabled={isUploading}
            class="bg-cyan-500 hover:bg-cyan-400 text-slate-900 font-bold py-1.5 px-3 rounded text-xs transition-colors"
          >
            + Select "{sttTargetFilename}" to upload as a pair
          </button>
        </div>
      {:else if selectedFile && !selectedSTTFile}
        <div class="pt-2">
          <button
            type="button"
            onclick={() => partnerFileInput?.click()}
            disabled={isUploading}
            class="bg-slate-700 hover:bg-slate-600 text-cyan-300 font-semibold py-1.5 px-3 rounded text-xs transition-colors"
          >
            + Attach matching .stt.json {duplicateWarning ? '(upload transcript only)' : '(optional)'}
          </button>
        </div>
      {/if}
    </div>
  {/if}

  <!-- Preview Button (when a local MP3 is selected) -->
  {#if previewTrack}
    <div class="mb-4">
      <button
        onclick={() => window.dispatchEvent(new CustomEvent('play-track', { detail: previewTrack }))}
        class="bg-emerald-500 hover:bg-emerald-400 px-4 py-2 rounded text-slate-900 font-bold text-sm transition-colors">
        ▶ Preview Audio Locally
      </button>
    </div>
  {/if}

  {#if isCalculatingHash}
    <p class="text-yellow-400 text-sm mb-4">{statusMessage}</p>
  {/if}

  {#if pairingNotice}
    <div class="bg-cyan-950/60 border border-cyan-600/60 text-cyan-200 p-3 rounded mb-4 text-sm">
      {pairingNotice}
    </div>
  {/if}

  {#if pairingError}
    <div class="bg-red-900/50 border border-red-500 text-red-300 p-3 rounded mb-4 text-sm">
      {pairingError}
    </div>
  {/if}

  {#if duplicateWarning}
    <div class="bg-red-900/50 border border-red-500 text-red-300 p-3 rounded mb-4 text-sm">
      {duplicateWarning}
    </div>
  {/if}

  <!-- 3. Dynamic Metadata Form (shown only when uploading a NEW MP3) -->
  <!-- Companion fields are hidden alongside id/hash; filename and audio-hash are readonly. -->
  {#if metadata.filename && (uploadMode === 'mp3-only' || uploadMode === 'pair')}
    <div class="mb-6">
      <MetadataForm
        bind:metadata
        hiddenFields={['id', 'hash', ...COMPANION_FIELDS]}
        readonlyFields={['filename', 'audio-hash']}
      />
    </div>
  {/if}

  <!-- 4. Upload & Cancel Buttons & Progress -->
  {#if uploadMode !== 'none' || pairingError}
    <div class="flex gap-4">
      <button
        onclick={handleCancelUpload}
        disabled={isUploading}
        class="flex-1 bg-slate-700 hover:bg-slate-600 text-slate-200 font-bold py-2 px-4 rounded transition-colors">
        Cancel
      </button>

      <button
        onclick={handleUpload}
        disabled={isUploading || isCatalogLoading || !!duplicateWarning || !!pairingError || uploadMode === 'stt-needs-mp3' || uploadMode === 'none'}
        class="flex-1 bg-cyan-500 hover:bg-cyan-400 disabled:opacity-50 text-slate-900 font-bold py-2 px-4 rounded transition-colors">
        {#if isUploading}
          {uploadMode === 'stt-only' ? 'Uploading transcript...' : `Uploading... ${uploadProgress}%`}
        {:else if uploadMode === 'pair'}
          🚀 Upload Track + Transcript
        {:else if uploadMode === 'stt-only'}
          📄 Upload Transcript Only
        {:else}
          🚀 Upload Track
        {/if}
      </button>
    </div>

    {#if isUploading && uploadMode !== 'stt-only'}
      <div class="w-full bg-slate-700 rounded-full h-2.5 mt-4">
        <div class="bg-cyan-500 h-2.5 rounded-full transition-all duration-200" style="width: {uploadProgress}%"></div>
      </div>
    {/if}

    {#if statusMessage && !isCalculatingHash}
      <p class="mt-4 text-center text-sm font-medium text-cyan-400">{statusMessage}</p>
    {/if}

    {#if sttWarnings.length > 0}
      <div class="mt-3 bg-yellow-950/60 border border-yellow-600/60 text-yellow-200 p-3 rounded text-xs space-y-1">
        <p class="font-bold">⚠️ Quality warnings (published anyway):</p>
        {#each sttWarnings as warn}
          <p>• {warn}</p>
        {/each}
      </div>
    {/if}
  {/if}
</div>
