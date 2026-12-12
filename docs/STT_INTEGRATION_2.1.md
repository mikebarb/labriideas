# L'Abri Ideas Library — Speech-to-Text & Transcript Integration

## Final Technical Document

| | |
|---|---|
| **Document** | L'Abri STT / Transcript Integration — Final Technical Document |
| **Version** | 2.1 (final) |
| **Status** | Implemented, verified, and hardened — Phase 1, Phase 2 and Step 5g complete |
| **Supersedes** | v1.0 "L'Abri Publisher — STT Companion Text Integration" (design-only, 2026-12-07); v2.0 (final, 2026-12-10) |
| **Date** | 2026-12-10 |
| **Scope** | Go publisher backend, Cloudflare R2 storage, CLI tooling, Astro/Svelte admin UI, Astro/Svelte browser display and search, crawl orchestration |
| **Repositories** | `github.com/mikebarb/labriideas-publisher`, `github.com/mikebarb/labriideas`, `github.com/mikebarb/stt` |

---

## 0. Change Log

### 2.0 → 2.1

Documentation of Step 5g, which was deferred in v2.0 and has since been implemented and verified.

| Section | Change |
|---|---|
| §6 | Added `/api/start-crawl` and `/api/crawl-status`; documented the `already_running` response field |
| §7.6 | New — crawl single-flight coordination: the design, the collapse rule, and terminal-state ownership |
| §8.4 | `PollCrawlStatus` bounds and the single retrigger on job loss |
| §9.6 | New — three crawl-coordination defects found by the new tests |
| §12.6 | New — verification record for the single-flight work, including a genuine server-restart test |
| §14 | Added D21, D22 |
| §15 | R12 moved from Open to Mitigated |
| §16.5 | New — recovery procedure for an interrupted rebuild |
| §17 | Step 5g removed (closed) |
| §18 | Added lessons learned from the Step 5g tests |
| §6.3, §13.4 | Corrected the admin-token guidance: development tokens are environment-local and were never installed on staging or production |

---

## 1. Executive Summary

This project added a complete speech-to-text (STT) and transcript capability to the L'Abri Ideas Library, end to end, from the transcription tool's output through to the browser.

The central architectural decision is that **one complete container per recording is authoritative, and every other format is derived**. The canonical `<stem>.stt.json` pack produced by the STT tool is the single source of truth for a lecture's transcript. From it, the publisher derives a compact browser-facing artefact (`stt-slim/1`), a published catalogue state, and a published abstract index. Nothing else in the system is permitted to become a second authority.

At the time of writing:

- The canonical pack format is validated, hashed, projected, published, and deleted through dedicated server-owned paths.
- The catalogue has been extended from a two-tier schema to a **three-tier** schema, with a new machine-managed *companion tier* that no human-facing write path can touch.
- A consolidated abstract index exists as a separate, regenerable published artefact.
- Individual upload, bulk upload, individual deletion, and bulk deletion handle the full companion lifecycle, with verification that deletion actually converged.
- The admin UI can upload, replace, and remove transcripts, and can upload an MP3 and its transcript together.
- The browser can search abstract prose, display expandable abstracts, and open a full transcript page with accurate click-to-seek, without interrupting playback.
- Crawl execution is serialised through a single coordination layer: a manual rebuild and an automatic regeneration can no longer run concurrently, requests arriving mid-crawl collapse into one extra pass, and no pass that will be superseded can appear complete to a poller.

A recurring theme: several latent defects in the *pre-existing* publisher were found and fixed as a direct consequence of this work — an abstract-reconciliation cascade, a catalogue write that discarded companion state, a track-delete path that orphaned companion objects, and (during Step 5g) a crawl whose terminal state could be written by a pass that was about to be superseded, plus an inoperative cooldown and a job-ID collision.

This document records the final architecture, the decisions, the verification performed, and the lessons learned — including a production deployment failure and two browser-side race conditions, all of which remain instructive.

---

## 2. Architecture at a Glance

```
                    ┌──────────────────────────────────────────────┐
                    │        STT TOOL (github.com/mikebarb/stt)     │
                    │   emits <stem>.stt.json  (schema stt-pack/1) │
                    └───────────────────────┬──────────────────────┘
                                            │
                            canonical pack = the only authority
                                            │
                    ┌───────────────────────▼──────────────────────┐
                    │            PUBLISHER (Go)                     │
                    │                                              │
                    │  pkg/stt        validate · hash · project      │
                    │  pkg/schema     three-tier catalogue schema   │
                    │  pkg/catalog    companion patches · guards   │
                    │  pkg/abstracts  published abstract index      │
                    │  pkg/storage    R2 access, gzip I/O          │
                    │  pkg/client     API client, crawl polling    │
                    │  cmd/bulk-upload   companion discovery        │
                    │  cmd/bulk-delete   companion verification    │
                    │  cmd/stt-preview   local preview tool        │
                    └───────────┬───────────────────┬──────────────┘
                                │                   │
                                │ direct R2 I/O     │ HTTP admin API
                                │ (no media through │ (Render)
                                │  Render)          │
                    ┌───────────▼─────────┐  ┌──────▼───────────────────────┐
                    │  CLOUDFLARE R2      │  │  GO API (Render)              │
                    │                     │  │                              │
                    │  <stem>.mp3         │  │  GET  /api/catalog           │
                    │  <stem>.stt.json.gz │  │  GET  /api/abstracts         │
                    │  <stem>.slim.json.gz│  │  GET  /api/transcript        │
                    │  catalog.json.gz    │  │  POST /api/upload-track      │
                    │  abstracts.json.gz  │  │  POST /api/upload-stt        │
                    └───────────┬─────────┘  │  POST /api/delete-stt        │
                                │            │  POST /api/delete-track      │
                    ┌───────────▼─────────┐  │  POST /api/update-metadata   │
                    │  ASTRO/SVELTE SITE  │  │  POST /api/start-crawl       │
                    │  (Cloudflare Pages) │  │  GET  /api/crawl-status      │
                    │                     │  └──────────────────────────────┘
                    │  catalogStore.ts    │
                    │  abstractStore.ts   │
                    │  searchEngine.ts    │
                    │  rankedEngine.ts    │
                    │  TrackCard.svelte   │
                    │  TranscriptView     │
                    │  Player.svelte      │
                    └─────────────────────┘
```

### 2.1 The two deployment topologies

| Tier | Platform | Role | Data path |
|---|---|---|---|
| Browser site | Cloudflare Pages | Astro + Svelte static site | Talks to Render API and R2 directly |
| Go API | Render (single instance) | Auth, metadata writes, crawl orchestration, signed URLs | Small control-plane traffic only |
| Storage | Cloudflare R2 | Media and derived JSON | Authoritative bytes |
| CLI | Local workstation | Bulk upload/delete, STT preview | Direct R2 access — never routes media through Render |

**Design rule:** media bytes and bulk metadata traffic never traverse Render. The CLI talks to R2 directly. Render handles only small, infrequent control-plane requests. This was driven by observed Render bandwidth limits.

**Consequence for coordination:** the crawl single-flight lock (§7.6) is **in-process**. It is a guarantee only because the API runs as a single instance. See R12 in §15.

---

## 3. Data and Authority Model

### 3.1 R2 object model

| Key | Role | Authority |
|---|---|---|
| `<stem>.mp3` | Audio | **Authoritative** for the recording |
| `<stem>.stt.json.gz` | Canonical STT pack, gzip-compressed in R2 | **Authoritative** for the transcript |
| `<stem>.slim.json.gz` | Derived browser artefact (`stt-slim/1`) | Regenerable; replaceable |
| `catalog.json.gz` | Published catalogue / index | Regenerable from R2 metadata |
| `abstracts.json.gz` | Published abstract index | Regenerable from companion material |

Local canonical packs remain **plain** `<stem>.stt.json`. The in-house archive holds plain packs. Compression is a transport/storage concern at the R2 boundary only.

### 3.2 Hash definitions

