# L'Abri Publisher — STT Companion Text Integration
## Architecture and Design Document

**Project:** `github.com/mikebarb/labriideas-publisher` (publication and display)
**Companion project:** `github.com/mikebarb/stt` (transcription and pack production)
**Document version:** 1.0
**Status:** Design complete — implementation not yet started
**Date:** 2026-12-07
**Audience:** Maintainers of the publisher repository and the STT project

---

## 1. Purpose

This document defines the integration of speech-to-text (STT) material into the
L'Abri publisher application: how transcription packs are published, how they
are distributed, how abstracts are made searchable, and how transcripts are
displayed to listeners.

The work extends an existing publisher architecture rather than replacing it.
Every new capability is expressed through the publisher's established
principles: R2 as the source of truth, derivable artefacts, exact filename
identity, direct R2 access for bulk work, honest partial-success reporting,
and refactoring rather than rewriting.

The document supersedes the interim discussions in this design thread. It is
the authoritative design record for this feature.

---

## 2. Background

### 2.1 The two systems

The STT project produces one canonical JSON pack per recording:

```text
<stem>.stt.json      schema: "stt-pack/1"
```

The pack is the complete record of a transcription. It contains the transcript
prose, the segment list, token probabilities, statistics, an audit report,
corrections provenance, run/model provenance, and a generated abstract with its
review state.

The publisher manages the public media library: MP3 objects in Cloudflare R2,
sparse custom metadata attached to those objects, a compressed catalogue
derived from that metadata, administrative browser tooling, and bulk
ingestion/deletion CLI tools.

### 2.2 Constraints inherited from both systems

| Constraint | Consequence for this design |
|---|---|
| Render free-tier bandwidth previously oversubscribed (35.51 GB historical GET+PUT path) | Canonical packs are not proxied through Render for bulk work. The browser fetches slim files directly from R2 by signed URL. |
| R2 is a flat bucket; the key is the identity | Companion keys are derived from the MP3 filename stem, byte-for-byte. |
| The catalogue is dense; R2 metadata is sparse | Companion fields are absent from R2 metadata when no STT exists, and `""` in the catalogue. |
| The catalogue is fully regenerable from R2 metadata | The crawler remains the single reconstruction authority. |
| The server is the only catalogue writer | All catalogue and abstract-index mutations go through the server's store layer. |
| Partial success is a first-class outcome | Companion publication reports `success` / `partial` / failure honestly. |
| Filenames compare byte-for-byte; case is never guessed | Stem matching, local discovery, and key derivation are exact-case operations. |
| R2 metadata encoding is RFC 2047-sensitive | All metadata values pass through `pkg/metadata.Decode` on read and are written raw in Unicode space. |
| Unicode policy is NFC everywhere | Comparison and normalisation use `pkg/textnorm`; stored keys are never rewritten. |

---

## 3. Objectives

### 3.1 Phase 1 — publication and administration

1. Accept a canonical `.stt.json` pack, either individually through the
   browser or in bulk through the CLI.
2. Validate the pack against the `stt-pack/1` contract.
3. Generate a derived slim working file optimised for browser display.
4. Publish the canonical pack and the slim file to R2.
5. Record companion state on the MP3's R2 metadata.
6. Publish companion state in the catalogue.
7. Maintain a consolidated abstract index as a separate, parallel artefact.
8. Delete companion material with the lecture, and support companion-only
   removal.
9. Self-heal companion and abstract state during catalogue regeneration.

### 3.2 Phase 2 — listener experience

1. Display an abstract in search-result cards, collapsed by default and
   expandable per item.
2. Allow searching across abstracts, with an explicit include/exclude control.
3. Open a full-page transcript view from a search result.
4. Render the transcript with time markers at approximately one-minute
   intervals.
5. Allow a time marker to seek the persistent audio player to that point.
6. Show the abstract at the top of the transcript page.
7. Make `"transcribed"` and `"abstract"` available as search keywords.

---

## 4. Authority model

Authority is distributed by concern. No single artefact is authoritative for
everything.

| Artefact | Authoritative for | Regenerable? |
|---|---|---|
| `<stem>.mp3` | The recorded lecture | No |
| MP3 custom metadata | Administrator-supplied descriptive metadata | No, except deliberate edits |
| `<stem>.stt.json` | Transcript, segments, abstract, review state, STT provenance | No — canonical pack |
| `<stem>.slim.json.gz` | Nothing — browser working projection | Yes, from the canonical pack |
| `catalog.json.gz` | Published catalogue index and discovery state | Yes, from R2 MP3 metadata |
| `abstracts.json.gz` | Published consolidated abstract index | Yes, from verified companion material |
| Local/in-house archive | Version history of canonical packs | Archive of record |