| Hash | Computed over | Purpose |
|---|---|---|
| `stt-hash` | SHA-256 of the **uncompressed UTF-8 canonical pack bytes** | Exact-object identity / diff; skip logic |
| `slim-hash` | SHA-256 of deterministic uncompressed slim JSON bytes | Verifies the derived artefact matches expectation |
| `abstract-hash` | SHA-256 of the abstract **text** | Identity of the published abstract; empty string means *no abstract*, not the hash of empty bytes |
| `audio-hash` | Existing catalogue audio fingerprint | Pairs a pack to its recording |

**Important nuance:** `stt-hash` is an exact-byte identity, not semantic-change detection. Any byte-level edit — including a change to `updated_utc` — changes it. This is correct for skip/diff logic, but it must not be described as "transcript changed" semantics.

### 3.3 The catalogue's three tiers

| Tier | Fields | Who may write |
|---|---|---|
| **Human-writable** | `title`, `artist`, `speaker`, `category`, `genre`, `keywords`, `year`, `topten` | Administrators, CSV import, `MetadataEditor` |
| **Immutable derived** | `filename`, `hash`, `audio-hash` | Server only — crawled or computed from R2 |
| **Machine-managed companion** | `stt-hash`, `slim-hash`, `abstract-hash`, `stt-reviewed` | Dedicated STT publication/delete paths only |

The companion tier is:
- visible to administrators,
- **not** editable through CSV import, `MetadataEditor`, or the general metadata update path,
- mutable only through `/api/upload-stt` and `/api/delete-stt` (and the companion-aware catalogue patch used by the CLI).

This tiering exists because the catalogue is a **flat, dense** structure. A nested `"companion"` object was considered and rejected: it would break the dense invariant and diverge from existing schema conventions.

### 3.4 Schema checksum

The catalogue schema checksum changed when the companion tier was added:

- new: `ec00f8f5b51a42e6256ea01eb7eade4d828bd4211f1fe963f91194fcd96ca688`
- previous v2.1 baseline (11 fields): `d590340e0da9cf4f6c9cc53c2cb673b7bf7968b521212073477b7b23115f78e8`

`TestChecksumChangedFromBaseline` asserts the new checksum differs from the recorded baseline, so a silent schema change can never pass unnoticed.

---

## 4. The `stt-pack/1` and `stt-slim/1` Formats

### 4.1 Canonical pack (`stt-pack/1`)

Key observed structure (from a real pack):

```json
{
  "schema": "stt-pack/1",
  "created_utc": "2026-11-27T16:53:49Z",
  "updated_utc": "20261201141809",
  "tool": { "name": "github.com/mikebarb/stt", "version": "0.2.0" },
  "source": {
    "audio_hash": "<32-char MD5>",
    "size_bytes": 20012954,
    "duration_seconds": 5002.606
  },
  "model": { "name": "small.en-q5_1", "sha256": "<sha256>" },
  "run": { "elapsed_seconds": 1643.379, "threads": 6, "realtime_ratio": 3.044 },
  "segments": [ { "i": 0, "start": 0.0, "end": 12.4, "tokens": [ ... ] } ],
  "summary": {
    "abstract": "...",
    "model": "qwen2.5-3b-instruct",
    "prompt_version": "abstract-v9@3500",
    "generated_utc": "2026-12-01T21:19:34Z",
    "source_text_sha256": "<sha256>",
    "reviewed": false
  }
}
```

The STT repository already contains Go tooling for extracting pack components; the publisher deliberately does **not** duplicate it.

### 4.2 Derived browser artefact (`stt-slim/1`)

```json
{
  "schema": "stt-slim/1",
  "source_file": "A Biblical World_ View of Psalm 8 - Dick Keyes___27.mp3",
  "stt_sha256": "0323bd9f...",
  "text_sha256": "d3cea6db...",
  "abstract": "...",
  "abstract_sha256": "22c86a2e...",
  "reviewed": false,
  "duration_seconds": 4788.741,
  "blocks": [
    { "t": 0,      "text": "This won't be a lecture on Wendell Berry himself..." },
    { "t": 61.92,  "text": "Let me just read it through a Psalm of David..." },
    { "t": 122.28, "text": "Here is a Psalm that starts with the praise of God..." }
  ]
}
```

Contract:

- Compact JSON, UTF-8 **without BOM**.
- All top-level fields always present.
- `blocks[]` contains a numeric seek target `t` (seconds) and prose `text`.
- The display timestamp is formatted **directly from `t`** as `hh:mm`. Never derived by bucket arithmetic — `t` is the truth.
- Block boundaries follow **actual first-segment boundaries**, which yields more accurate seeking than rounded minute markers.
- Verified against a real `markers.txt`: generated text matched, and observed boundaries were `00:00`, `01:00`, `02:01`, `03:03`, `04:00` — real boundaries, not artificial minute buckets.

### 4.3 Why the publisher is the sole generator

An early design had the STT repository also produce the slim artefact. This was **reversed**: the publisher is the sole production generator of `<stem>.slim.json.gz`. Two independent implementations of the same projection would inevitably drift, and `slim-hash` would become ambiguous. The STT repository retains `cmd/stt-preview` for local inspection, but that is a developer tool, not a publication path.

---

## 5. Validation and Quality Gates

### 5.1 Hard rejects (block publication)

- Invalid JSON.
- Wrong schema (not `"stt-pack/1"`).
- Missing `transcript.text`.
- No matching MP3 in R2 or in the current upload batch.
- `source.file` stem differs from the target MP3 stem (case-sensitive).
- Audio-hash mismatch when both the catalogue `audio-hash` and the pack `source.audio_hash` are present.
- Invalid UTF-8, BOM, or other malformed-pack conditions.

### 5.2 Warnings (publish anyway)

- `loop.flagged == true`.
- Stale abstract (`summary.source_text_sha256 != transcript.text_sha256`).

### 5.3 Test coverage

`pkg/stt`: `TestKeyDerivation`, `TestBucketMinuteBoundariesAndSilentMinutes`, `TestBuildSlimDeterminismAndNonASCII`, `TestBuildSlimEmptyAbstractProducesEmptyHash`, `TestBuildSlimWarnings`, `TestHardRejects`, `TestPrepareUploadGatesAndMetadata`.

`pkg/schema`: `TestSchemaPartition`, `TestCompanionClassification`, `TestChecksumChangedFromBaseline`.

`pkg/abstracts`: `TestMergeIndexUpsertAndRemove`, `TestMergeIndexRemoveOnly`, `TestMergeIndexNoChanges`, `TestMergeIndexRebuildFromEmpty`, `TestDecodeIndexRejectsEmptyFilename`, `TestDecodeIndexNormalizesNilToEmpty`.

`publisher` (crawl coordination, in-package): see §12.6.

---

## 6. Server API

### 6.1 Read endpoints

| Endpoint | Returns | Notes |
|---|---|---|
| `GET /api/catalog` | Gzipped catalogue | Honours `?version=` with ETag / 304 |
| `GET /api/abstracts` | Gzipped abstract index | Honours `?version=` with ETag / 304 |
| `GET /api/transcript?file=…` | Signed R2 URL to `<stem>.slim.json.gz` | Canonical packs are **never** signed |
| `GET /api/crawl-status?job_id=…` | Job status document | `404` when the job is unknown (server restarted) |
| `GET /api/schema/catalog` | Catalogue schema + checksum | Exposes the companion tier |

The catalogue and abstract index are **architecturally separate**: the catalogue answers *which lectures exist and what are their attributes*; the abstract index answers *what is the published abstract for each lecture*. The browser fetches and caches them separately, then combines them logically in the catalogue store.

### 6.2 Write endpoints

| Endpoint | Effect |
|---|---|
| `POST /api/upload-stt` | Publishes `<stem>.stt.json.gz` + `<stem>.slim.json.gz`, writes the four companion fields to MP3 metadata, patches the catalogue, upserts the abstract index |
| `POST /api/delete-stt` | Deletes both companion objects, clears companion metadata and catalogue state, removes the abstract entry; MP3 untouched |
| `POST /api/delete-track` | Deletes MP3 **and** both companion objects; removes catalogue and abstract entries |
| `POST /api/update-metadata` | Human metadata only — companion fields are filtered out server-side as defence in depth |
| `POST /api/start-crawl` | Starts (or joins) a catalogue rebuild; returns `202` |

**Crawl response shape:**

```json
{ "job_id": "crawl-<unixnano>-<seq>", "already_running": false }
```

`already_running: true` means the caller has **joined** a crawl that was already in flight; `job_id` is that crawl's ID, and the caller polls `/api/crawl-status` with it as usual. The field is additive — existing parsers that read only `job_id` are unaffected.

Job IDs carry a per-process monotonic sequence. The sequence guarantees uniqueness within the process that owns the job registry; it resets on restart, and the timestamp prefix makes cross-restart collisions negligible, but IDs are **not** globally monotonic.

### 6.3 Authentication

Bearer tokens in `Authorization: Bearer <secret>`. Plaintext secrets are generated by `cmd/generate-token` and stored in `ADMIN_API_TOKENS`. The startup log reports:

```
Auth initialized: 2 password(s), 3 static token(s)
```

**Operational note:** development used local, machine-specific tokens generated by `cmd/generate-token`. They are separate from, and were never installed on, the staging or production servers, so no rotation is required. Keep the environments' token sets **disjoint** — never copy a development token into staging or production, or the separation collapses.

---

## 7. Abstract Index and Reconciliation

### 7.1 Purpose

`abstracts.json.gz` is a consolidated, server/admin-facing index of published abstracts. It is **derived**, never independently editable. If it drifts, it can always be rebuilt.

### 7.2 Reconciliation ordering

The catalogue crawl must complete **first**. Abstract reconciliation is its **final chained stage**. This guarantees the abstract index reflects a settled catalogue.

### 7.3 No-change discipline

If reconciliation finds `upserts == 0` and `removals == 0`, it **must not write**. This preserves the ETag and prevents pointless churn.

### 7.4 The cascade bug (and the fix)

**Symptom:** deleting `abstracts.json.gz` and running a crawl produced a redundant full catalogue regeneration. The missing-index load triggered `onMissing`, which triggered `ApplyChanges`, which triggered the missing-index load again — a recursion/cascade.

**Fix:** the index loading path was split into an explicitly-named pair of public methods plus a private primitive:

| Method | Purpose |
|---|---|
| `LoadIndex` | Public. Fetches the index and fires the missing trigger. |
| `LoadIndexNoTrigger` | Public. Fetches the index **without** firing the missing trigger. |
| `readIndex` | Private primitive. The actual read. |

An earlier iteration used an inverted boolean (`quiet`) and case-only-differing names (`LoadIndex` / `loadIndex`). Both were rejected during review as confusing: the intent should be legible at the call site, so the boolean is `fireOnMissing` and the method names differ by more than case.

**Verification after the fix:**

```
[reconcile] abstracts index updated: 1 upserted, 0 removed
[reconcile] abstracts index up to date (no changes)
```

with no automatic regeneration trigger lines.

### 7.5 Crawl-status race

A related defect: the crawl could report completion at 99% while its final stage was still running, because the progress channel was not drained before the completion write. Fixed by draining the progress channel before writing final completion state.

### 7.6 Crawl single-flight coordination (Step 5g)

**The problem.** Two paths could start a crawl:

| Path | Trigger |
|---|---|
| `POST /api/start-crawl` | Manual — admin UI, or `cmd/bulk-delete` after deletions |
| `maybeTriggerRegeneration(...)` | Automatic — after a metadata-write failure, a delete sync failure, or a missing catalogue/index |

`startCrawlHandler` originally spawned its worker directly and never set `crawlActive`, so a manual crawl could run in parallel with an automatic regeneration, and two manual triggers could run in parallel with each other. A crawl is not a read-only observation: it ends by writing `catalog.json.gz` **wholesale**, and the catalogue has no compare-and-swap (R4). Two concurrent crawls mean two R2 enumerations and two competing writes, where the last writer can publish a snapshot taken **before** a mid-run metadata write.

**The design — four ideas.**

**a) One coordination layer owns execution.** Both entry points call `requestCrawl` / `maybeTriggerRegeneration`, which call `startCrawlLocked`, which spawns `runCrawlJob`. Nothing calls `startCrawlWorker` directly. This removes the failure shape seen in §9.1, where one of two similar paths was updated and the other forgotten.

**b) A gate that admits one job and hands joiners the existing job.**

```go
func requestCrawl(reason string) (jobID string, started bool) {
	crawlMu.Lock()
	defer crawlMu.Unlock()

	if crawlActive {
		pendingCrawlRerun = true
		pendingCrawlReason = reason
		return activeCrawlJobID, false   // JOIN, do not duplicate
	}
	crawlActive = true
	jobID = startCrawlLocked("Manual crawl: "+reason, false)
	return jobID, true
}
```

**c) Mid-crawl requests must not be lost.** This is the subtle part, and the reason a bare mutex is insufficient. If a request arrived while a crawl was running and was simply refused, a change that postdated the in-flight crawl's R2 snapshot would be silently dropped. Instead one boolean records a **pending re-run**, collapsing any number of requests into one extra pass.

**d) Terminal state is owned by the runner, not by a pass.** `startCrawlWorker`'s `finish` closure publishes progress and message for **every** pass but writes a terminal `Status` **only** for `"failed"`. `runCrawlJob` writes `"completed"` — and only after confirming no re-run is pending:

```go
func runCrawlJob(jobID string, auto bool) {
	for {
		crawlWorkerFunc(jobID)   // one full pass

		// decide: re-run, defer, or finish
	}
}
```

The consequences are deliberate:

| Situation | Terminal write | Why |
|---|---|---|
| Pass succeeds, no pending re-run | `runCrawlJob` writes `completed` | Genuinely final |
| Pass succeeds, re-run pending | Status left `running`; progress reset to 0; one more pass on the **same** job ID | A poller must never treat progress 100 of a superseded pass as final |
| Pass fails | `finish` writes `failed`; `runCrawlJob` leaves it alone | A failed pass must not be relabelled success, and a persistent fault must not be retried back-to-back |
| Pass fails with re-run pending | Deferred, logged; flag cleared | A broken credential or R2 outage must not be attempted twice in a row |

**Why the same job ID across a re-run.** `cmd/bulk-delete` polls `/api/crawl-status` and treats completion as "the catalogue is authoritative". Reporting the re-run as a separate job would let that poller return at the first pass's 100% — precisely when its verification could observe a stale catalogue.

**Cooldown semantics.** `lastAutoCrawl` is stamped only for **automatic** runs (`startCrawlLocked(..., auto bool)`), and on failure as well as success: a broken credential must not be retried in a tight loop by every subsequent metadata write. It is **not** stamped for manual runs, because a manual crawl is an operator action and the next automatic trigger after it is genuine — it fires because a metadata write or delete-sync failure occurred, which the manual crawl did not address.

**Test seam.** `crawlWorkerFunc` is a package-level variable initialised to `startCrawlWorker`, so tests can substitute a deterministic stub and exercise the coordination rules without R2, without a server, and without timing dependence on a real crawl.

**Scope.** In-process `sync.Mutex`. Valid for a single-instance Render deployment. Across multiple instances it stops being a guarantee and would require a lease in R2 or a database — recorded as R12.

---

## 8. CLI Tooling

### 8.1 `cmd/stt-preview`

Reads one canonical `.stt.json` and writes derived artefacts to an output directory, using the **real** `pkg/stt.PrepareUpload` path — so a successful preview genuinely predicts what publication will produce.

Outputs a human-inspectable `slim.pretty.json` and a single abstract JSON. No R2 or catalogue access.

### 8.2 `cmd/bulk-upload` — companion discovery