The catalogue and the abstract index are **parallel derived indexes**. Neither
is authoritative over the other. The catalogue answers *"which lectures exist
and what is their published state?"* The abstract index answers *"what is the
published abstract for each lecture?"* Their correctness is derived from R2
metadata and verified companion objects.

The local/in-house archive remains the archive of record for canonical packs,
so a destructive model upgrade in R2 is reversible without re-transcription.

---

## 5. Object contracts

### 5.1 R2 keys

```text
<stem>.mp3              audio/mpeg
<stem>.stt.json         application/json          canonical pack
<stem>.slim.json.gz     application/gzip           derived browser working file
catalog.json.gz         application/gzip           catalogue index
abstracts.json.gz       application/gzip           consolidated abstract index
```

`<stem>` is the exact MP3 filename with the `.mp3` suffix removed. Matching
is byte-for-byte and case-sensitive. No model tag appears in any key.

The slim file is gzip-compressed because it is the only companion object the
browser downloads repeatedly. It mirrors the existing `catalog.json.gz`
convention exactly: compressed bytes in R2, served as `application/octet-stream`
by the server, decompressed in the browser with `DecompressionStream('gzip')`.

### 5.2 Canonical pack — `stt-pack/1`

Observed real shape (abridged):

```json
{
  "schema": "stt-pack/1",
  "created_utc": "2026-11-27T16:53:49Z",
  "updated_utc": "20261201141809",
  "tool": { "name": "github.com/mikebarb/stt", "version": "0.2.0" },
  "source": {
    "file": "A World Full of Beauty_ Standing Still & Learning to be Astonished - Larry Snyder___62.mp3",
    "audio_hash": "b9fcbf6a1339b3800547357594871265",
    "size_bytes": 20012954,
    "duration_seconds": 5002.606
  },
  "model": { "name": "small.en-q5_1", "file": "...", "size_bytes": 190098681, "sha256": "..." },
  "run": { "started_utc": "...", "threads": 6, "sampling": "beam_search", "language": "en" },
  "corrections": { "file": "dist\\corrections.txt", "sha256": "...", "total": 0 },
  "statistics": { "words": 11882, "segments": 847, "mean_token_confidence": 0.93, "loop_density": 0.002 },
  "audit": { "threshold": 0.2, "flagged_count": 46, "flagged": [] },
  "transcript": {
    "text": "...",
    "text_sha256": "eabad5fe397c76152ef01c4fd78cc1d532b1f3fb6bf5dd48470428872e9e79e0",
    "segment_count": 847,
    "segments": [ { "i": 0, "start": 0, "end": 9, "text": "...", "tokens": [] } ]
  },
  "summary": {
    "abstract": "...",
    "model": "qwen2.5-3b-instruct",
    "prompt_version": "abstract-v9@3500",
    "generated_utc": "2026-12-01T14:18:09Z",
    "source_text_sha256": "eabad5fe397c76152ef01c4fd78cc1d532b1f3fb6bf5dd48470428872e9e79e0",
    "reviewed": false
  }
}
```

Contract facts confirmed from the real pack:

- Segment index key is `i`; segment times are `start`/`end` in **seconds**.
- Token entries use `t`, `p`, `t0`, `t1`.
- `source.audio_hash` is a 32-character hex MD5 of the audio frames, matching
  `pkg/media.CalculateAudioHash`.
- `loop` is **optional** — absent when not flagged.
- `summary.reviewed` is a boolean; `false` means not human-reviewed.
- `summary.source_text_sha256` equals `transcript.text_sha256` when the
  abstract was generated from the current transcript.

### 5.3 Slim working file — `stt-slim/1`

The slim file is generated by the publisher from the canonical pack. It is
never hand-maintained and is regenerated whenever the canonical pack is
replaced.

```json
{
  "schema": "stt-slim/1",
  "source_file": "<stem>.mp3",
  "stt_sha256": "<sha256 of canonical pack bytes>",
  "abstract": "...",
  "abstract_sha256": "<sha256 of abstract text>",
  "reviewed": false,
  "duration_seconds": 5002.606,
  "blocks": [
    { "t": 0.0,    "text": "This audio file comes from..." },
    { "t": 61.4,   "text": "I've tried to get them to..." },
    { "t": 120.8,  "text": "And I came out feeling quite disturbed..." }
  ]
}
```

Design notes:

- The prose is stored **once**, as minute blocks, mirroring the structure of
  the STT suite's `<stem>.markers.txt` output rather than duplicating
  `transcript.text` and `transcript.segments`.
- `t` is the **actual start time of the first segment in the minute bucket**,
  not `minute * 60`, so a seek lands on a spoken word boundary.
- Timestamps are numeric seconds so the browser can format them for the
  viewport and use them directly for seeking.
- Tokens, audit records, model paths, run configuration, and corrections
  ledgers are excluded. They remain available in the canonical pack.
- Expected size for an 85-minute lecture: roughly 20–35 KB gzipped.
- The slim file carries no R2 custom metadata.

### 5.4 Consolidated abstract index — `abstracts.json.gz`

```json
{
  "release": "r2-abstracts-2026-12-07-12-00-00",
  "count": 12,
  "abstracts": [
    { "filename": "<stem>.mp3", "abstract": "...", "abstract-hash": "<sha256>" }
  ]
}
```

- Keyed by exact MP3 filename so the browser join requires no stem stripping.
- Deterministically ordered by filename.
- Built and written by the Go server; cached in server RAM; cached in the
  browser; stored compressed in R2.
- Never independently editable.

---

## 6. Catalogue schema extension — three tiers

The publisher's schema authority gains a third classification.

```go
// pkg/schema/schema.go
var CatalogSchemaCompanion = []string{
    "stt-hash",
    "slim-hash",
    "abstract-hash",
    "stt-reviewed",
}
```

| Tier | Fields | Editable by CSV | Editable in browser editor | Mutable by |
|---|---|---|---|---|
| Writable | `title`, `artist`, `speaker`, `category`, `genre`, `keywords`, `year`, `topten` | Yes | Yes | Administrator |
| Derived | `filename`, `hash`, `audio-hash` | No | Read-only | System at creation |
| Companion | `stt-hash`, `slim-hash`, `abstract-hash`, `stt-reviewed` | No | Read-only | STT upload/delete only |

Consequences:

- `IsDerived` continues to mean *machine-managed and never authored*.
- A new `IsCompanion` identifies machine-managed but replaceable fields.
- `Checksum()` prefixes companion fields with `"c:"`, alongside `"w:"` and
  `"d:"`, so reclassification is detected as drift.
- `/api/schema/catalog` returns `fields`, `writable`, `derived`, `companion`,
  and `checksum`.
- `pkg/catalog` store guards reject companion fields on the ordinary metadata
  write path, exactly as they reject derived fields. A dedicated companion
  write method bypasses that guard by explicit design.
- The crawler requires no structural change: it loops over `CatalogSchema`
  and reads every non-special field from the MP3's custom metadata.

### 6.1 Companion field semantics

| Field | Value | Purpose |
|---|---|---|
| `stt-hash` | SHA-256 hex of canonical pack bytes | Identifies the authoritative pack. Enables zero-request bulk diffing. |
| `slim-hash` | SHA-256 hex of uncompressed slim bytes | Browser cache key; transcript availability indicator. |
| `abstract-hash` | SHA-256 hex of the exact abstract text | Abstract availability indicator; consistency check against the abstract index. Empty when no abstract exists. |
| `stt-reviewed` | `"true"` / `"false"` / `""` | `"false"` means the abstract has not had human review. `""` means no STT exists at all. |

Hashes are computed over **uncompressed canonical UTF-8 bytes**, so they are
independent of gzip headers and compression levels.

### 6.2 Storage budget

Four companion fields add approximately 260 bytes to the MP3's R2 metadata.
With typical descriptive metadata of 150–250 bytes, total usage remains
comfortably within R2's 2 KB custom-metadata limit. All values are ASCII, so
there is no RFC 2047 expansion. The write path must still check the budget and
fail loudly rather than truncate.

---

## 7. Hashes and the consistency chain

```text
canonical pack
    │  stt-hash
    ▼
slim file (embeds stt_sha256)
    │  slim-hash
    ▼
MP3 R2 metadata ──── catalogue companion fields
    │  abstract-hash
    ▼
abstract index entry (embeds abstract-hash)
```

Every link is verifiable:

1. The slim file's embedded `stt_sha256` proves which pack produced it.
2. The catalogue's `slim-hash` proves which slim bytes the browser should hold.
3. The abstract index entry's `abstract-hash` must equal the catalogue's
   `abstract-hash` before the browser attaches an abstract to a track.
4. The catalogue's `stt-reviewed` is a published copy of the canonical pack's
   `summary.reviewed`.

### 7.1 Abstract staleness