Refactored in place (not rewritten) to discover companion packs alongside MP3s.

**Discovery rules:**
- The source directory is scanned once for `*.stt.json`.
- Names are matched **exactly and case-sensitively** against the MP3 stem. A case mismatch is reported, never silently resolved — NTFS would otherwise resolve it invisibly.
- A local `<stem>.stt.json` is published even when the MP3 is already in R2 and not staged locally.

**Pre-flight decisions** (resolved before any write):

| Situation | Decision |
|---|---|
| MP3 + matching STT, MP3 not in catalogue | `pair` — upload both |
| MP3 + matching STT, MP3 already in catalogue | `stt-only` — upload only the pack |
| STT only, MP3 in catalogue | `stt-only` |
| STT only, MP3 not in catalogue | rejected — no orphan transcripts |
| No local pack | audio-only behaviour, unchanged |

**Skip logic:** if the catalogue's `stt-hash` equals the disk pack's hash, the companion is skipped entirely — zero R2 writes.

**Plan output** (verified live):

```
MP3 dir contains 111 MP3 file(s)
MP3 dir contains 111 .stt.json file(s)

  Row 2    SKIP     __I Delight To Do Thy Will__ - Francis Schaeffer___850.mp3
             companion  NEW    stt da3a3a63  slim 6aaa9b89  abstract f4f87952
  Row 3    NEW      __The Fellowship of The Ring__ ... - Denis & Margie Haack___1897.mp3
             companion  NEW    stt 3bee19fd  slim f57000b6  abstract 139612b9

=== DIFFING RESULTS ===
🟢 NEW (To Upload):      1
🟡 CHANGED (To Update):  0
⚪ UNCHANGED (Skip):      2
⛔ EXCLUDED (not run):   0

=== COMPANION (STT) ===
🟢 STT NEW:              2
🟡 STT CHANGED:          0
⚪ STT UNCHANGED:        1
🔵 ORPHANS (report only): 2033
```

The `ORPHANS` count is expected for a small test CSV against a ~2,036-track catalogue: it is a report-only figure.

**Partial-failure policy:** a companion problem (bad pack, case mismatch, hash conflict) is a **data warning, not a row failure**. The row's metadata still processes; the pack does not publish; the exit code is `1` so CI cannot silently ignore it.

### 8.3 `cmd/bulk-delete` — companion verification

Deletion already worked server-side (after the §9.1 fix). Step 5e added **verification**: the CLI proves the deletion converged.

It checks:
- the MP3 is gone from R2,
- **both companion objects are gone from R2**,
- the catalogue entry is gone after the rebuild,
- **the abstract-index entry is gone**.

The companion checks are conditional on the pre-delete catalogue entry having advertised a companion — checking for the absence of an object that never existed is redundant, and `DeleteObject` is idempotent.

A converged run:

```
=== BULK DELETE COMPLETE ===
🟢 Deleted:               1
🟡 Deleted, sync gap:     0  (catalog repaired by rebuild)
❌ Failed:                0
⚠️  Skipped (not catalogued): 0

All deletions verified: objects gone from R2, entries gone from the catalog,
catalog rebuilt and written back to R2.
```

### 8.4 `PollCrawlStatus` — bounds and recovery

`PollCrawlStatus` (in `pkg/client`) blocks until the job reaches a terminal status. Three properties matter:

**It terminates on status, never on progress.** A job can report progress 100 for a pass that is about to be superseded — `finish` writes 100 at the end of every pass and `runCrawlJob` resets it to 0 only if a re-run is pending. Returning on progress would let the caller treat a catalogue that is about to be rewritten as final. `"completed"` and `"failed"` are the only terminal statuses.

**It is bounded.** Two limits exist:
- a 30-minute overall deadline (`crawlPollTimeout`), far beyond any legitimate crawl (a full pass takes ~95 s);
- a cap of 30 consecutive request failures (`crawlPollMaxConsecutiveErrors`).

Both produce explicit errors rather than an indefinite hang. Previously a failed request retried forever, so an unreachable server or a job stuck at `running` hung the caller silently.

**Job loss is recoverable.** `jobRegistry` is in-memory, so a server restart mid-rebuild makes the job unknown and the poll returns `ErrCrawlJobLost`. `bulk-delete` retriggers the crawl **once**:

```go
if err := c.PollCrawlStatus(jobID); err != nil {
	if errors.Is(err, client.ErrCrawlJobLost) {
		client.Printf("⚠️  Crawl job %s was lost (server restarted); retriggering once…", jobID)
		jobID, err = c.TriggerCrawl()
		...
	}
}
```

One retrigger is safe because a crawl is idempotent: it re-derives the catalogue from R2 enumeration and has no partial state to preserve. Only one retry is attempted deliberately — a second loss means something systemic, and looping would hide it.

Every rebuild-failure exit in `bulk-delete` goes through a single `fatalPartialRebuild` helper which states the partial position explicitly: the R2 deletes and their verification have already succeeded, and the delete handler has already hot-patched the catalogue, so what is missing is only the authoritative re-derive and the verification blocks. A bare "catalog rebuild failed" would invite the reader to assume nothing was deleted.

### 8.5 `scripts/rename-packs.ps1`

The STT tool originally wrote packs as `<stem>_small.en-q5_1.stt.json`. The publisher requires `<stem>.stt.json`, derived from the target MP3 stem.

The script:
- selects **only** `*.stt.json` files — no other file in the directory is touched;
- derives the correct name from the pack's own `source.file` field (authoritative, model-agnostic, and immune to stems that happen to contain the model tag as text);
- refuses to guess: invalid JSON, missing `source.file`, non-`.mp3` source, target collision, and pre-existing target are all reported as *skipped* with a reason;
- is **dry-run by default**; `-Apply` performs the renames.

**Lesson learned (Windows/PowerShell):** the first draft used Unicode em-dashes and smart quotes. PowerShell 5.1 reads a UTF-8-without-BOM file as Windows-1252, which corrupted the quote characters and broke parsing with a misleading error (`The term 's' is not recognized`). The fix was to make the script **pure ASCII** and save it as **UTF-8 with BOM**. Both measures are now in place.

---

## 9. Defects Found and Fixed During Implementation

All were latent issues in the pre-existing publisher that became visible once the feature and its tests exercised the relevant paths.

### 9.1 `deleteTrackHandler` did not delete companion objects

**Symptom:** deleting a track removed the MP3, the catalogue entry, and the abstract entry — but left `<stem>.stt.json.gz` and `<stem>.slim.json.gz` orphaned in R2. The bulk-delete verification caught it:

```
⚠️  2 companion object(s) still present in R2:
    __I Delight To Do Thy Will__ - Francis Schaeffer___850.slim.json.gz
    __I Delight To Do Thy Will__ - Francis Schaeffer___850.stt.json.gz
```

**Root cause:** there were **two** delete handlers — `deleteSTTHandler` (`/api/delete-stt`, companion-only) and `deleteTrackHandler` (`/api/delete-track`, full deletion) — and only the former had been extended. A code search for "companion delete" matched the wrong function and gave a false sense of coverage.

**Fix:** `deleteTrackHandler` now performs the full ordered sequence:

1. Delete `<stem>.mp3` — hard failure, nothing else runs.
2. Delete `<stem>.stt.json.gz` — idempotent.
3. Delete `<stem>.slim.json.gz` — idempotent.
4. Remove the catalogue entry.
5. Remove the abstract-index entry.

Any failure after step 1 is reported as `status: "partial"` with a detail string — never a false `success`.

**Lesson:** verify by *behaviour*, not by grep. The verification step existed precisely to catch this class of defect and did so on its first run.

### 9.2 Abstract reconciliation cascade

Described in §7.4.

### 9.3 Crawl-status race

Described in §7.5.

### 9.4 Stale-binary deployment trap

Repeatedly during development, a server change appeared not to take effect. The cause was always the same: `go run .` compiles once at start, and the running process continued serving the previously compiled binary. **A restart is mandatory after every server-side change.** The signature is old log text or old behaviour persisting after an edit.