The pack is immutable once published; it is replaced, never edited. Therefore
the abstract hash is fixed at publication and recorded simultaneously into the
MP3 metadata, the catalogue, and the abstract index.

There are two distinct staleness concepts and they are not conflated:

- **Index staleness** — the browser's cached abstract index differs from the
  published version. Resolved by ETag revalidation and the abstract-hash
  comparison. Self-correcting within a refresh or a minute or so.
- **Semantic staleness** — the abstract was generated from an earlier
  transcript (`summary.source_text_sha256 != transcript.text_sha256`). This is
  detected at upload time and surfaced as a warning. It is not stored as a
  catalogue flag.

---

## 8. Validation and quality gates

Applied identically in the browser path and the bulk path.

| Check | Severity | Rule |
|---|---|---|
| Valid JSON | Hard reject | Unparseable JSON rejected. |
| Schema version | Hard reject | `schema != "stt-pack/1"` rejected. |
| Transcript body | Hard reject | Empty or whitespace-only `transcript.text`, or zero segments. |
| Matching MP3 | Hard reject | The target MP3 must exist in R2, or be part of the same upload operation. |
| Source stem | Hard reject | The stem of `source.file` must equal the target MP3 stem, byte-for-byte. |
| Audio hash | Hard reject | When both the MP3's `audio-hash` and the pack's `source.audio_hash` are present and differ, the pack is rejected. |
| Loop flag | Warn | `loop.flagged == true` is reported; publication proceeds. |
| Stale abstract | Warn | `summary.source_text_sha256 != transcript.text_sha256` is reported; publication proceeds. |

The audio-hash rejection is deliberate: it is the strongest available signal
that a pack has been paired with the wrong lecture, and a false positive is
preferable to silently publishing one lecture's transcript against another.

---

## 9. Publication flows

### 9.1 Individual browser upload

The browser posts the canonical pack to the server, mirroring the existing MP3
upload path. The server performs validation, projection, and R2 writes.

```text
Browser                     Go server                       R2
   │                             │                            │
   │ POST /api/upload-stt        │                            │
   │ (multipart .stt.json)       │                            │
   ├────────────────────────────►│ validate pack              │
   │                             │ project slim (pkg/stt)     │
   │                             │ PUT <stem>.stt.json ──────►│
   │                             │ PUT <stem>.slim.json.gz ──►│
   │                             │ copy-over-self MP3 metadata│
   │                             │ patch catalogue            │
   │                             │ patch abstract index       │
   │◄────────────────────────────┤ success / partial + warns │
```

The pack body passes through Render only for this rare individual action.
The browser never downloads the canonical pack.

The existing browser upload pattern is preserved: `UploadManager.svelte`
already posts multipart audio to `/api/upload-track` through the
`authClient`-authenticated transport, with a 401 handler that clears the
session and preserves the operator's form state.

### 9.2 UploadManager file-selection model

A multi-file picker accepts `.mp3` and `.stt.json`. The browser sandbox cannot
list sibling files, so the operator selects explicitly; the picker then
resolves the pairing by stem.

| Selection | MP3 in catalogue | Action |
|---|---|---|
| MP3 + STT | No | Upload both as a pair (MP3 first, then STT). |
| MP3 + STT | Yes | Report MP3 already present; upload STT only. |
| STT only | Yes | Upload STT only. |
| STT only | No | Block with a partner prompt: select `<stem>.mp3` to upload as a pair. |
| MP3 only | No | Existing MP3 upload behaviour, with an optional "attach transcript" prompt. |
| MP3 only | Yes | Existing duplicate warning. |

### 9.3 Bulk upload

The existing pipeline is extended, not rewritten:

```text
csvio.Parse → diff.DiffBatch → pre-flight → plan → confirm → apply → one catalogue write
```

Pre-flight gains a companion discovery stage:

1. Build an exact-case index of `.mp3` and `.stt.json` files in the source
   directory, using `os.ReadDir` and string comparison — never `os.Stat` for
   identity, because NTFS would resolve a case mismatch and hide it.
2. For every workable CSV row, derive `<stem>.stt.json` and look it up in that
   index. The MP3 need not be present locally: a pack staged from another
   machine may accompany an MP3 already in R2.
3. If the local pack's SHA-256 equals the catalogue's `stt-hash`, classify as
   **companion skip** — no R2 call, no JSON parse.
4. Otherwise validate, project the slim file in memory, and record the
   companion actions in the plan alongside the metadata actions.
5. A pack with no matching MP3 in the current plan or in R2 is **excluded and
   reported**, never uploaded as an orphan.

Apply order:

- New MP3 plus pack: upload the pack and slim file, then upload the MP3 with
  its writable metadata, `audio-hash`, and companion metadata in a **single
  PUT**.
- Existing MP3 plus pack: upload the pack and slim file, then one
  copy-over-self metadata write carrying any CSV metadata edits and the
  companion fields together.

The run ends with **one** catalogue write and **one** abstract-index write.
Direct R2 access is retained, satisfying both the bandwidth and the timeout
requirement.

### 9.4 Replacement

Re-uploading a pack for an existing stem replaces the canonical pack,
regenerates and replaces the slim file, updates all four companion fields,
updates the abstract index entry, and updates the catalogue. It is an upload
operation, not a delete followed by a create.

---

## 10. Crawl and reconciliation

The catalogue crawl completes before any abstract work begins. The abstract
stage requires a valid catalogue to operate reliably, so the two are chained
rather than parallel.

```text
startCrawlWorker
  │
  ├─ CrawlCatalog (MP3 objects only) → catalog.json.gz → clear catalogue cache
  │
  └─ ReconcileAbstracts
       ├─ load abstracts.json.gz (or start empty)
       ├─ for each catalogue track:
       │    ├─ abstract-hash == ""              → ensure absent from index
       │    ├─ index entry hash == catalogue hash → keep (no R2 GET)
       │    └─ otherwise → GET slim file and verify
       │         ├─ hashes match                 → upsert abstract
       │         └─ slim missing or mismatched    → SELF-HEAL:
       │              GET canonical pack
       │              ├─ missing  → log clear error, omit from index
       │              └─ present  → rebuild slim, upload it,
       │                           converge MP3 metadata + catalogue,
       │                           upsert abstract
       ├─ remove index entries with no matching catalogue track
       └─ write abstracts.json.gz if changed
```

Self-healing exists because a pack can be replaced outside the publication
path, or a slim file can be lost or left stale. The canonical pack is the
recovery source; the slim file is always rebuildable from it.

A normal regeneration in which no abstracts changed performs **zero** slim
downloads.

### 10.1 Recovery and partial outcomes

| Failure point | State | Result |
|---|---|---|
| Pack upload fails | Nothing changed | Failure. |
| Slim upload fails | Pack present, old state published | Partial. Catalogue unchanged. |
| MP3 metadata write fails | Objects present, catalogue unchanged | Partial. Regeneration triggered. |
| Abstract index write fails | Objects and metadata present, index stale | Partial. Regeneration chain repairs. |
| Catalogue write fails | Objects, metadata, and index newer | Partial. Regeneration triggered. |

The catalogue remains the publication pointer for the browser. Superseded
objects are not removed until the catalogue no longer references them.

---

## 11. Deletion lifecycle

### 11.1 Delete the lecture

1. Delete `<stem>.mp3`.
2. Delete `<stem>.stt.json` if present.
3. Delete `<stem>.slim.json.gz` if present.
4. Remove the track from the catalogue.
5. Remove the track's abstract from the abstract index.
6. Report partial failure honestly if any secondary step fails.

Missing companion objects are not an error; deletion is idempotent. The
existing server-owned two-step contract (R2 first, catalogue second) and the
bulk-deleter's rebuild-and-verify sequence remain authoritative, so companion
deletion is inherited automatically by the CLI.

### 11.2 Delete STT material only

The transcript is optional, so removing it must not remove the lecture.

1. Delete `<stem>.stt.json` and `<stem>.slim.json.gz`.
2. Clear the four companion fields from the MP3's R2 metadata.
3. Remove the companion state from the catalogue.
4. Remove the abstract from the abstract index.
5. Leave the MP3 and its descriptive metadata untouched.

---

## 12. Browser distribution and convergence

### 12.1 Catalogue and abstract index remain separate in transport

```text
GET /api/catalog?version=<etag>     → compressed catalogue
GET /api/abstracts?version=<etag>   → compressed abstract index
GET /api/transcript?file=<name>     → signed R2 URL for the slim file
```

The server mirrors the existing catalogue pattern exactly: HEAD the R2 object,
return `304` when the client's ETag matches, otherwise serve the server's RAM
cache or fetch from R2, with the ETag exposed through CORS.

The abstract index has its own RAM cache instance and its own browser cache
entry, so an abstract update does not rewrite the larger catalogue cache.

### 12.2 Convergence in `catalogStore.ts`

`catalogStore.ts` gains a parallel abstract-index pipeline mirroring the
existing catalogue pipeline: separate local-storage entries
(`abstracts_data`, `abstracts_version`), separate ETag revalidation,
background revalidation on reconnect, and a separate in-memory cache.