### 9.5 Duplicate `<MetadataForm>` panel in `MetadataEditor.svelte`

The metadata editor rendered two scrollable panels with the same form. One instance was removed. Related: companion fields appeared as *editable* inputs in the metadata form, duplicating the read-only Transcript panel. Fixed by extending `hiddenFields` to include the companion tier and the runtime `abstract` field.

### 9.6 Crawl coordination defects (Step 5g)

**Concurrent crawl execution.** `startCrawlHandler` spawned its worker directly and never set `crawlActive`, so a manual crawl could run in parallel with an automatic regeneration and with a second manual trigger. Two concurrent crawls mean two R2 enumerations and two competing wholesale writes of `catalog.json.gz` — and because the catalogue has no compare-and-swap (R4), the last writer can publish a snapshot taken before a mid-run metadata write. Fixed by routing both entry points through `requestCrawl`, with mid-crawl requests collapsing into one extra pass on the same job ID.

Two further defects surfaced **while writing the tests**, and neither was reachable by manual testing alone:

**`auto` passed as `false` on the automatic path.** `maybeTriggerRegeneration` called `startCrawlLocked("Automatic regeneration: …", false)`, so `runCrawlJob` never stamped `lastAutoCrawl` for automatic runs and the cooldown was silently inoperative. Caught by `TestCooldownStampedForAutoOnly`.

**Job ID collision within one clock tick.** IDs were `crawl-<UnixNano>`. Windows clock resolution is coarse (often 0.5–15 ms), so two crawls starting in the same tick produced identical IDs; `jobRegistry.Store` then overwrote the first job's entry, and a poller following the first ID began reading the second job's progress. Observed in practice as a manual crawl and an automatic regeneration sharing one ID. Fixed with a monotonic counter: `crawl-<UnixNano>-<seq>`.

**`PollCrawlStatus` had no bound.** A failed request retried forever, so an unreachable server or a job stuck at `running` hung the caller indefinitely. A 30-minute deadline and a 30-consecutive-error cap now turn both into explicit errors. Separately, `ErrCrawlJobLost` (server restarted, in-memory registry wiped) was fatal in `bulk-delete` even though the R2 deletions had already succeeded; it now retriggers the crawl once, which is safe because a crawl is idempotent.

**Lesson:** tests that assert on internal state and on uniqueness find defects that a manual integration run cannot. The `auto` flag bug and the ID collision both survived a passing manual crawl.

---

## 10. Admin UI (Phase 1)

### 10.1 `MetadataEditor.svelte`

The editor shows a dedicated **Transcript** panel:

- read-only display of `stt-hash`, `slim-hash`, abstract presence, and review state;
- file picker to upload or replace a `.stt.json` pack;
- **Remove** button with explicit confirmation that the MP3 and descriptive metadata are preserved;
- clear success / error messaging;
- companion fields and the runtime `abstract` field are excluded from the metadata save payload and are not editable (they appear read-only, alongside `filename`).

**Identical-pack guard:** selecting a pack whose SHA-256 equals the catalogue's `stt-hash` is detected in the browser (Web Crypto `crypto.subtle`) and reported as:

```
⚠️ "...stt.json" is identical to the transcript already published for "...mp3" (unchanged) — nothing to upload.
```

The Upload button is disabled. This aligns the browser with the CLI's hash-based skip, avoids pointless Render and R2 traffic, and catches an operator selecting the wrong copy of a pack.

### 10.2 `UploadManager.svelte`

Rewritten in place to implement the agreed **multi-file picker + partner prompt** workflow.

**Pairing rules:**

| Selection | Result |
|---|---|
| MP3 only | Existing audio-only upload behaviour, with optional attach-partner prompt |
| MP3 + matching STT (new track) | `pair` — MP3 then transcript, uploaded together |
| MP3 + matching STT (existing track) | Transcript only; duplicate MP3 upload skipped |
| STT only, MP3 in catalogue | Transcript only |
| STT only, MP3 not in catalogue | **Blocked** with a partner prompt offering the exact required MP3 filename |
| Mismatched stems | Rejected with a case-sensitive stem-mismatch error |

**Partial-success handling:** if the MP3 uploads but the transcript fails, the UI reports the partial outcome honestly and switches to transcript-only mode so pressing Upload again retries **only** the transcript rather than re-uploading the MP3.

**Metadata hygiene:** `generateBlankMetadata` copies schema keys from a template track but strips internal fields and the entire companion tier, so machine-managed fields never appear in a new-track metadata form and never travel to `/api/upload-track`.

---

## 11. Browser Integration (Phase 2)

### 11.1 Data layer

**`types.ts`** — `Track` gained the companion tier (`stt-hash`, `slim-hash`, `abstract-hash`, `stt-reviewed`) plus a runtime-only `abstract` field.

**`dataUtils.ts`** — companion predicates and synthesized keywords:

```ts
export const TRANSCRIBED_KEYWORD = 'transcribed';
export const ABSTRACT_KEYWORD = 'abstract';

export function hasTranscript(track: Track): boolean {
  return Boolean(track['slim-hash']);
}
export function hasAbstract(track: Track): boolean {
  return Boolean(track['abstract-hash']);
}
export function companionKeywords(track: Track): string[] { /* … */ }
export function searchKeywords(track: Track): string[] {
  return [...sanitizeKeywords(track.keywords), ...companionKeywords(track)];
}
```

**Why these are synthesized rather than stored:** writing `transcribed` / `abstract` into R2 `keywords` would (a) create a CSV diff conflict on every export, because the next import would see them as removed; (b) waste metadata budget on derived facts; and (c) risk being written back by a later admin save. `searchKeywords()` returns a **new array** and never mutates `track.keywords`, so this is structural rather than a matter of remembering not to merge them.