On load, the store attaches an abstract to a catalogue track only when the
hashes agree:

```text
catalogue track["abstract-hash"] == abstract index entry["abstract-hash"]
```

A mismatch means the abstract is withheld rather than displayed against the
wrong lecture, and the stale copy is revalidated in the background.

### 12.3 System keywords are search-only, never written back

`"transcribed"` and `"abstract"` are **synthesised in the browser** from
`slim-hash` and `abstract-hash`. They are not written to R2 metadata, not
present in the catalogue's `keywords` value, and not included in CSV exports.

This avoids a specific failure mode: `keywords` is a human-authored writable
field, and `pkg/diff` treats a present column with a blank cell as a deletion
instruction. Storing reserved words in R2 `keywords` would cause the next
CSV import to delete them and would turn every unchanged row into an update,
breaking the skip-with-zero-HTTP guarantee.

Because the synthesised values must never reach the metadata editor's save
payload, they are exposed as a **derived, search-only property** rather than
being merged into `track.keywords`:

```text
searchKeywords(track) = sanitizeKeywords(track.keywords)
                       + ("transcribed" when slim-hash != "")
                       + ("abstract"    when abstract-hash != "")
```

`searchEngine.ts` uses `searchKeywords` for keyword matching and for the
narrowed-pool derivation, so Search3's keyword popover offers both system
keywords and the existing human-authored keywords.

### 12.4 Search integration

Search3 is the main engine. Its parameters are extended with an
`includeAbstracts` boolean, persisted in the URL and broadcast through the
existing `search3-updated` event.

- When enabled, the free-text query matches against the abstract as well as
  title, filename, speaker, category, and keywords.
- The constrained filters continue to use AND semantics between dimensions.
- The narrowed Speaker/Category/Keyword pools recompute correctly because
  they already derive from the filtered subset.
- The V1/V2 engine receives the same optional behaviour so all three search
  variants remain coherent.

The default is to include abstracts in matching; the control exists for users
who want strict metadata matching.

---

## 13. Transcript view and player seek

### 13.1 Route

The transcript opens as a route in the existing view rather than a modal, so
browser history and the Back button work naturally and the persistent player
survives navigation. The exact route path is confirmed during Phase 2.

### 13.2 Rendering

- The abstract appears at the top of the transcript page, with an
  "unreviewed" notice when `reviewed` is false.
- The transcript body renders one block per minute bucket.
- Each block shows a time label in the left margin. Labels are derived from
  `t` at render time so the browser can format for the viewport.
- The label format above one hour requires a decision (see Open Items); the
  preferred presentation is `hh:mm:ss` for lectures over an hour and `mm:ss`
  below, because a bare `hh:mm` label is ambiguous past sixty minutes.

### 13.3 Seek handoff

Tapping a time label writes the target seconds to a shared pending-seek store
and navigates to the player view, which applies the seek to the persistent
audio element. `playerStore.ts` already holds playback state and is the
natural home for this small addition.

### 13.4 Offline and caching

The slim file is cached in IndexedDB, keyed by filename and `slim-hash`, and
may be pre-fetched when a lecture enters the audio queue. This mirrors the
existing offline audio behaviour so a queued lecture's text remains available
offline.

---

## 14. Refactoring map

The implementation extends existing files. Nothing is rewritten from scratch.

| File | Change |
|---|---|
| `pkg/schema/schema.go` | Add `CatalogSchemaCompanion`, `IsCompanion`, `"c:"` checksum prefix, companion list in the schema response. |
| `pkg/stt/` (new package) | Pack parser, validator, minute-block projector, gzip helper, hash helpers. Self-contained; no cross-repository dependency. |
| `pkg/storage/client.go` | Add `PutObjectWithContentType` for `application/json` and `application/gzip` objects. |
| `pkg/storage/crawler.go` | No structural change required; confirm companion fields flow through the dynamic schema loop. |
| `pkg/catalog/catalog.go` | Add a companion-write path distinct from ordinary metadata patching; preserve the dense invariant and derived-field guards. |
| `pkg/abstracts/` (new package) | Mirror of `pkg/catalog` for `abstracts.json.gz`: load, save, upsert, remove, batch apply. |
| `publisher/main.go` | Warm the abstract cache; add `/api/abstracts`, `/api/transcript`, `/api/upload-stt`, `/api/delete-stt`; extend `deleteTrackHandler`; filter companion fields in `updateMetadataHandler`; chain `ReconcileAbstracts` after the catalogue crawl. |
| `cmd/bulk-upload/main.go` | Companion discovery in pre-flight, hash-based skip, pair-aware apply, one catalogue write plus one abstract-index write. |
| `cmd/bulk-delete/main.go` | Verify companion objects are gone; verify abstract-index entries are gone after the rebuild. |
| `site/src/lib/catalogStore.ts` | Abstract-index cache and convergence; search-only system keywords. |
| `site/src/lib/searchEngine.ts` | `includeAbstracts` parameter; abstract matching; system keywords in pools. |
| `site/src/components/SearchFilter3.svelte` | Abstract-search toggle. |
| `site/src/components/UploadManager.svelte` | Multi-file picker, partner prompts, STT upload path. |
| `site/src/components/MetadataEditor.svelte` | Read-only companion display; upload/replace/remove transcript controls. |
| `site/src/components/TrackCard.svelte` | Expandable abstract, transcript icon, unreviewed notice. |

### 14.1 Shared projector boundary

The STT project already provides Go tools for extracting components of a pack.
The publisher will **reproduce the required subset inside its own repository**
rather than import the other module.

Rationale: a single implementation avoids two interpretations of the pack
contract drifting apart, while keeping the publisher's build and Render
deployment free of cross-repository dependency and version-coupling risk. The
reproduced code is limited to the interchange contract: read `stt-pack/1`,
validate it, and project `stt-slim/1`.

---

## 15. Build order and gates

| Step | Work | Gate |
|---|---|---|
| 1 | `pkg/schema` three-tier extension | Checksum changes intentionally; schema endpoint returns companion tier. |
| 2 | `pkg/stt` pack reader, validator, projector | Unit tests against the real pack shape; minute buckets match the STT suite's marker output. |
| 3 | `pkg/storage` content-type helper | Correct content types for `.stt.json` and `.slim.json.gz`. |
| 4 | `pkg/catalog` companion writes, `pkg/abstracts` store | Dense invariant preserved; guards reject companion fields on the ordinary path. |
| 5 | Server endpoints and chained crawl | Abstract index converges; self-heal rebuilds a mismatched slim file. |
| 6 | `cmd/bulk-upload` companion flow | Dry run reports companion actions; skip path performs zero R2 calls. |
| 7 | `cmd/bulk-delete` companion verification | Objects and index entries confirmed gone. |
| 8 | Admin UI upload and editor | Pairing rules, warnings, read-only companion fields. |
| 9 | Phase 2: store convergence and search | Abstract search toggle behaves across all three search engines. |
| 10 | Phase 2: transcript view and seek | Full-page transcript, minute labels, player seek, offline cache. |

Phase 1 is implemented and verified end-to-end before Phase 2 begins.

---

## 16. Risk register

| # | Risk | Mitigation | Status |
|---|---|---|---|
| R1 | R2 metadata 2 KB budget exceeded | Measure before writing; four companion fields add ~260 bytes; fail loudly rather than truncate. | Open — measure |
| R2 | Canonical pack replaced in R2 while the browser holds an old cached copy | The browser uses the slim file, whose `slim-hash` is published through the catalogue ETag; the catalogue change drives revalidation. | Designed |
| R3 | Catalogue and abstract index diverge | Both are derived; the chained crawl reconciles both; hash comparison gates the browser merge. | Designed |
| R4 | Abstract index is ahead of the catalogue | The catalogue is the publication pointer; the browser requires matching hashes before attaching an abstract. | Designed |
| R5 | `catalog.Store.Save` has no compare-and-swap | One batched write per run; the crawl-chain rebuild remains the repair path. Existing open risk O7 applies equally to the abstract store. | Accepted |
| R6 | Render bandwidth consumed by companion operations | Bulk paths and browser downloads bypass Render. Only rare individual browser uploads move a pack body through Render. | Mitigated |
| R7 | Audio-hash false rejection | Hash comparison applies only when both values are present; an MD5 frame-hash agreement between the two systems is already verified. | Designed |
| R8 | Partial publication leaves mixed state | Explicit partial-success reporting at each step; regeneration reconciles. | Designed |
| R9 | CSV import deletes system keywords | System keywords are never stored in R2 `keywords`; they are synthesised in the browser. | Mitigated |
| R10 | Orphan companion objects after a failed deletion | The reconciliation stage detects them; deletion is idempotent; the bulk-deleter verifies absence. | Designed |
| R11 | Companion deletion breaks catalogue consistency | All deletions flow through the server-owned two-step contract and are followed by a rebuild. | Designed |
| R12 | Signed URL exposes more than intended | A dedicated transcript endpoint signs only slim files; the general download endpoint is restricted to `.mp3`; canonical packs are never signed. | Open — implement and verify |
| R13 | Gzip decode differences between server and browser | The browser helper already handles both raw JSON and gzip; the slim file uses the same path as the catalogue. | Mitigated |
| R14 | Browser local-storage pressure from the abstract index | Separate cache entry; measured against catalogue size; migrate to IndexedDB if the corpus grows materially. | Open — measure |
| R15 | Case or Unicode mismatch between local pack and R2 key | Exact-case directory index and `pkg/textnorm` NFC comparison; mismatches are reported, never guessed. | Mitigated |
| R16 | Loop-flagged transcript published with a plausible abstract | Hard warning at upload; surfaced to administrators. | Designed |
| R17 | Upload racing a crawl | The existing eventual-consistency contract applies; the next regeneration converges. | Accepted |
| R18 | Single-file browser selection cannot find a sibling pack | Multi-file picker with explicit partner prompts. | Designed |