**`rankedEngine.ts`** — Fuse-based ranked search with optional abstract participation. Weights shift when abstracts are enabled (title's share drops) because an abstract hit is a stronger signal than a title-word hit. An **exact-substring pass** over abstracts guarantees that a phrase the user actually typed is always found, even where Fuse's 0.3 threshold would not surface it inside a 2,000-character abstract.

### 11.2 `catalogStore.ts` + `abstractStore.ts`

The catalogue and abstract index are cached and revalidated **separately** — each with its own ETag, its own `localStorage` keys, and its own background revalidation — then merged in the browser.

Shared gzip/base64 helpers were extracted to `site/src/lib/gzip.ts` so both stores use an identical decompression pipeline without a circular import.

**The merge is non-destructive:** the catalogue's machine-managed `abstract-hash` is never modified; only the runtime `abstract` property is added.

**Startup race condition (found in testing).** The first implementation fetched the catalogue and abstract index independently and merged them afterwards. On reload, `SearchResults3` could receive the un-merged catalogue — before abstracts arrived — and then hold that stale array forever, so searching for a phrase that existed *only* in an abstract returned no results until the next reload.

**The fix** was structural: `getCachedCatalog()` reads the catalogue and the abstracts index **from local cache in parallel** and merges them **before returning tracks to any caller**. A cold start fetches both in parallel. Consequently, no component can observe a half-merged catalogue regardless of mount order.

**Live update.** When background revalidation discovers a new catalogue or a new abstract index, the store re-merges and dispatches a `catalog-updated` event. `SearchResults3` and `SearchFilter3` subscribe, so results update live without a reload.

### 11.3 Search3

- An **Abstract** toggle adds the published abstract text to matching. Persisted in the URL as `abs=1`, so a shared search link reproduces the same result set.
- The URL flag is read on load, so the toggle survives a reload.
- The keyword pool includes `transcribed` and `abstract`, so a user can select "every lecture with a transcript".
- The constraint matcher includes the abstract in its haystack **only** when the toggle is on — otherwise the pre-ranking filter would discard abstract-only matches before the ranker ever saw them.

### 11.4 `TrackCard.svelte`

- **Transcript** and **Abstract** badges in the card header, derived from the machine-managed tier.
- The published abstract displayed in the expanded panel.
- A transcript link, rendered as a real `<a>` so Astro's `ClientRouter` performs a soft navigation.

### 11.5 Transcript page

`site/src/pages/transcript.astro` + `site/src/components/TranscriptView.svelte`.

One static route with the filename in the query string (`?file=…`), because lectures are added dynamically and cannot have per-lecture static routes generated.

Flow:
1. Read `?file=` from the URL.
2. Look up the catalogue entry for descriptive metadata.
3. Request a signed URL from `/api/transcript`.
4. Fetch and decompress the slim artefact **directly from R2**.
5. Validate `schema === "stt-slim/1"` before rendering.
6. Render blocks with timestamps formatted directly from each block's `t`.

The canonical pack never reaches the browser.

**Active-block highlighting:** the block containing the current playback position is highlighted, and only when this lecture is the one playing.

**Click-to-seek:** clicking a block dispatches `play-track-at`, handled by the Player in three cases — already-active (seek in place, no reload, no play/pause toggle), in-queue (seed the resume slot, then play), or streaming detour (load then seek).

### 11.6 Player — `play-track-at`

A new window event was added to `Player.svelte`. The existing `play-track` event could not be reused because `playTrack()` CASE 1 **toggles** playback and CASE 2 uses the queued copy's own position slot. A transcript link needs an explicit seek target, so it gets an explicit event.

### 11.7 Continuous playback across navigation

`LabriLayout.astro` already used Astro's `<ClientRouter />` with `<div transition:persist="audio-player">`, which keeps the `<Player>` — and therefore the `<audio>` element — alive across navigations.

**First attempt failed.** The transcript link initially used `window.location.assign(url)`, which forces a native hard reload and destroys the audio element.

**Second attempt also failed.** An `<a>` tag with `onclick={(e) => e.stopPropagation()}` — Astro's `ClientRouter` intercepts clicks with a delegated listener on `document`, so stopping propagation prevented the router from seeing the click and the browser performed a native navigation again.

**Correct fix:** a plain `<a href>` with **no** `stopPropagation`, so the click bubbles to `document` and the router performs a soft transition while the persisted player keeps playing. A welcome side effect: Ctrl+click and right-click now work as normal links.

---

## 12. Verification Record

### 12.1 Backend

- `go build ./...`, `go vet ./...`, `go test ./...` — clean.
- `pkg/stt` — all seven tests pass.
- `pkg/abstracts` — all six tests pass.
- `pkg/schema` — all three tests pass.

### 12.2 End-to-end server

Real packs uploaded individually and via bulk upload, with hashes verified against the catalogue and abstract index:

| Lecture | Blocks | `stt-hash` (prefix) | `slim-hash` (prefix) | `abstract-hash` (prefix) |
|---|---|---|---|---|
| Larry Snyder `___62` | 84 | `36ec4471` | `c4d14cf9` | `8ed311a7` |
| Dick Keyes `___27` | 80 | `0323bd9f` | `a7a0e043` | `22c86a2e` |
| Francis Schaeffer `___850` | 56 | `da3a3a63` | `6aaa9b89` | `f4f87952` |
| Donald Drew `___13` | 66 | — | — | — |
| Denis & Margie Haack `___1897` | — | `3bee19fd` | `f57000b6` | `139612b9` |

### 12.3 CLI

- Bulk-upload dry run correctly discovered 111 MP3s and 111 renamed packs, classified actions, and reported orphans.
- Bulk-upload apply published companions and the abstract index: `Abstracts: 2 upserted, 0 removed`.
- Immediate re-run produced **zero** writes (`STT NEW 0 / STT CHANGED 0 / STT UNCHANGED 3`) — confirming hash-based skip.
- Bulk-delete converged with exit code 0 and no companion, catalogue, or abstract residue.
- Negative path: a deliberately broken pack was reported as a companion problem while the row itself still processed, with exit code 1.

### 12.4 Admin UI

| Test | Result |
|---|---|
| Metadata save leaves companion hashes untouched | ✅ |
| Transcript upload (66 blocks) with correct reload | ✅ |
| Transcript removal — MP3 still plays, metadata intact, four companion fields blanked | ✅ |
| Mismatched pack rejected | ✅ |
| STT-only upload for an existing track | ✅ |
| STT-only upload for a non-existent track — blocked with partner prompt | ✅ |
| Pair upload (MP3 + STT) | ✅ |
| Mismatched stems rejected | ✅ |
| Identical-pack skip with Upload disabled | ✅ |

### 12.5 Browser

| Test | Result |
|---|---|
| Abstract search toggle; phrase found only in an abstract; `abs=1` in URL; survives reload | ✅ |
| Startup race — reload repeatedly, abstract search still works | ✅ (after fix) |
| Synthesized `transcribed` / `abstract` keywords in the pool and filter | ✅ |
| `abstract` field visible but read-only in the metadata editor | ✅ |
| TrackCard badges, expandable abstract, transcript link | ✅ |
| Transcript page: blocks, timestamps, abstract, review state | ✅ |
| Click-to-seek from a block | ✅ |
| Seek while already playing, without reloading the stream | ✅ |
| Playback continues uninterrupted across transcript navigation and Back | ✅ (after fix) |

### 12.6 Crawl single-flight (Step 5g)

**Unit tests** — no R2 and no server required, because the worker is stubbed through the `crawlWorkerFunc` seam:

| Test | Asserts |
|---|---|
| `TestRequestCrawlSecondJoinsFirst` | A second request joins the live job and receives the same ID |
| `TestPendingRerunCollapses` | Five concurrent requests produce exactly one extra pass |
| `TestFailedPassDefersRerun` | A pending re-run is deferred, not retried, after a failed pass |
| `TestFailedPassNotRelabelledCompleted` | A failed pass is never overwritten as `completed` |
| `TestCooldownStampedForAutoOnly` | Manual crawls do not arm the cooldown; automatic ones do |

**Integration — join.** Two `POST /api/start-crawl` requests during a live crawl returned the same `job_id` with `already_running` `false` then `true`. The log showed one `[ADMIN] Crawl started`, one `[crawl] joining job …`, and a re-run on the same job ID. Both passes logged `[reconcile] abstracts index up to date (no changes)`, confirming no spurious index write.

**Integration — genuine server restart.** A rebuild was triggered, the server was stopped mid-crawl at 30% progress, and the poll returned `ErrCrawlJobLost`. `bulk-delete` retriggered exactly once, the second crawl completed, and the run finished with `All deletions verified` and exit 0. The R2 deletion had already succeeded when the job was lost, so without the retrigger the run would have stranded a half-finished state.

**Integration — unreachable server.** With the server left down after a rebuild began, the poll failed with `server unreachable after 30 consecutive attempts` and exited 1 after ~36 seconds, rather than hanging. In that run the deletions and the R2-object verification had already completed and the delete handler had hot-patched the catalogue, so the only outstanding work was the authoritative re-derive — the failure message in `bulk-delete` now states that partial-completion position explicitly.

**Regression — CLI contract.** `bulk-delete` reached `All deletions verified` and exit 0 after the refactor, confirming that terminal state is written at the right moment.

**Observation — non-missing errors do not regenerate.** While R2 credentials were deliberately wrong, repeated browser requests produced only `401` log lines: no `[ADMIN] Catalog regeneration triggered`, no cooldown arming. This confirms the guard that only `ErrCatalogMissing` / `ErrAbstractsMissing` may trigger regeneration. It matters because a 401-triggered regeneration would fail identically *and* arm the cooldown, suppressing the genuine retry after the fault was fixed.

---

## 13. Deployment

### 13.1 Final topology

| Service | Platform | Trigger |
|---|---|---|
| Browser site | Cloudflare Pages | Push to GitHub |
| Go API | Render | Push to GitHub (Render auto-deploy) |
| Storage | Cloudflare R2 | — |

### 13.2 Required environment variables

**Cloudflare Pages** (Production and Preview):

| Variable | Value |
|---|---|
| `PUBLIC_API_BASE_URL` | `https://labriideas-api.onrender.com` |
| `NODE_VERSION` | `24.16.0` |

`PUBLIC_API_BASE_URL` is **inlined at build time** by Astro. Changing it does not rebuild; a redeploy is required.

**Render** (Go API): the existing R2 credentials (`R2_ACCOUNT_ID`, `R2_BUCKET_NAME`, `R2_ACCESS_KEY_ID`, `R2_SECRET_ACCESS_KEY`), `ADMIN_API_TOKENS`, and password configuration.

> **Verification note:** the R2 bucket used by Render must be the *same* bucket the local CLI writes to. If they differ, the catalogue and abstract index will appear correct locally and empty or different in production.

### 13.3 The Node version failure — a documented deployment lesson

The first production deployment of the Phase 2 site **failed to build**, and Cloudflare Pages continued serving the previous deployment — which had no `/transcript` route and none of the transcript UI. The symptom (site loads, integration missing) was misleading; the 404 on `/transcript` was the decisive signal.

The build log:

```
Detected the following tools from environment: nodejs@22.16.0
...
> astro build
Node.js v22.16.0 is not supported by Astro!
Please upgrade Node.js to a supported version: ">=22.23.4"
Failed: build command exited with code: 1
```

**Root cause:** Cloudflare's Pages environment had `NODE_VERSION` set to `22.16.0`, while Astro 7.4.12 requires **≥ 22.23.4**.

**The instructive subtlety:** `package.json` declared `engines.node: ">=22.12.0"`, which *permitted* 22.16.0 without complaint. `engines` is a **constraint, not a version selection** — it says what is *allowed*, not what to *install*. npm emitted only an `EBADENGINE` **warning**, the install succeeded, and Astro's own hard check then aborted the build.

**Fixes applied:**
- Cloudflare Pages environment: `NODE_VERSION = 24.16.0` (matching the local toolchain exactly).
- `site/package.json`: `engines.node` raised to `>=22.23.4` so the declaration is truthful.

**Node 24 is in Maintenance LTS** and receives only critical security and bug fixes. It remains under security support until **30 April 2028**. Node 26 (Active LTS since 28 October 2026) is supported until **30 April 2029** and is the natural next upgrade target.

**General lesson:** when a deployment appears to serve stale content, check the build log and probe a **new route** before suspecting the application code. A 404 on a route that should exist is a build-failure fingerprint.

### 13.4 Other deployment notes

- `lucide-svelte@1.0.1` was deprecated in favour of `@lucide/svelte`; the migration is complete (note that `@lucide/svelte` ships `.svelte` sources, so it cannot be imported by bare Node — only by the bundler). `Loader2` was renamed to `LoaderCircle`, which is the current name.
- `ADMIN_API_TOKENS` is per-environment and disjoint by design. Development tokens were never installed on staging or production; they must never be added there.
- `npm audit --omit=dev` shows advisories confined to build tooling (`css-what` via `svgo`; `ws` via `wrangler`/`miniflare`). Nothing affected reaches a visitor's browser. `npm audit fix --force` must **not** be used: it resolves `css-what` by downgrading Astro 7 to Astro 5, which is a two-major regression dressed as a security fix.

---

## 14. Architectural Decisions Record

| # | Decision | Rationale |
|---|---|---|
| D1 | Canonical `<stem>.stt.json` is the sole authority | One complete container per recording; all other formats derived |
| D2 | Publisher is the sole generator of `stt-slim/1` | Avoids two implementations and `slim-hash` drift |
| D3 | `stt-hash` over uncompressed canonical bytes | Exact identity; comparable before any R2 call |
| D4 | R2 stores the canonical pack gzipped | Storage efficiency; hash remains uncompressed-based |
| D5 | Three-tier catalogue schema with flat kebab-case companion fields | Preserves the dense flat catalogue; companion fields visible but not human-editable |
| D6 | Catalogue and abstract index are separate artefacts | Different questions, different lifecycles; separate caching; independently regenerable |
| D7 | Abstract reconciliation chained after the catalogue crawl | Guarantees the index reflects a settled catalogue |
| D8 | No write when reconciliation finds no changes | Preserves ETag; avoids pointless churn |
| D9 | `transcribed` / `abstract` synthesized in the browser | Avoids CSV diff conflicts, metadata waste, and write-back |
| D10 | Audio-hash mismatch is a hard reject; loop flag and stale abstract are warnings | Distinguishes identity errors from quality advisories |
| D11 | Browser upload uses a multi-file picker with an explicit partner prompt | Browsers cannot discover sibling files; the prompt resolves the four pairing cases |
| D12 | Companion delete preserves the MP3; track delete removes companions too | Two distinct operations with distinct user intents |
| D13 | Companion delete is idempotent | Safe to retry; missing key is not an error |
| D14 | Partial success is reported explicitly, never as success | Honest status, with safe retry paths |
| D15 | Direct R2 access for all bulk operations | Avoids Render bandwidth and timeout limits |
| D16 | R2 operation first, catalogue write second | Storage is the source of truth; catalogue is derived |
| D17 | Exact byte-for-byte filename and case identity | No guessing, no normalisation, no silent resolution |
| D18 | Dedicated transcript endpoint; general download restricted to `.mp3` | Canonical packs are never signed to the browser |
| D19 | Abstract text merged at runtime, catalogue `abstract-hash` untouched | Keeps the machine-managed tier authoritative |
| D20 | Catalogue and abstracts fetched in parallel and merged before any caller sees them | Eliminates the startup race structurally |
| D21 | One coordination layer owns crawl execution; mid-crawl requests collapse into one extra pass on the same job ID | Refusing a mid-crawl request silently drops a change that postdates the crawl's R2 snapshot; a separate job ID would let a poller treat a superseded catalogue as final |
| D22 | Terminal job state is written only by the job runner, never by a single pass | A pass that will be superseded must never appear complete — the contract `bulk-delete` depends on |

---

## 15. Risks and Mitigations

| # | Risk | Status | Mitigation |
|---|---|---|---|
| R1 | Renderer bandwidth exceeded by media traffic | Mitigated | Direct R2 access from the CLI; slim artefacts for the browser |
| R2 | R2 metadata encoding issues with non-ASCII values | Mitigated | Existing RFC 2047 codec preserved exactly |
| R3 | Case or Unicode mismatch between local pack and R2 key | Mitigated | Exact-case index; mismatches reported, never guessed |
| R4 | Concurrent catalogue load/save has no compare-and-swap | Accepted | Crawl single-flight (R12) removes the concurrent-crawl case; individual hot-patches remain inherently racy and are repaired by the next crawl |
| R5 | Partial R2/catalogue failure | Mitigated | Explicit partial-success reporting; reconciliation converges; `fatalPartialRebuild` names the partial position |
| R6 | Abstract index becomes a second source of truth | Mitigated | Strictly derived; never independently editable |
| R7 | Signed URL exposes more than intended | Mitigated | Dedicated transcript endpoint; download restricted to `.mp3` |
| R8 | Browser local-storage pressure from two indexes | Open | Separate cache entries; measured against catalogue size; IndexedDB if the corpus grows materially |
| R9 | Loop-flagged transcript published with a warning only | Accepted | Warning surfaced in CLI and admin UI |
| R10 | Orphan companion objects after a failed deletion | Mitigated | `bulk-delete` verifies absence and exits non-zero |
| R11 | Companion deletion breaks catalogue consistency | Mitigated | All deletions flow through server-owned ordered paths |
| R12 | Manual `/api/start-crawl` and automatic regeneration can run concurrently | Mitigated (Step 5g) | Both entry points serialise through `requestCrawl`; a request arriving mid-crawl joins the live job and schedules exactly one collapsed re-run. **In-process lock** — valid for the single-instance Render deployment, not across multiple instances |
| R13 | `stt-hash` changes on any byte edit, including `updated_utc` | Accepted | Documented as exact identity, not semantic change detection |
| R14 | Browser cache serves a stale catalogue or abstract index | Mitigated | ETag revalidation; `catalog-updated` event; parallel merged cold start |
| R15 | Build failure leaves the previous deployment live | Mitigated | Documented; use a new route's 404 as a build-failure fingerprint |
| R16 | A crawl poller treats progress 100 as terminal while a re-run is pending | Mitigated | `finish` publishes 100 per pass and `runCrawlJob` resets it to 0 if a re-run follows, leaving a brief window. `PollCrawlStatus` keys on terminal **status**, never progress, and both callers were audited |
| R17 | Server restart mid-crawl strands a half-finished run | Mitigated | `ErrCrawlJobLost` is distinguished from failure. A crawl is idempotent, so one retrigger is safe and `bulk-delete` performs exactly one |
| R18 | Two crawls starting in the same clock tick share a job ID | Mitigated | IDs carry a per-process monotonic sequence: `crawl-<UnixNano>-<seq>` |

---

## 16. Operational Runbook

### 16.1 Publishing a transcript

**Single lecture (admin UI):** open the lecture in the metadata editor → Transcript panel → choose the `.stt.json` → Upload.

**Bulk (CLI):** place the renamed pack beside its MP3 in the source directory and run:

```powershell
go run ./cmd/bulk-upload -csv $env:BULK_CSV_FILE -root $env:BULK_MP3_DIR -list-issues   # dry run
go run ./cmd/bulk-upload -csv $env:BULK_CSV_FILE -root $env:BULK_MP3_DIR -apply -yes
```

### 16.2 Removing a transcript

**Single:** metadata editor → Transcript panel → Remove → confirm.

**Bulk:** `go run ./cmd/bulk-delete -csv $env:BULK_CSV_FILE -apply -yes` — and check the verification output.

### 16.3 Inspecting the published artefacts

```powershell
# Catalogue and abstract index (both gzip)
curl.exe -s -o abstracts.gz "https://labriideas-api.onrender.com/api/abstracts"
curl.exe -s -o catalog.gz   "https://labriideas-api.onrender.com/api/catalog"

# Decompress (PowerShell)
$bytes = [IO.File]::ReadAllBytes((Resolve-Path .\abstracts.gz))
%%MI0%%bytes, $false)
%%MI1%%ms, [IO.Compression.CompressionMode]::Decompress)
%%MI2%%gz, [Text.Encoding]::UTF8)
$json  = $rdr.ReadToEnd(); $rdr.Close(); $gz.Close(); $ms.Close()
($json | ConvertFrom-Json).abstracts | Format-Table filename, 'abstract-hash'
```

### 16.4 Local preview of a pack

```powershell
go run ./cmd/stt-preview -in "<stem>.stt.json" -out ".\out\preview"
```

Uses the real publication path, so a successful preview predicts publication success.

### 16.5 Recovering from an interrupted catalogue rebuild

**Symptoms:** a CLI run ends with `PARTIAL COMPLETION — deletions succeeded, catalogue rebuild did not`, or a client reports `server unreachable after N consecutive attempts`, or `crawl job no longer exists on the server`.

**What is and is not done.** The R2 deletes and their verification have already succeeded, and the delete handler hot-patched the catalogue. What is missing is the authoritative re-derive from R2 enumeration and the catalogue/abstracts verification that follows it.

**Recovery:**

```powershell
# 1. Restart the server (mandatory: go run . serves a fixed binary)
go run .

# 2. Trigger one rebuild and note the job ID
$token = "<your token>"
$r = curl.exe -s -X POST -H "Authorization: Bearer $token" `
       http://localhost:8080/api/start-crawl | ConvertFrom-Json
$r | ConvertTo-Json

# 3. Poll until status is "completed" or "failed"
curl.exe -s "http://localhost:8080/api/crawl-status?job_id=%%MI3%%r.job_id)" `
  -H "Authorization: Bearer $token"
```

A rebuild is always safe to repeat: it re-derives the catalogue from R2 and has no partial state to preserve. If the lecture's absence needs confirming, check both published artefacts:

```powershell
curl.exe -s -o cat.gz "http://localhost:8080/api/catalog"
curl.exe -s -o abs.gz "http://localhost:8080/api/abstracts"
# decompress and confirm the filename appears in neither
```

**What not to do:** do not re-run `bulk-delete` blindly to "finish" the job. Depending on how its plan is built, it may find nothing to delete and skip the rebuild entirely; trigger the crawl explicitly instead.

### 16.6 Interpreting crawl log lines

| Line | Meaning |
|---|---|
| `[ADMIN] Crawl started: job …` | A crawl genuinely began (manual) |
| `[crawl] joining job …` | A second request joined a live crawl; no second crawl started |
| `[crawl …] change arrived during the crawl …; re-running once to publish it` | The re-run collapse fired; the job will report two passes on one ID |
| `[crawl …] re-run requested during a failed pass …; deferring` | A pending re-run was deliberately not retried after a failure |
| `[ADMIN] Automatic catalog regeneration triggered` | The self-healing path ran |
| `Regeneration cooldown active (N minute window)` | Self-healing suppressed by the cooldown |
| `[reconcile] abstracts index up to date (no changes)` | No spurious index write |

---

## 17. Known Deferred Work

| Item | Notes |
|---|---|
| Queued-track abstracts | A track restored from `localStorage` does not carry its runtime `abstract` field, so the QueueDrawer cannot show abstract badges. The transcript page re-reads from the catalogue, so nothing is broken. |
| Offline transcript caching | The slim artefact is small enough to cache in OPFS alongside audio. Not implemented. |
| Search-result phrase highlighting | The matched phrase could be highlighted inside an abstract. Not implemented. |
| Multi-instance crawl coordination | The single-flight lock is in-process. If the API ever runs as more than one instance it would need a lease in R2 or a database. |
| `npm audit` advisories | Confined to build tooling. Resolve on a dedicated branch with a verified build; never with `--force`. |

*(Step 5g — crawl single-flight lock — was closed in v2.1; see §7.6 and §12.6.)*

---

## 18. Final State

Phase 1, Phase 2 and Step 5g are complete and verified end to end.

The system supports: producing a canonical STT pack; publishing it individually, in bulk, or paired with its audio; deleting it individually or with its track; finding lectures by transcript or abstract presence; searching abstract prose; reading an abstract inline; reading a full, accurately seekable transcript without interrupting playback; and rebuilding the catalogue with exactly one crawl in flight, with mid-crawl changes preserved and terminal state never misreported.

The most durable lessons were not about the feature itself, but about how the feature exposed latent weaknesses in the existing system:

1. **Verify by behaviour, not by inspection.** The bulk-delete verification caught the orphaned-companion defect on its first run; a code search had missed it because two similar handlers existed and only one had been updated.

2. **Make invalid states unreachable, not merely discouraged.** Fetching and merging the catalogue and abstract index *before* returning them removed the startup race entirely, rather than patching its symptoms with event handlers. The same principle underlies owning crawl execution in one place.

3. **Names should state intent.** `LoadIndex` / `LoadIndexNoTrigger` / `readIndex` made the cascade fix self-explanatory; `quiet` and case-only variations did not.

4. **A failed build looks like stale content.** When a deployment "doesn't show my feature", check the build log and probe a route that only exists in the new build.

5. **Boundary assumptions are worth naming.** `>=22.12.0` permitted a Node version that Astro rejected, because a constraint is not a selection.

6. **Tests that assert internal state and uniqueness find what manual runs cannot.** The `auto`-flag bug left the cooldown silently inoperative, and the job-ID collision overwrote registry entries — both invisible to a passing manual crawl and both found immediately by unit tests.

7. **Long-running operations need bounds, and their callers need a recovery path.** A poll without a deadline turns an outage into a hang; a fatal error on job loss turns a completed delete into an unreported success. Because a crawl is idempotent, a bounded retry converts both into a diagnostic plus recovery.