---

## 17. Invariants

1. The MP3 remains the identity of the lecture.
2. The canonical pack is optional and authoritative for transcript material.
3. The slim file is derived, replaceable, and never independently edited.
4. A companion cannot be published without its MP3.
5. Companion keys are derived from the exact MP3 filename stem.
6. The catalogue and abstract index are both derived and fully reconstructible.
7. The catalogue is the publication pointer for the browser.
8. Every catalogue and abstract-index write goes through its store layer.
9. Every mutation is R2 first, catalogue second.
10. Every partial failure is reported as partial.
11. Filesystem identity is compared byte-for-byte; case is never normalised.
12. Companion fields are machine-managed and never editable by CSV or the
    metadata editor.
13. System keywords are derived at read time and never persisted.
14. Hashes are computed over uncompressed canonical UTF-8 bytes.
15. Errors surface; no path logs nothing and reports success.

---

## 18. Open items

These do not block Phase 1 but must be settled during implementation.

1. **Timestamp label format above one hour** — `hh:mm:ss` versus a minutes-only
   label. The numeric `t` value supports either.
2. **Browser cache location for the abstract index** — local storage versus
   IndexedDB, decided by measured size.
3. **Exact transcript route path** — confirmed during Phase 2 against the
   site's existing route structure.
4. **`rankedEngine.ts` and `dataUtils.js` review** — required before Phase 2
   search work and before any change to keyword handling.
5. **R2 metadata budget measurement** — confirm the actual remaining
   allowance on existing MP3 objects before the first companion write.
6. **Sibling search-engine consistency** — V1/V2 `filterTracks` and V3
   `filterTracksMulti` must agree on abstract-search behaviour.
7. **Archive of record confirmation** — the in-house archive path and backup
   routine for canonical packs should be documented alongside this feature.

---

## 19. Summary

The STT integration adds a companion stream to the publisher without
disturbing the existing audio stream. A canonical pack is uploaded once,
validated, projected into a compact browser working file, and published
alongside the MP3. Companion state is recorded on the MP3's own R2 metadata,
surfaced in the regenerated catalogue, and exposed as a separate consolidated
abstract index. The browser fetches the catalogue and the abstract index as
separate entities, combines them behind a hash check, searches across
abstracts, and opens a full-page transcript whose minute markers seek the
persistent audio player.

Every artefact except the MP3 and its descriptive metadata is derivable. Every
new artefact follows the publisher's existing storage, caching, failure, and
identity contracts. The result is a transcript capability that consumes
negligible Render bandwidth, keeps the canonical pack recoverable, and gives
the listener an abstract in search results and a navigable transcript beside
the audio they are already playing.

The design document is complete and includes the architecture, object contracts, three-tier schema, validation gates, publication and reconciliation flows, deletion lifecycle, browser convergence, search integration, a file-by-file refactoring map, build order, an 18-item risk register, 15 invariants, and seven open items.

Two points from the final review are worth highlighting because they would have caused subtle bugs if left implicit:

- System keywords are exposed as a derived search-only property, not merged into track.keywords. MetadataEditor.svelte derives its editable field whitelist from catalogue track keys and copies the track's values into its save payload — merging "transcribed"/"abstract" into keywords would have written those reserved words into R2 on the next metadata save, recreating exactly the CSV-diff churn the in-browser synthesis was chosen to avoid.
- The general /api/download endpoint currently signs any key, despite a comment claiming JSON files are skipped. A dedicated transcript endpoint restricted to slim files is specified, and tightening the general endpoint is recorded as risk R12 with implementation and verification required.