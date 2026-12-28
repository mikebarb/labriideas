# L'Abri Ideas Library — Speech-to-Text & Transcript Integration

## Final Technical Document

| | |
|---|---|
| **Document** | L'Abri STT / Transcript Integration — Final Technical Document |
| **Version** | 2.2 (final, rev A) |
| **Status** | Implemented, verified, and hardened — Phase 1, Phase 2, Phase 3, the ETag/caching work, and the search-performance work complete |
| **Supersedes** | v1.0 (design-only, 2026-12-07); v2.0 (final, 2026-12-10); v2.1 (final, 2026-12-10, Step 5g); v2.2 rev 0 (2026-12-12) |
| **Retained** | `docs/stt-transcript-integration.md` (v2.1) remains in the repository as the prior revision |
| **Date** | 2026-12-12 |
| **Scope** | Go publisher backend, Cloudflare R2 storage, CLI tooling, Astro/Svelte admin UI, Astro/Svelte browser display, search and performance, offline transcript reading, service worker foundation, crawl orchestration |
| **Repositories** | `github.com/mikebarb/labriideas-publisher`, `github.com/mikebarb/labriideas`, `github.com/mikebarb/stt` |

---

## 0. Change Log

### 2.2 rev 0 → 2.2 rev A
Version → 2.2 (final, rev B), Supersedes gains v2.2 rev A (2026-12-12)

Adds the abstract match-count indicator, the search-input debounce, and the two-layer pool-derivation optimisation — plus the measurement methodology needed to verify them, which is recorded because it is not obvious and cost real time to establish.

| Section | Change |
|---|---|
| §1 | Executive summary extended with the performance work and its measured outcome |
| §2 | Architecture diagram gains `debounce.ts` and the pool-gating path |
| §11.8 | Phrase highlighting retained; match count cross-referenced |
| §11.14 | **New** — search-input debounce, the URL/dispatch split, and the pass-through semantics of `QUERY_DEBOUNCE_MS = 0` |
| §11.15 | **New** — pool derivation cost, lazy gating (L1), pool debounce (L2), and the measured effect |
| §11.16 | **New** — abstract match-count indicator: placement, gating rule, and accessible name |
| §12.10 | **New** — measurement methodology: dev vs minified build, Bottom-up grouping, activity categories vs function names, extension contamination |
| §12.11 | **New** — match-count accessibility record |
| §12.12 | **New** — pool-gating verification record |
| §14 | Added D34–D39 |
| §15 | Added R26–R28 |
| §16.8 | **New** — how to profile search without being misled by the toolchain |
| §17.3 | Virtualisation and capped initial render recorded as live candidates with trigger conditions |
| §19.1–19.3 | **New** — performance decisions consolidated |

### 2.2 rev A → 2.2 rev B

Adds the catalogue-driven STT bulk publication tool and the shared
bulk-helper package it required.

| Section | Change |
|---|---|
| §2 | Architecture diagram gains `cmd/bulk-upload-stt` and `pkg/bulk` |
| §8 | Shared helpers noted as extracted to `pkg/bulk` |
| §8.6 | **New** — `cmd/bulk-upload-stt`: inputs, classification, reviewed guard, exit codes |
| §12.3 | CLI verification record extended with the new tool |
| §14 | Added D40–D41 |
| §16.9 | **New** — runbook entry for catalogue-driven STT publication |
| §19.7 | **New** — bulk STT decisions consolidated |

### 2.1 → 2.2 rev 0

Phase 3 (browser companion affordances, offline transcript cache, service worker foundation), plus the catalogue/abstract ETag normalisation work. Retained here for completeness; §0 above records only the rev A additions.

---

## 1. Executive Summary

This project added a complete speech-to-text (STT) and transcript capability to the L'Abri Ideas Library, end to end, from the transcription tool's output through to the browser — and then made that capability *usable, dependable, and responsive*.

The central architectural decision is that **one complete container per recording is authoritative, and every other format is derived**. The canonical `<stem>.stt.json` pack produced by the STT tool is the single source of truth for a lecture's transcript. From it, the publisher derives a compact browser-facing artefact (`stt-slim/1`), a published catalogue state, and a published abstract index. Nothing else in the system is permitted to become a second authority.

At the time of writing:

- The canonical pack format is validated, hashed, projected, published, and deleted through dedicated server-owned paths.
- The catalogue has been extended from a two-tier schema to a **three-tier** schema, with a new machine-managed *companion tier* that no human-facing write path can touch.
- A consolidated abstract index exists as a separate, regenerable published artefact.
- Individual upload, bulk upload, individual deletion, and bulk deletion handle the full companion lifecycle, with verification that deletion actually converged.
- The admin UI can upload, replace, and remove transcripts, and can upload an MP3 and its transcript together.
- The browser can search abstract prose, display expandable abstracts with the matched phrase highlighted, and open a full transcript page with accurate click-to-seek — without interrupting playback.
- A unified transcript badge appears wherever a lecture is displayed, opens or closes the transcript view with a single click, and carries a **superscript match count** showing how many times the search phrase occurs in the abstract.
- Transcripts for queued lectures are **readable offline**, backed by an OPFS cache with a content-addressed key scheme, a garbage-collection sweep, and a manifest whose entries can only exist when the corresponding file does.
- A service worker provides an offline app shell, so offline navigation reaches the transcript page rather than dying at the document fetch.
- Catalogue and abstract revalidation uses `304 Not Modified`, transferring 4 bytes instead of 188 KB on a steady-state reload.
- Crawl execution is serialised through a single coordination layer: a manual rebuild and an automatic regeneration cannot run concurrently, requests arriving mid-crawl collapse into one extra pass, and no pass that will be superseded can appear complete to a poller.
- The search pipeline has been profiled and optimised: a **300 ms trailing-edge debounce** on the query input, **lazy gating** of option-list derivation, and a **400 ms pool debounce** mean that typing on the common path performs no pool derivation at all.

A recurring theme: several latent defects in the *pre-existing* publisher were found and fixed as a direct consequence of this work — an abstract-reconciliation cascade, a catalogue write that discarded companion state, a track-delete path that orphaned companion objects, a crawl whose terminal state could be written by a pass about to be superseded, a silently inoperative cooldown, a job-ID collision, a `buildTrack` function that stripped the companion fields, a cache sweep that recorded intent as fact, and a service worker that was never registered.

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
                    │            PUBLISHER (Go)                    │
                    │                                              │
                    │  pkg/stt        validate · hash · project    │
                    │  pkg/schema     three-tier catalogue schema  │
                    │  pkg/catalog    companion patches · guards   │
                    │  pkg/abstracts  published abstract index     │
                    │  pkg/storage    R2 access, gzip I/O          │
                    │  pkg/bulk       shared bulk-tool helpers     │
                    │  pkg/client     API client, crawl polling    │
                    │  cmd/bulk-upload     companion discovery     │
                    │  cmd/bulk-upload-stt catalogue-driven STT    │
                    │  cmd/bulk-delete     companion verification  │
                    │  cmd/stt-preview     local preview tool      │
                    │  main.go        API + ETag normalisation     │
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
                    │  etag.ts            │
                    │  gzip.ts            │
                    │  searchEngine.ts    │
                    │  rankedEngine.ts    │
                    │  highlight.ts       │
                    │  routeStore.ts      │
                    │  debounce.ts        │
                    │  slimStore.ts       │
                    │  slimClient.ts      │
                    │  opfsStore.ts       │
                    │  TrackCard.svelte   │
                    │  TranscriptBadge    │
                    │  TranscriptView     │
                    │  Player.svelte      │
                    └───────────┬─────────┘
                                │
                    ┌───────────▼─────────┐
                    │  LOCAL CACHE        │
                    │                     │
                    │  OPFS labri-cache   │  audio (MP3)
                    │  OPFS labri-slim    │  transcripts (gzip)
                    │  localStorage       │  catalogue, abstracts,
                    │                    │  queue, slim manifest
                    │  Service Worker     │  app shell, /transcript/
                    └─────────────────────┘
```

### 2.1 The two deployment topologies

| Tier | Platform | Role | Data path |
|---|---|---|---|
| Browser site | Cloudflare Pages | Astro + Svelte static site | Talks to Render API and R2 directly |
| Go API | Render (single instance) | Auth, metadata writes, crawl orchestration, signed URLs | Small control-plane traffic only |
| Storage | Cloudflare R2 | Media and derived JSON | Authoritative bytes |
| CLI | Local workstation | Bulk upload/delete, STT preview | Direct R2 access — never routes media through Render |

**Design rule:** media bytes and bulk metadata traffic never traverse Render. The CLI talks to R2 directly. Render handles only small, infrequent control-plane requests.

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
| `slim-hash` | SHA-256 of deterministic uncompressed slim JSON bytes | Verifies the derived artefact; also the OPFS cache key |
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

`publisher`: `TestETagNormalizationAndMatch` (8 cases: exact quoted, unquoted, weak, whitespace, mismatch, and three empty variants).

`publisher` (crawl coordination): see §12.6.

---

## 6. Server API

### 6.1 Read endpoints

| Endpoint | Returns | Notes |
|---|---|---|
| `GET /api/catalog` | Gzipped catalogue | ETag revalidation with `?version=`; `304` when current |
| `GET /api/abstracts` | Gzipped abstract index | Same contract as the catalogue |
| `GET /api/transcript?file=…` | Signed R2 URL to `<stem>.slim.json.gz` | Canonical packs are **never** signed |
| `GET /api/crawl-status?job_id=…` | Job status document | `404` when the job is unknown (server restarted) |
| `GET /api/schema/catalog` | Catalogue schema + checksum | Exposes the companion tier |

The catalogue and abstract index are **architecturally separate**: the catalogue answers *which lectures exist and what are their attributes*; the abstract index answers *what is the published abstract for each lecture*. The browser fetches and caches them separately, then combines them logically in the catalogue store.

### 6.2 ETag and version negotiation

Both published artefacts use the same contract:

1. R2's ETag is authoritative. It is quoted, per RFC 7232.
2. The client sends `?version=<token>`.
3. The server compares **normalized** forms and returns `304 Not Modified` when they match.

```go
// normalizeETag strips surrounding whitespace, any RFC 7232 weak prefix
// ("W/"), and surrounding double quotes so ETag equality is resilient across
// proxies, R2's quoted ETags, and clients that send unquoted hex tokens.
func normalizeETag(etag string) string { … }

// etagsMatch reports whether a client-supplied version token matches the
// authoritative R2 ETag. Rejects empty tokens so a blank version can never
// produce a false 304.
func etagsMatch(clientVersion, r2ETag string) bool { … }
```

The response header remains a spec-compliant quoted ETag. `Cache-Control: no-cache` is set on both endpoints so browsers and intermediate caches revalidate rather than heuristically caching a cold-start `?version=` response.

**Client side.** A shared `site/src/lib/etag.ts` normalizes on **both** read and write: values already in `localStorage` are normalized when read (so existing browsers transition seamlessly without a cache clear), and newly stored values are stored unquoted. The version is always sent as `encodeURIComponent(normalizeETag(stored))`.

**Measured effect:** steady-state reload transferred **4 bytes** per endpoint instead of 188 KB (catalogue) and 5.6 KB (abstracts).

### 6.3 Write endpoints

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

`already_running: true` means the caller has **joined** a crawl already in flight; `job_id` is that crawl's ID, and the caller polls `/api/crawl-status` with it as usual. The field is additive — existing parsers that read only `job_id` are unaffected.

Job IDs carry a per-process monotonic sequence. The sequence guarantees uniqueness within the process that owns the job registry; it resets on restart, and the timestamp prefix makes cross-restart collisions negligible, but IDs are **not** globally monotonic.

### 6.4 Authentication

Bearer tokens in `Authorization: Bearer <secret>`. Plaintext secrets are generated by `cmd/generate-token` and stored in `ADMIN_API_TOKENS`. The startup log reports:

```
Auth initialized: 2 password(s), 3 static token(s)
```

**Operational note:** development used local, machine-specific tokens generated by `cmd/generate-token`. They are separate from, and were never installed on, the staging or production servers, so no rotation is required. Keep the environments' token sets **disjoint** — never copy a development token into staging or production, or the separation collapses.

---

## 7. Abstract Index, Reconciliation, and Crawl Coordination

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

### 7.6 Crawl single-flight coordination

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

**Cooldown semantics.** `lastAutoCrawl` is stamped only for **automatic** runs, and on failure as well as success. It is **not** stamped for manual runs, because a manual crawl is an operator action and the next automatic trigger after it is genuine.

**Test seam.** `crawlWorkerFunc` is a package-level variable initialised to `startCrawlWorker`, so tests can substitute a deterministic stub and exercise the coordination rules without R2, without a server, and without timing dependence on a real crawl.

**Scope.** In-process `sync.Mutex`. Valid for a single-instance Render deployment. Across multiple instances it stops being a guarantee and would require a lease in R2 or a database — recorded as R12.

---

## 8. CLI Tooling
The three bulk tools (`bulk-upload`, `bulk-upload-stt`, `bulk-delete`)
share their R2 wiring, catalogue loader, schema check, companion
publisher, and run-log plumbing through `pkg/bulk`. The helpers were
extracted from `bulk-upload` when the STT tool was added, so there is
one implementation of each contract rather than a copy per command.
`bulk-upload` calls them through one-line wrappers and its behaviour is
unchanged.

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

Both produce explicit errors rather than an indefinite hang.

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

One retrigger is safe because a crawl is idempotent: it re-derives the catalogue from R2 enumeration and has no partial state to preserve.

Every rebuild-failure exit in `bulk-delete` goes through a single `fatalPartialRebuild` helper which states the partial position explicitly: the R2 deletes and their verification have already succeeded, and the delete handler has already hot-patched the catalogue, so what is missing is only the authoritative re-derive and the verification blocks.

### 8.5 `scripts/rename-packs.ps1`

The STT tool originally wrote packs as `<stem>_small.en-q5_1.stt.json`. The publisher requires `<stem>.stt.json`, derived from the target MP3 stem.

The script:
- selects **only** `*.stt.json` files — no other file in the directory is touched;
- derives the correct name from the pack's own `source.file` field (authoritative, model-agnostic);
- refuses to guess: invalid JSON, missing `source.file`, non-`.mp3` source, target collision, and pre-existing target are all reported as *skipped* with a reason;
- is **dry-run by default**; `-Apply` performs the renames.

**Lesson learned (Windows/PowerShell):** the first draft used Unicode em-dashes and smart quotes. PowerShell 5.1 reads a UTF-8-without-BOM file as Windows-1252, which corrupted the quote characters and broke parsing with a misleading error (`The term 's' is not recognized`). The fix was to make the script **pure ASCII** and save it as **UTF-8 with BOM**.

### 8.6 `cmd/bulk-upload-stt` — catalogue-driven STT publication

`bulk-upload` takes a CSV as the authority on what may be published.
`bulk-upload-stt` takes the **catalogue** instead: the candidate set is
every `*.stt.json` in `-stt-dir` whose target `<stem>.mp3` the
catalogue already knows. It exists for the workflow where transcripts
are produced in bulk for an existing library and no spreadsheet lists
them.

**Abstract-less packs.** A pack whose `summary` is absent, or whose
abstract is empty, publishes the slim object with an empty
`abstract-hash`, clears any stale abstract-index entry for the track,
and records `stt-reviewed: "false"` — a missing review flag is never
read as reviewed. The transcript is readable in the app and the badge
shows the transcript-only icon. First confirmed against live data with
`bulk-upload-stt`.

**Inputs:**

| Flag | Env | Meaning |
|---|---|---|
| `-stt-dir` | `STT_DIR` | **Required.** Directory holding canonical `*.stt.json` packs |
| `-apply` | — | Perform writes; default is dry run |
| `-yes` | — | Skip the confirmation prompt with `-apply` |
| `-force-reviewed` | — | Also replace packs whose published copy is marked reviewed |
| `-limit N` | — | Process at most N candidates (0 = all) |
| `-api`, `-skip-schema-check` | — | Server base URL for the schema checksum check |
| `-log-dir` | `BULK_LOG_DIR` | Run-log directory; `''` disables logging |

**No crawl.** The tool reads and writes R2 directly and never calls the
API, matching `bulk-upload`: the CLI cannot start a crawl, and
regeneration is left to the server.

**Classification.** The catalogue lookup runs **before** validation, so
a pack for an unknown lecture is reported cheaply and a malformed pack
for a known lecture is reported as `REJECTED` rather than silently
comparing an unusable hash.

| Class | Condition | Action |
|---|---|---|
| `NEW` | Catalogue `stt-hash` empty | Upload |
| `UPDATE` | Catalogue `stt-hash` differs | Upload |
| `SKIP` | Equal hashes | None |
| `REVIEWED` | Differs **and** published `stt-reviewed == "true"` **and** no `-force-reviewed` | None |
| `NOT IN CATALOGUE` | No catalogue entry for `<stem>.mp3` | None — report only |
| `REJECTED` | Validation failure (schema, stem mismatch, audio-hash mismatch, malformed pack) | None |

**"Different", not "newer".** No timestamp is consulted. The pack's
`updated_utc` and R2's `LastModified` are two unrelated clocks: copying
the directory makes every pack look newer and would re-upload the whole
set. The `stt-hash` inequality is exact, clock-independent, and already
the skip rule of the CSV tool. One consequence follows from `stt-hash`'s
exact-identity semantics (R13): a re-run of the STT tool that changes
only `updated_utc` is classified `UPDATE`, because the bytes genuinely
differ.

**The reviewed guard.** A published transcript marked `stt-reviewed`
represents a human's sign-off. Replacing it from disk would silently
clear that state, so a differing pack over a reviewed copy is skipped by
default and reported with the override named: *use `-force-reviewed` to
replace*.

**Apply order per track**, mirroring `bulk-upload`:

1. PUT `<stem>.stt.json.gz` and `<stem>.slim.json.gz`.
2. Write the four companion fields to the MP3's R2 metadata.
3. Collect the catalogue patch and the abstract upsert/remove.

Then **one** catalogue write and **one** abstract-index write for the
whole run. The tool never creates a track, uploads an MP3, modifies human
metadata, or deletes a transcript. A failure after step 1 leaves
companion objects at fixed keys that a re-run overwrites idempotently —
the same policy as the CSV tool.

**Exit codes:**

| Code | Meaning |
|---|---|
| 0 | Clean |
| 1 | Completed, but some packs were `REJECTED` or `REVIEWED` (data problems) |
| 2 | Completed, but some failed at runtime |
| 3 | Both |

`NOT IN CATALOGUE` does **not** affect the exit code: an unknown
lecture is a reportable fact, not a data error.

**Unit tests** (`cmd/bulk-upload-stt/main_test.go`) cover the pure
classification functions — `deriveTrackName`, `decideOutcome`,
`nearMissCatalogueName`, `classifyPack` (unknown and case-mismatch
paths), and `exitCode` — without constructing a valid pack or touching
R2.

**Plan output:**

```
STT dir:  C:\Users\Barbara\labri_audio_files\stt\finalised
Catalogue: 2036 tracks, 6 with a published transcript
STT dir contains 111 .stt.json file(s)

  ___850  UPDATE   __I Delight To Do Thy Will__ - Francis Schaeffer___850.mp3
             stt   da3a3a63 → 9f21c4de
             slim  6aaa9b89 → 5b3e0f11
  ___1897 NEW      __The Fellowship of The Ring__ ... - Denis & Margie Haack___1897.mp3
             stt   3bee19fd   slim  f57000b6   abstract 139612b9
  ___13   NOT IN CATALOGUE   (no "…___13.mp3" in the catalogue)

=== STT DIFFING RESULTS ===
🟢 NEW:                  2
🟡 CHANGED:              1
⚪ UNCHANGED:            84
🔒 REVIEWED (skipped):   1
🔵 NOT IN CATALOGUE:     3
❌ REJECTED:             1
```

---

## 9. Defects Found and Fixed During Implementation

All were latent issues in the pre-existing publisher or site that became visible once the feature and its tests exercised the relevant paths.

### 9.1 `deleteTrackHandler` did not delete companion objects

**Symptom:** deleting a track removed the MP3, the catalogue entry, and the abstract entry — but left `<stem>.stt.json.gz` and `<stem>.slim.json.gz` orphaned in R2.

**Root cause:** there were **two** delete handlers — `deleteSTTHandler` (`/api/delete-stt`, companion-only) and `deleteTrackHandler` (`/api/delete-track`, full deletion) — and only the former had been extended. A code search for "companion delete" matched the wrong function and gave a false sense of coverage.

**Fix:** `deleteTrackHandler` now performs the full ordered sequence:

1. Delete `<stem>.mp3` — hard failure, nothing else runs.
2. Delete `<stem>.stt.json.gz` — idempotent.
3. Delete `<stem>.slim.json.gz` — idempotent.
4. Remove the catalogue entry.
5. Remove the abstract-index entry.

Any failure after step 1 is reported as `status: "partial"` with a detail string — never a false `success`.

**Lesson:** verify by *behaviour*, not by grep.

### 9.2 Abstract reconciliation cascade

Described in §7.4.

### 9.3 Crawl-status race

Described in §7.5.

### 9.4 Stale-binary deployment trap

Repeatedly during development, a server change appeared not to take effect. The cause was always the same: `go run .` compiles once at start, and the running process continued serving the previously compiled binary. **A restart is mandatory after every server-side change.** The same applies to the site: `npm run preview` serves the last `npm run build`, so a source edit without a rebuild tests the previous bytes. This produced two misleading test runs during Phase 3.

### 9.5 Duplicate `<MetadataForm>` panel in `MetadataEditor.svelte`

The metadata editor rendered two scrollable panels with the same form. One instance was removed. Related: companion fields appeared as *editable* inputs in the metadata form, duplicating the read-only Transcript panel. Fixed by extending `hiddenFields` to include the companion tier and the runtime `abstract` field.

### 9.6 Crawl coordination defects

**Concurrent crawl execution.** `startCrawlHandler` spawned its worker directly and never set `crawlActive`. Fixed by routing both entry points through `requestCrawl`, with mid-crawl requests collapsing into one extra pass on the same job ID.

Two further defects surfaced **while writing the tests**:

**`auto` passed as `false` on the automatic path.** `maybeTriggerRegeneration` called `startCrawlLocked(..., false)`, so `runCrawlJob` never stamped `lastAutoCrawl` for automatic runs and the cooldown was silently inoperative. Caught by `TestCooldownStampedForAutoOnly`.

**Job ID collision within one clock tick.** IDs were `crawl-<UnixNano>`. Windows clock resolution is coarse, so two crawls starting in the same tick produced identical IDs; `jobRegistry.Store` then overwrote the first job's entry. Fixed with a monotonic counter: `crawl-<UnixNano>-<seq>`.

**`PollCrawlStatus` had no bound.** A failed request retried forever. A 30-minute deadline and a 30-consecutive-error cap now turn both into explicit errors. Separately, `ErrCrawlJobLost` was fatal in `bulk-delete` even though the R2 deletions had already succeeded; it now retriggers the crawl once.

### 9.7 `buildTrack.ts` stripped the companion fields

**Symptom:** the transcript badge never appeared in the queue drawer or the player, and background slim caching silently skipped on play and queue.

**Root cause:** `buildTrack(item)` constructed a fresh object copying only `id`, `filename`, `hash`, `title`, `speaker`, and `metadata`. The four machine-managed companion fields were dropped before `play-track` or `add-to-queue` ever reached `Player`.

**Fix:** `buildTrack` now carries `stt-hash`, `slim-hash`, `abstract-hash`, and `stt-reviewed` through untouched, deliberately preserving `undefined` versus `""` rather than coercing with `?? ''`.

**Lesson:** one omission in a shared constructor can silently disable three unrelated features at once.

### 9.8 The cache sweep recorded intent as fact

**Symptom:** a lecture queued while offline appeared in the slim manifest with a hash, but no corresponding file existed on disk.

**Root cause:** `pruneSlimCache` wrote a manifest entry for the *expected* hash without checking whether the file was present. The `''` case fell through to the manifest via `||`, so a deleted transcript's cached file was retained, and an uncached-but-intended hash was recorded as if cached.

**Fix:** the directory listing is taken **first**, and a manifest entry is written only for a file that exists. Three cases are now handled by one rule: removed from queue, replaced by a newer hash, and unnamed orphans.

**The invariant, stated plainly:** *a manifest entry exists only for a file present on disk.*

### 9.9 `backgroundRevalidate` had an empty body

**Symptom:** after an admin transcript upload, the badge did not appear and no `catalog-updated` event fired — even with the `refreshCatalog()` change in place.

**Root cause:** the shared single-flight rewrite of `backgroundRevalidate` had been applied with the revalidation body replaced by a placeholder comment. The function resolved immediately without fetching, without writing the cache, and without dispatching.

**Fix:** the function was restored in full. This is recorded because it is a failure mode specific to refactoring-by-patch: a placeholder left in a critical path is invisible to the type checker and only observable by behaviour.

**Lesson:** never ship a placeholder inside a function that other code awaits. If a body is deferred, the function should throw rather than resolve successfully.

### 9.10 A client-side guard read an immutable prop

The "identical pack" guard in `MetadataEditor` compared the selected pack's hash against `track['stt-hash']` — the prop captured when the editor opened. After a write the prop still showed the pre-write value, so an unchanged pack could be re-uploaded repeatedly.

**Fix:** the guard reads the **live catalogue** (`window.__LABRI_CATALOG__`), falling back to the local companion copy, then the prop. A durable server-side equivalent is recorded as an open item in §17.3.

---

## 10. Admin UI (Phase 1)

### 10.1 `MetadataEditor.svelte`

The editor shows a dedicated **Transcript** panel:

- read-only display of `stt-hash`, `slim-hash`, abstract presence, and review state;
- file picker to upload or replace a `.stt.json` pack;
- **Remove** button with explicit confirmation that the MP3 and descriptive metadata are preserved;
- clear success / error messaging;
- companion fields and the runtime `abstract` field are excluded from the metadata save payload and are not editable.

**Identical-pack guard:** selecting a pack whose SHA-256 equals the published `stt-hash` is detected in the browser (Web Crypto `crypto.subtle`) and reported as:

```
⚠️ "...stt.json" is identical to the transcript already published for "...mp3" (unchanged) — nothing to upload.
```
**Abstract-less transcript.** When `abstract-hash` is empty the panel
shows `Abstract: none` and `Review: Unreviewed` — the empty hash renders
as "none" rather than blank, and `stt-reviewed: "false"` renders as
"Unreviewed", so a transcript without an abstract is visibly distinct
from a track with no transcript at all (whose companion rows are blank).
Verified against live data: the transcript remains readable in the app
and the badge shows the transcript-only (`ScrollText`) icon.


### 10.2 Live catalogue refresh after an admin write

**The problem.** An admin write patches `catalog.json.gz` and `abstracts.json.gz` in R2, but nothing tells the browser. Its cached copy keeps reporting the old `slim-hash`, so the transcript badge renders nothing and the offline slim is never fetched. A page reload fixed it because mount refetches — but a reload is a poor substitute for a UI that should just update.

**The fix.** `catalogStore.ts` gained an exported `refreshCatalog()`:

```ts
export async function refreshCatalog(): Promise<void> {
  // Wait out a revalidation that began before this call, so ours cannot be
  // collapsed into a response that predates the write.
  if (revalidationInFlight) {
    await revalidationInFlight.catch(() => undefined);
  }
  await backgroundRevalidate();
}
```

`backgroundRevalidate` was converted from a bail-out single-flight (a boolean) to a **shared** one (a promise), so concurrent callers join one in-flight revalidation rather than resolving immediately with nothing done.

Both write paths await it:

- `MetadataEditor.svelte` — transcript upload and STT Remove.
- `UploadManager.svelte` — inside `refreshLocalCatalog()`, which covers the stt-only, mp3-only, and pair modes.

**Ordering rule:** the refresh runs **after** the server confirms the write. Refreshing while the write is still in flight re-reads the pre-write state and re-establishes the same stale value.

**Verified behaviour:** uploading a transcript dispatches `catalog-updated` and the badge appears with no reload; removing one dispatches it and the badge disappears with no reload.

### 10.3 `UploadManager.svelte`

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

## 11. Browser Integration (Phase 2 and Phase 3)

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

**Why these are synthesized rather than stored:** writing `transcribed` / `abstract` into R2 `keywords` would (a) create a CSV diff conflict on every export; (b) waste metadata budget on derived facts; and (c) risk being written back by a later admin save. `searchKeywords()` returns a **new array** and never mutates `track.keywords`.

**`rankedEngine.ts`** — Fuse-based ranked search with optional abstract participation. Weights shift when abstracts are enabled. An **exact-substring pass** over abstracts guarantees that a phrase the user actually typed is always found, even where Fuse's 0.3 threshold would not surface it inside a 2,000-character abstract.

**`searchEngine.ts`** — the V3 multi-filter pipeline. `_applyConstraints` is the hard gate; `rankedSearch` only reorders within the gate's output. The gate's query test is:

```ts
const haystack = [title, filename, speaker, ...cats, ...kws,
                  ...(params.includeAbstract ? [track.abstract || ''] : [])]
                   .join(' ').toLowerCase();
return haystack.includes(q);
```

That is **phrase-substring matching**, not token AND-ing, and it has consequences recorded in §11.8.

### 11.2 `catalogStore.ts` + `abstractStore.ts` + `etag.ts`

The catalogue and abstract index are cached and revalidated **separately** — each with its own version token, its own `localStorage` keys, and its own background revalidation — then merged in the browser.

Shared gzip/base64 helpers were extracted to `site/src/lib/gzip.ts` so both stores use an identical decompression pipeline without a circular import.

**The merge is non-destructive:** the catalogue's machine-managed `abstract-hash` is never modified; only the runtime `abstract` property is added.

**Startup race condition (found in testing).** The first implementation fetched the catalogue and abstract index independently and merged them afterwards. On reload, `SearchResults3` could receive the un-merged catalogue — before abstracts arrived — and then hold that stale array forever.

**The fix** was structural: `getCachedCatalog()` reads the catalogue and the abstracts index **from local cache in parallel** and merges them **before returning tracks to any caller**. A cold start fetches both in parallel.

**Live update.** When background revalidation discovers a new catalogue or a new abstract index, the store re-merges and dispatches a `catalog-updated` event. `SearchResults3`, `SearchFilter3`, and `Player` subscribe.

### 11.3 Search3

- An **Abstract** toggle adds the published abstract text to matching. Persisted in the URL as `abs=1`.
- The keyword pool includes `transcribed` and `abstract`.
- The constraint matcher includes the abstract in its haystack **only** when the toggle is on.

### 11.4 `TrackCard.svelte`

- A unified **transcript badge** in the header, derived from the machine-managed tier.
- The published abstract displayed in the expanded panel, as a **full-width block beneath** the metadata row. (The abstract was initially placed as a third child of the metadata flex row, which squeezed the keyword column to a sliver and made the chips wrap vertically; the row now holds only category/keywords and actions.)
- A transcript link, rendered as a real `<a>` so Astro's `ClientRouter` performs a soft navigation.

### 11.5 `TranscriptBadge.svelte` — the unified companion marker

One shared component, four placements:

| Placement | Rationale |
|---|---|
| `TrackCard.svelte` header | Where the user sees what a lecture has |
| `QueueDrawer.svelte` row header | Where the user sees what is queued |
| `Player.svelte` desktop bar | The currently-playing lecture |
| `Player.svelte` mobile pill + expanded view | Same, on mobile |

**Two appearances, driven by two catalogue fields:**

| State | Condition | Icon |
|---|---|---|
| Abstract and transcript | `abstract-hash` non-empty | `FileText` |
| Transcript only | `slim-hash` non-empty, `abstract-hash` empty | `ScrollText` |
| Neither | both empty | *(not rendered)* |

The icon badge relies on an invariant that holds by construction: **publishing a companion always writes both objects and sets both hashes**, while a pack with an empty abstract publishes the slim alone. So an abstract can only exist if a transcript exists — which is why one badge can encode two states.

**Open/close toggle.** Clicking the badge opens the transcript; clicking it again closes it and returns to the page the user came from. The active state is shown by a **diagonal slash** drawn over the icon, with a subtle ring.

**Navigation contract.** The badge is a plain `<a href>` with **no** `stopPropagation` and no `preventDefault`, so Astro's `ClientRouter` intercepts it and the persisted `<Player>` keeps playing. Where a parent row has its own click handler (the queue drawer), the row handler ignores clicks originating inside an anchor:

```ts
onclick={(e) => {
  if ((e.target as HTMLElement).closest('a')) return;
  (e.currentTarget as HTMLElement).focus();
  playTrack(track);
}}
```

This is preferable to `stopPropagation` on the badge, because stopping propagation would also prevent Astro's `document`-level delegated listener from seeing the click — forcing a native navigation and destroying playback.

**`routeStore.ts`** tracks the current transcript file and the last non-transcript URL, so a closed transcript returns to the exact search page (with its query parameters intact) rather than to the site root. It listens for `astro:page-load` and `popstate`.

**Match count.** The badge also carries an optional superscript count; see §11.17.

### 11.6 Transcript page

`site/src/pages/transcript.astro` + `site/src/components/TranscriptView.svelte`.

One static route with the filename in the query string, because lectures are added dynamically and cannot have per-lecture static routes.

Flow:
1. Read `?file=` from the URL.
2. Look up the catalogue entry for descriptive metadata.
3. **Authoritative removal check:** if the catalogue knows the lecture and its `slim-hash` is empty, no transcript is published — refuse to serve a cached copy.
4. Consult the OPFS cache.
5. On a miss, request a signed URL from `/api/transcript`, fetch and decompress the slim artefact **directly from R2**, and validate `schema === "stt-slim/1"`.

The canonical pack never reaches the browser.

**Active-block highlighting:** the block containing the current playback position is highlighted, and only when this lecture is the one playing.

**Click-to-seek:** clicking a block dispatches `play-track-at`, handled by the Player in three cases — already-active (seek in place), in-queue (seed the resume slot), or streaming detour (load then seek).

### 11.7 Transcript autofocus

When the transcript page is opened **while that lecture is actively playing**, the page scrolls once to the block matching the current playback position.

**Scope and timing:**
- **One-shot per page load.** Deliberately *not* a continuous `$effect` on `activeBlockIndex`, which would yank the page back on every minute boundary and make reading ahead impossible.
- **Only when audio is playing this lecture**; otherwise the page opens at the top, as before.
- `behavior: 'auto'` rather than `'smooth'` — a transition or scroll restoration can cancel a smooth animation mid-flight.
- Retried across a short window (animation frame, 120 ms, 350 ms) because Astro's `ClientRouter` performs scroll restoration *after* the island hydrates. Any manual scroll cancels the remaining attempts.
- Per-block element refs (`bind:this`) are used rather than a `data-` attribute query, because a missing or renamed attribute makes `querySelector` return `null` and the autofocus fails silently, with no diagnostic anywhere.

### 11.8 Phrase highlighting in the expanded abstract

**Scope:** the expanded abstract panel in `TrackCard` only. Not the collapsed results, and not a snippet.

**Consistency requirement.** The highlight must mirror the gate in `searchEngine._applyConstraints`, which admits a track only when the whole trimmed query appears as a **contiguous, case-insensitive substring** of its haystack. That is phrase matching, not token AND-ing. Highlighting individual words, or stemming, would mark text the engine never counted and miss text it did. Results are also a strict subset of the gate's output — `rankedSearch` builds its docs from the already-filtered list — so the gate is the sole authority on whether a track matched.

**Implementation.** `site/src/lib/highlight.ts` splits the abstract into `{ text, hit }` segments using a case-insensitive `RegExp` over the original string, with metacharacters escaped. The segments are rendered with `{#each}` inside the existing `<p>`:

- **No `{@html}`.** Abstract content renders as text nodes and can never become markup.
- `whitespace-pre-line` still applies, because the segments are the `<p>`'s own text children.
- `<mark>` is the semantically correct element.
- The tags are deliberately written on one line — a newline between the `{#if}` branches would become a text node and inject stray spaces mid-abstract.

**The highlight is applied regardless of the Abstract toggle.** If the toggle is off, the abstract cannot be *why* the track matched, so a phrase occurrence in the prose is still useful to the reader; tying the highlight to the toggle would make it appear and disappear on an unrelated control.

**Plumbing** is an explicit optional prop, `highlightPhrase`, threaded through `SearchResults3` → `SearchResultsDisplay` → `TrackCardGroup` → `TrackCard`. It is optional with a `''` default at every hop because `RankedSearch.svelte` also renders `SearchResultsDisplay` and passes no query — that page's results render unhighlighted, which is correct.

The phrase is derived **once** in `SearchResults3` (`$derived(query.trim())`), so each card does not re-trim or re-tokenise independently. Segment construction happens inside the `{#if expanded}` block via `{@const}`, so the ~2,036 collapsed cards never run the regex.

### 11.9 Player — `play-track-at`

A new window event was added to `Player.svelte`. The existing `play-track` event could not be reused because `playTrack()` CASE 1 **toggles** playback and CASE 2 uses the queued copy's own position slot. A transcript link needs an explicit seek target, so it gets an explicit event.

### 11.10 Continuous playback across navigation

`LabriLayout.astro` uses Astro's `<ClientRouter />` with `<div transition:persist="audio-player">`, which keeps the `<Player>` — and therefore the `<audio>` element — alive across navigations.

**First attempt failed.** The transcript link initially used `window.location.assign(url)`, which forces a native hard reload and destroys the audio element.

**Second attempt also failed.** An `<a>` tag with `onclick={(e) => e.stopPropagation()}` — Astro's `ClientRouter` intercepts clicks with a delegated listener on `document`, so stopping propagation prevented the router from seeing the click and the browser performed a native navigation again.

**Correct fix:** a plain `<a href>` with **no** `stopPropagation`, so the click bubbles to `document` and the router performs a soft transition while the persisted player keeps playing. A welcome side effect: Ctrl+click and right-click now work as normal links.

### 11.11 Offline transcript cache

**Storage layout.** Two separate OPFS directories:

| | Audio | Transcript |
|---|---|---|
| R2 object | `<stem>.mp3` | `<stem>.slim.json.gz` |
| Stored bytes | as served (MP3) | as served (gzip) |
| Cache key | `hash` (ETag) | `slim-hash` (SHA-256 of uncompressed slim JSON) |
| OPFS directory | `labri-cache` | `labri-slim` |
| File name | `<hash>` | `<hash>.slim.gz` |
| Fetch | `/api/download` → signed URL | `/api/transcript` → signed URL |
| Removed by | `removeFromQueue` | `removeFromQueue` + the GC sweep |

**Why gzip is stored as-is.** The published object is already `.slim.json.gz`; the bytes that arrive over the network *are* gzip. Caching them unchanged costs no extra compression CPU, is smaller on disk, and makes the slim cache a true parallel of the MP3 cache — both store exactly what the server serves. Decompression on read is one `DecompressionStream` pass.

**Why the key is content-addressed.** Keying by filename would create a staleness hole: replacing a transcript rewrites the R2 object while the local file keeps the old bytes under the same name. A content-addressed key makes that impossible — a changed transcript has a different hash, so the old entry is never read again.

**The manifest.** `localStorage` key `labri_slim_manifest` maps filename → hash. One entry per cached transcript: a filename plus 64 hex characters, roughly 4 KB for 30 lectures.

**Retention set:** **queue ∪ currently-playing track**. Including the currently-playing track means a transcript stays available after the queue is cleared, and covers the "streaming detour" case where a track is playing without being queued.

**Garbage collection.** `pruneSlimCache(wanted)` runs on mount, on queue removal, and on `catalog-updated`. It lists the directory first and keeps a file only if it is both wanted and present. Three cases are handled by one rule: removed from the queue, replaced by a newer hash, and unnamed orphans.

**The invariant:** *a manifest entry exists only for a file present on disk.*

**The `''` / `undefined` distinction.** The retention map distinguishes three states per lecture:

| Value | Meaning | Behaviour |
|---|---|---|
| a hash string | the current transcript | keep the file |
| `''` | the catalogue authoritatively says no transcript | purge any cached copy |
| `undefined` | the hash is not known yet | fall back to the manifest |

Conflating `''` with `undefined` is a real bug: it keeps a deleted transcript's bytes on disk forever, and purges valid transcripts for lectures whose catalogue entry has not yet synced.

**Reconnect retry.** An `online` listener re-runs the sync, so a lecture queued while offline has its slim fetched once connectivity returns — without a reload.

### 11.12 Service worker — offline app shell

**Why it was needed.** Astro's `ClientRouter` performs soft navigation by *fetching* the target page's HTML. Offline, that fetch fails at the document level, before the page's own JavaScript runs — and therefore before `TranscriptView` can consult the OPFS cache. The symptom was a browser error page (`chrome-error://chromewebdata/`), not an application message. No amount of client-side caching fixes that; the shell must be cached.

**The worker.** `site/public/sw.js` was rewritten (not patched — it had never run, so there was no behaviour to preserve and its own header comment contradicted its code). Its structure:

| Section | Responsibility |
|---|---|
| CONFIG | Everything that changes as the app grows: fallback, shell routes, ignore patterns, asset rules |
| Cache keys | Derived from CONFIG — `shellKey(pathname)` collapses `/transcript` and `/transcript/` to one entry |
| Strategies | `cacheFirst`, `staleWhileRevalidate` — generic, one job each |
| Lifecycle | `install` (precache), `activate` (delete old caches) |
| Router | A short table mapping request kind to strategy |

**Pathname-keyed shells.** `/transcript?file=A` and `/transcript?file=B` are byte-identical static documents; only the runtime reads the query. The original full-URL keying stored one entry per lecture and missed on every other lecture offline.

**Precache.** The fallback and the shell documents are precached at install, together with the hashed chunks the shell HTML references. The chunk list is scraped from the HTML with a regex — **a documented limitation**: modules imported lazily at runtime are not enumerated. In practice every chunk needed to render a transcript is already cached by the time a user has opened one online, so the only gap is a first-ever-visit-then-offline cold start.

**Exclusions.** `/api/*`, audio extensions, and **all cross-origin requests** are never intercepted. The cross-origin exclusion is load-bearing rather than tidy: R2 signed URLs carry a rotating signature, so caching them by URL would add an entry on every fetch and grow without bound, and the slims would be duplicated in the worker as well as in OPFS.

**Registration** is a small script in `LabriLayout.astro`, PROD-gated so the Vite dev server's HMR is never shadowed. `npm run preview` serves the real build on localhost, which is where offline behaviour must be tested.

**`offline.html`** was corrected: it no longer claims that search works offline, and it offers both a "Go back" button and a "Reload the library" link, because `history.back()` is inert on a first navigation.

### 11.13 Catalogue and abstract ETag normalisation

Described in §6.2. Client-side, a shared `etag.ts` normalizes on read and write; server-side, `normalizeETag` and `etagsMatch` compare normalized forms so that quoted, unquoted, and weak forms all match. `Cache-Control: no-cache` is set on both endpoints.

**Measured result:** a steady-state reload transfers **4 bytes** per endpoint, instead of 188 KB and 5.6 KB.

### 11.14 Search-input debounce

**The problem.** Every keystroke in the main search field called `publishState()`, which did two things: wrote the URL, and dispatched `search3-updated`. The dispatch is the expensive half — it makes `SearchResults3` re-run the constraint gate over ~2,036 tracks, re-rank with Fuse, and re-render every matching result card (including each card's abstract match scan). A six-character query did that **six times**.

**The design — split the two halves.**

```ts
/** Writes the current filter state to the address bar. Cheap; always sync. */
function writeUrl(): void { … }

/** Tells SearchResults3 (and any other listener) to recompute. Expensive. */
function dispatchUpdated(): void { … }
```

`publishState()` (used by every discrete control) calls both immediately. `publishQueryDebounced()` calls `writeUrl()` synchronously and schedules `dispatchUpdated()` through the debouncer.

**Why the URL stays synchronous.** It is cheap, it was already per-keystroke behaviour, and it means the query is never lost from the address bar if the user navigates away before the timer fires — a soft `ClientRouter` navigation unmounts the component and cancels the pending dispatch. The URL is the durable record; the dispatch is the expensive, disposable one.

**Only the text query is debounced.** Filter popover clicks, the Abstract toggle, and Clear all are discrete, deliberate actions; an unexplained 300 ms lag after a checkbox reads as a broken control. `publishState()` cancels any pending query dispatch before publishing, so a filter click never produces a duplicate search.

**The debounce.** `site/src/lib/debounce.ts`:

```ts
export interface Debounced {
  call: () => void;
  flush: () => void;
  cancel: () => void;
  isPending: () => boolean;
}

export function debounce(fn: () => void, waitMs: number): Debounced { … }
```

**The delay: 300 ms.** 150 ms fires mid-word for a competent typist; 500 ms feels sluggish for a filter that is entirely local. 300 ms is the standard type-ahead figure (Algolia publish it for autocomplete): long enough to collapse the gap between keystrokes within a word, short enough to feel immediate when the typist pauses between words.

**Pass-through semantics.** `waitMs <= 0` **disables** debouncing: the call runs synchronously, immediately. This is deliberately **not** implemented as `setTimeout(fn, 0)`. A zero-delay timer is still a macrotask, which produces an awkward hybrid — one call per keystroke, except when several input events share a task (paste, programmatic dispatch), where they collapse into one. A pass-through has no such ambiguity: `call` means *called*. In pass-through mode `isPending()` returns `false`, which makes the Enter-key flush guard correctly no-op rather than firing a redundant second search.

**Enter key.** Pressing Enter flushes the pending dispatch, so a deliberate submit does not wait out the timer. The guard `debouncedDispatch.isPending()` prevents a no-op Enter from triggering a redundant full search.

### 11.15 Option-list derivation — lazy gating and pool debounce

**The problem.** Three option lists in `SearchFilter3` — speakers, categories, keywords — derive from `getNarrowedPool(allTracks, params, dimension)`. Each call runs `_applyConstraints` over the **whole catalogue**, and each track evaluation builds a searchable haystack by allocating an array, joining it, and lowercasing the result:

```ts
[...trackCats, ...trackKws, track.abstract].join(' ').toLowerCase()
```

With the Abstract toggle on, that haystack is ~2 KB per lecture, so **one** pool costs ~2,036 haystack constructions. Three pools derive from this component, and all three previously depended directly on `query` — so **every keystroke paid that cost three times**, to refresh lists the user may not be looking at.

**The two defences.**

**L1 — lazy gating.** `FilterPopover` gains an optional `onOpenChange?: (isOpen: boolean) => void` callback. All mutations of its internal `open` state funnel through one function, so a future third mutation site cannot silently skip the notification:

```ts
function setOpen(next: boolean) {
  if (open === next) return;
  open = next;
  onOpenChange?.(next);
}
```

The parent tracks which popover is open and gates each pool:

```ts
let openPopover: 'speakers' | 'categories' | 'keywords' | null = $state(null);
const NO_OPTIONS: { value: string; isStale: boolean }[] = [];

let speakerOptions = $derived.by(() => {
  if (openPopover !== 'speakers') return NO_OPTIONS;
  return mergeOptions(getNarrowedPool(allTracks, poolParams, 'speakers'), selectedSpeakers);
});
```

**Why returning an empty array while closed is safe, not merely tidy:** `FilterPopover` renders its option list inside `{#if open}`, and its trigger button derives only from `selected` and `label`. An empty options array while the popover is closed is therefore **not observable anywhere** — no flash, no empty state, no miscount.

**The `else if` guard on close.** Opening one popover fires the previous one's click-outside handler on the same document click. A bare `openPopover = null` on close could therefore null the *incoming* popover's state. The handler is:

```ts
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
```

**L2 — pool debounce.** A second debounced value, `poolQuery`, trails `query` by `POOL_DEBOUNCE_MS = 400`. `poolParams` uses `poolQuery` rather than `query`; every other field stays live, because a filter click must update the pools immediately. The 400 ms figure is deliberately longer than the query's 300 ms: the option lists are secondary to the results, and a pool rebuild is ~3 orders of magnitude more expensive than a dispatch decision.

**The flush on open.** Opening a popover flushes any pending pool sync, so the option list is narrowed from its first render rather than visibly widening 400 ms later. This matters in the keyboard-navigation path: clicking the main search box closes an open popover (click-outside), so the only way a popover can be open while the query changes is by tabbing from the popover's filter input into the search box.

**Measured effect** (see §12.12):

| Path | Before | After |
|---|---|---|
| Typing, nothing open | 3 pool passes per keystroke | **zero** |
| Opening a dropdown | 3 passes | **1** — only the dimension on screen |
| Selecting an item | 3 passes | **1** |
| Typing with a popover open (keyboard path) | 3 per keystroke | 3 per 400 ms pause |

### 11.16 Abstract match-count indicator

**Purpose.** A collapsed result row gives no indication of *why* it matched. The expanded abstract highlights the phrase (§11.8), but only after the user expands the card. The match count answers the same question — "does the phrase hit this abstract?" — without requiring the expansion.

**Placement: a superscript on the badge.** The count is a notification-style circle overlapping the badge's top-right corner, carrying the count in ~9–10 px semibold text. Counts above 9 render as `9+`.

**Why the badge, not beside it.** The badge already means "this lecture has an abstract and a transcript, and clicking opens the transcript". The count means "this phrase occurs N times in that abstract". They are the same subject, so the count belongs *on* the badge rather than as a sibling in the action row. The alternatives considered and rejected: a text chip ("3 matches") adds 60–90 px to a row that is already tight on mobile; a third line under the speaker name makes every result row taller and the list visibly less dense; a tooltip alone is invisible on touch; folding the count into the icon itself cannot legibly carry a quantity.

**What the count means.** Occurrences of the **whole trimmed query phrase** in the abstract, case-insensitive — the same matcher the highlight uses, on the same string. This preserves the invariant:

> The number on the badge equals the number of highlights shown when the card is expanded.

The count and the marks share one regex construction in `highlight.ts`, so they cannot drift.

**When it appears.**

| Condition | Indicator |
|---|---|
| Abstract toggle **off** | **Not shown** — badge icon only |
| Abstract toggle on, phrase occurs 0 times | Not shown |
| Abstract toggle on, phrase occurs ≥ 1 time | Shown, with the count |
| Track has no abstract | No badge at all — the `ScrollText` icon does not carry a count |
| Query empty | Not shown |

**Why the toggle gates the count, but not the highlight.** The toggle controls whether the abstract can *cause* a match. With it off, a count beside the badge could be misread as the reason the result appeared, which it is not. The highlight answers a different question — "where else does this term appear" — which remains useful regardless. The two are therefore deliberately asymmetric: the count is gated, the highlight is not. Dropping the `includeAbstract` term from the count derivation would make them agree in all cases, at the cost of the count implying a match reason it does not have.

**Only `TrackCard` supplies the count.** The queue drawer, the player bar, and the mobile pill have no query in context, so a count there would be meaningless. The prop is optional with a `0` default, and a count of zero renders nothing at all.

**Accessible name.**

| State | Name |
|---|---|
| Abstract + transcript, count > 0 | `Abstract and transcript available — 3 matches in the abstract` |
| Abstract + transcript, no count | `Abstract and transcript available — open transcript` |
| Transcript only | `Transcript available — open transcript` |
| Active (transcript open) | `Close transcript` |

The superscript numeral carries `aria-hidden="true"`, because the count is already stated in words in the link's accessible name; without it, a screen reader would announce the number twice — once with context, once bare. The count is **not** focusable, so the badge remains a single tab stop.

---

## 12. Verification Record

### 12.1 Backend

- `go build ./...`, `go vet ./...`, `go test ./...` — clean.
- `pkg/stt` — all seven tests pass.
- `pkg/abstracts` — all six tests pass.
- `pkg/schema` — all three tests pass.
- `publisher` — `TestETagNormalizationAndMatch` passes.

### 12.2 End-to-end server

Real packs uploaded individually and via bulk upload, with hashes verified against the catalogue and abstract index:

| Lecture | Blocks | `stt-hash` (prefix) | `slim-hash` (prefix) | `abstract-hash` (prefix) |
|---|---|---|---|---|
| Larry Snyder `___62` | 84 | `36ec4471` | `c4d14cf9` | `8ed311a7` |
| Dick Keyes `___27` | 80 | `0323bd9f` | `a7a0e043` | `22c86a2e` |
| Francis Schaeffer `___850` | 56 | `da3a3a63` | `6aaa9b89` | `f4f87952` |
| Donald Drew `___13` | 66 | — | `aa97cb11` | `9e9cb3e6` |
| Denis & Margie Haack `___1897` | — | `3bee19fd` | `f57000b6` | `139612b9` |
| Mardi Keyes `___50` | 163 | `fa0d7f61` | `3d79f905` | `442ee078` |

### 12.3 CLI

- Bulk-upload dry run correctly discovered 111 MP3s and 111 renamed packs, classified actions, and reported orphans.
- Bulk-upload apply published companions and the abstract index: `Abstracts: 2 upserted, 0 removed`.
- Immediate re-run produced **zero** writes — confirming hash-based skip.
- Bulk-delete converged with exit code 0 and no companion, catalogue, or abstract residue.
- **Companion deletion verified independently:** after deleting a lecture whose catalogue entry advertised a companion, `/api/transcript` returned **404** (proving the R2 object was genuinely absent, not merely dereferenced) and the abstract index fell from 5 entries to 4.
- Negative path: a deliberately broken pack was reported as a companion problem while the row itself still processed, with exit code 1.

**Catalogue-driven STT publication.** A dry run against the real pack
directory (111 packs) classified the six previously published lectures
`UNCHANGED`, confirming the `stt-hash` comparison agrees with what the
earlier tools wrote, and the remainder `NEW`. `-apply` published the
companions with one catalogue write and one abstract-index write. A
second dry run settled to all `UNCHANGED` with exit 0 — the round trip
from written hashes to the comparison that reads them back.


### 12.4 Admin UI

| Test | Result |
|---|---|
| Metadata save leaves companion hashes untouched | ✅ |
| Transcript upload with correct reload | ✅ |
| Transcript removal — MP3 still plays, metadata intact, four companion fields blanked | ✅ |
| Mismatched pack rejected | ✅ |
| STT-only upload for an existing track | ✅ |
| STT-only upload for a non-existent track — blocked with partner prompt | ✅ |
| Pair upload (MP3 + STT) | ✅ |
| Mismatched stems rejected | ✅ |
| Identical-pack skip with Upload disabled | ✅ |
| **Badge updates live after transcript upload — no reload** | ✅ |
| **Badge updates live after transcript removal — no reload** | ✅ |

### 12.5 Browser

| Test | Result |
|---|---|
| Abstract search toggle; phrase found only in an abstract; `abs=1` in URL; survives reload | ✅ |
| Startup race — reload repeatedly, abstract search still works | ✅ (after fix) |
| Synthesized `transcribed` / `abstract` keywords in the pool and filter | ✅ |
| `abstract` field visible but read-only in the metadata editor | ✅ |
| TrackCard badge, expandable abstract, transcript link | ✅ |
| Transcript page: blocks, timestamps, abstract, review state | ✅ |
| Click-to-seek from a block | ✅ |
| Seek while already playing, without reloading the stream | ✅ |
| Playback continues uninterrupted across transcript navigation and Back | ✅ (after fix) |
| **Badge in TrackCard, queue drawer, desktop bar, mobile pill, mobile expanded** | ✅ |
| **Badge distinguishes abstract-present from transcript-only** | ✅ |
| **Badge opens and closes the transcript; slashed state shown** | ✅ |
| **Queue-row badge click does not trigger playback** | ✅ |
| **Mobile overlay collapses on badge navigation** | ✅ |
| **Autofocus to the live playback position when playing** | ✅ |
| **No autofocus when paused or on a different lecture** | ✅ |
| **Manual scroll cancels the autofocus retry** | ✅ |
| **Phrase highlighting in the expanded abstract** | ✅ |
| **Highlight applied regardless of the Abstract toggle** | ✅ |
| **RankedSearch page unaffected (no highlight)** | ✅ |
| **Query debounce: six keystrokes produce one `search3-updated` dispatch** | ✅ |
| **Filter click produces exactly one dispatch (no duplicate from the pending timer)** | ✅ |
| **Filter click during the pending window carries both query and filter** | ✅ |
| **Enter flushes the pending dispatch immediately** | ✅ |
| **URL survives a fast navigation; Back restores the query** | ✅ |
| **`QUERY_DEBOUNCE_MS = 0` fires once per keystroke (pass-through confirmed)** | ✅ |

### 12.6 Crawl single-flight

**Unit tests** — no R2 and no server required, because the worker is stubbed through the `crawlWorkerFunc` seam:

| Test | Asserts |
|---|---|
| `TestRequestCrawlSecondJoinsFirst` | A second request joins the live job and receives the same ID |
| `TestPendingRerunCollapses` | Five concurrent requests produce exactly one extra pass |
| `TestFailedPassDefersRerun` | A pending re-run is deferred, not retried, after a failed pass |
| `TestFailedPassNotRelabelledCompleted` | A failed pass is never overwritten as `completed` |
| `TestCooldownStampedForAutoOnly` | Manual crawls do not arm the cooldown; automatic ones do |

**Integration — join.** Two `POST /api/start-crawl` requests during a live crawl returned the same `job_id` with `already_running` `false` then `true`. The log showed one `[ADMIN] Crawl started`, one `[crawl] joining job …`, and a re-run on the same job ID. Both passes logged `[reconcile] abstracts index up to date (no changes)`.

**Integration — genuine server restart.** A rebuild was triggered, the server was stopped mid-crawl at 30% progress, and the poll returned `ErrCrawlJobLost`. `bulk-delete` retriggered exactly once, the second crawl completed, and the run finished with `All deletions verified` and exit 0.

**Integration — unreachable server.** With the server down after a rebuild began, the poll failed with `server unreachable after 30 consecutive attempts` and exited 1 after ~36 seconds, rather than hanging. The failure message in `bulk-delete` states the partial-completion position explicitly.

**Observation — non-missing errors do not regenerate.** With R2 credentials deliberately wrong, repeated requests produced only `401` log lines: no regeneration triggered, no cooldown arming.

### 12.7 Offline behaviour

| Test | Result |
|---|---|
| Service worker registered and activated | ✅ |
| `labri-app-shell-v2` contains `/offline.html`, `/transcript/`, and `/_astro/*` | ✅ |
| Offline navigation to a **different** lecture's transcript | ✅ — page loads, `· offline ready`, no `/api/transcript` request |
| Offline navigation to an **uncached** lecture | ✅ — offline guidance message, not a browser error |
| Offline navigation to an unvisited route | ✅ — `offline.html` fallback served |
| Detour track (playing, not queued) retained | ✅ |
| Queue add while offline | ✅ — both caches fail with warnings; queue still accepts the track |
| Reconnect without reload | ✅ — cold slim cached automatically |
| OPFS listing and manifest consistency | ✅ — no phantom entries, no orphans |

### 12.8 Cache garbage collection

| Test | Result |
|---|---|
| Removal from queue purges file **and** manifest entry | ✅ |
| Orphan file (not in manifest) reclaimed on sweep | ✅ |
| Transcript removed while the lecture **stays queued** → file and entry purged | ✅ (the decisive `''`-branch case) |
| Lecture queued offline (slim never fetched) → **no** phantom manifest entry | ✅ |
| Manifest invariant: entries exist only for files present | ✅ |

### 12.9 ETag and revalidation

| Test | Result |
|---|---|
| Server: quoted, unquoted, and weak ETag forms all yield `304` | ✅ |
| `Cache-Control: no-cache` on both endpoints | ✅ |
| Client sends `encodeURIComponent`-escaped, unquoted version | ✅ |
| Legacy quoted values in `localStorage` transition without a cache clear | ✅ |
| Steady-state reload transfers 4 bytes per endpoint | ✅ |

### 12.10 Search-performance measurement — methodology

The performance work in §11.14–§11.16 required establishing how to measure the search pipeline correctly. Four findings, each of which invalidated an earlier measurement:

**a) Profile the dev server, not the production build.** `npm run preview` serves minified bundles, and Chrome's Bottom-up panel displays **runtime symbol names**, not source names. Every function search (`getNarrowedPool`, `_applyConstraints`, `countOccurrences`, `rankedSearch`) returned **no rows** because those identifiers do not exist in the compiled output — they are mangled to one or two characters. `npm run dev` serves unminified modules with working source maps, and the names then resolve. Alternatively, a production build with `vite.build.sourcemap: true` maps back to source.

**b) "No grouping" lists activity categories, not functions.** The Bottom-up panel's grouping dropdown defaults to **"No grouping"**, which produces a list of browser activity categories — `Pre-paint`, `Recalculate style`, `Event: keydown`, `Timer fired`. Searching for a function name there can never match. Set the dropdown to **Function**.

**c) Select a time range before reading aggregates.** The Bottom-up panel aggregates the *entire recording* by default, which conflates page load, interaction, and idle time. Drag a selection across the region of interest in the timeline first; the panel then reflects only that window. Two recordings of different lengths and different interaction cannot be compared on their totals.

**d) Browser extensions contaminate every measurement.** The Kaspersky extension injected a polling call visible in the call tree as `Function call  gc.kis.v2.scr.kaspersky-labs.com/FD126C42-…`, and it was the source of a recurring ~500 ms pattern in the CPU track — which had been mistaken for an application timer. **Disable browser extensions before profiling.**

**e) A stale service worker can control the dev origin.** Because registration is PROD-gated, the worker from an earlier `npm run preview` session remained registered on `localhost:4321` and could serve cached assets in place of Vite's output. Clear it with:

```js
const regs = await navigator.serviceWorker.getRegistrations();
for (const r of regs) await r.unregister();
```

**The reliable alternative.** A temporary `console.log` inside the function under test, observed in the console, is faster and more definitive than reading a flame chart:

```ts
console.log('[pool]', dimension);   // temporary diagnostic
```

It works identically in minified and unminified builds, requires no grouping change, no time-range selection, and no symbol-name guessing. Remove it before committing.

### 12.11 Match-count accessibility record

Verified in the Chrome DevTools **Accessibility tree** for a badge showing a count of 2:

| Property | Value | Verdict |
|---|---|---|
| Name | `Abstract and transcript available — 2 matches in the abstract` | ✅ count announced, with context and correct plural |
| Role | `link` | ✅ |
| Focusable | `true` | ✅ one tab stop |
| `aria-labelledby` | not specified | ✅ name comes from `aria-label` |
| The superscript `<span>` | absent from the tree | ✅ `aria-hidden="true"` working — the count is not announced twice |

The numeral is present only once in the accessible tree, in the link's name, so a screen reader speaks the sentence once and tab order is unaffected.

### 12.12 Pool-gating verification record

Verified with a temporary `console.log('[pool]', dimension)` in `getNarrowedPool`:

| Test | Expected | Result |
|---|---|---|
| Type a query, no dropdown open, wait 1 s | no `[pool]` lines | ✅ |
| Open **Speaker** | 1 line: `[pool] speakers` | ✅ |
| Tick a speaker | 1 more line | ✅ |
| Open **Category** while Speaker is open | Speaker closes → 1 line: `[pool] categories` | ✅ |
| Type, then open a popover within 400 ms | 1 line, list already narrowed — the flush working | ✅ |
| Close the popover, type again | no lines | ✅ |
| Same behaviour for all three dimensions | — | ✅ |

**Regression sweep** (gating's real risk is an empty option list when one should be populated):

| Test | Result |
|---|---|
| Fresh page → open Speaker: full populated list, not "No matches found" | ✅ |
| Type a query → open Speaker: list restricted by the filters | ✅ |
| Tick two speakers, close, reopen: both still ticked | ✅ |
| Open Category while Speaker is open: Speaker closes, Category opens populated | ✅ |
| Open Keyword: `transcribed` and `abstract` present | ✅ |
| Narrow the query so a selected speaker becomes stale: greyed but still listed | ✅ |
| Clear all with a popover open: selections clear, no crash | ✅ |
| Click outside an open popover: closes cleanly, no console error | ✅ |

The diagnostic was removed after verification.

### 12.13 Rendering-cost measurements

Recorded because they quantify the remaining performance work (§R27).

**DOM node counts:**

| Page | Total DOM nodes | Result cards |
|---|---|---|
| `/search/search3/?q=psalm` | **540** | 6 |
| `/search/search3/` | **18,863** | 2,036 |

Shell (page chrome, filters, player) ≈ 486 nodes, giving **≈ 9.0 DOM nodes per result card**. The card itself is lean; there is no per-card bloat to remove. The cost is quantity.

**Call-tree comparison (Chrome Performance, Call tree tab, whole recording):**

| | Full catalogue | `?q=psalm` | Delta |
|---|---|---|---|
| Scripting (total) | 1,911.1 ms | 579.4 ms | 1,331.7 ms |
| Scripting (self) | 49.1 ms | 38.4 ms | 10.7 ms |
| Rendering (total) | 1,108.9 ms | 503.0 ms | 605.9 ms |
| ↳ Pre-paint | 656.7 ms | 337.1 ms | 319.6 ms |
| ↳ Recalculate style | 283.4 ms | 120.8 ms | 162.6 ms |
| ↳ Layout | 161.9 ms | 43.9 ms | 118.0 ms |
| Loading | 23.8 ms | 26.3 ms | — |
| Painting | 15.7 ms | 9.8 ms | — |

Two conclusions:

1. **A scaling cost proportional to result count** exists: ~606 ms of extra rendering and ~1,332 ms of extra scripting for 18,323 additional DOM nodes. Layout (118 ms) and style recalculation (162.6 ms) account for roughly 46% of the rendering delta — the signature of inserting 2,036 subtrees at once.
2. **A fixed cost also exists and is larger than expected:** on a page holding 540 DOM nodes, the browser still spent 337 ms in pre-paint and 120.8 ms recalculating style. That is not proportional to anything in the page's own content, and it is the larger of the two issues on the small page.

**Two earlier hypotheses were tested and rejected**, and are recorded so they are not repeated:

- *"The pre-paint cost is the full-catalogue render."* Rejected: the heaviest observed frame (984.3 ms) occurred on a page whose query was the literal string `psalm=` — **zero** results, 540 nodes — while the 2,036-card page was lighter. Card count is not the sole driver.
- *"The recurring ~500 ms pattern is the player bar."* Rejected: the call tree attributes it to the Kaspersky extension's polling call (§12.10d).

These measurements were taken with browser extensions active and with a stale service worker registered on the dev origin, so the absolute figures are **upper bounds** and will improve once those are removed. The *shape* of the result — a scaling cost and a separate fixed cost — is what the follow-up work depends on.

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
- Cloudflare Pages environment: `NODE_VERSION = 24.16.0`.
- `site/package.json`: `engines.node` raised to `>=22.23.4`.

**Node 24 is in Maintenance LTS** and receives only critical security and bug fixes, under security support until **30 April 2028**. Node 26 (Active LTS since 28 October 2026) is supported until **30 April 2029**.

**General lesson:** when a deployment appears to serve stale content, check the build log and probe a **new route** before suspecting the application code. A 404 on a route that should exist is a build-failure fingerprint.

### 13.4 Other deployment notes

- `lucide-svelte@1.0.1` was deprecated in favour of `@lucide/svelte`; the migration is complete. `Loader2` was renamed to `LoaderCircle`.
- `ADMIN_API_TOKENS` is per-environment and disjoint by design.
- `npm audit --omit=dev` shows advisories confined to build tooling (`css-what` via `svgo`; `ws` via `wrangler`/`miniflare`). Nothing affected reaches a visitor's browser. `npm audit fix --force` must **not** be used: it resolves `css-what` by downgrading Astro 7 to Astro 5.
- **Service worker and `public/` files are copied verbatim at build time.** After editing `public/sw.js`, `npm run build` must be run again; `npm run preview` alone serves the previous copy.
- **Service workers require HTTPS or localhost.** Cloudflare Pages satisfies this; the Render API is cross-origin and never intercepted.

### 13.5 Deployment order for the ETag change

Deploy the **Go API first**, then Pages. The server normalizes both sides, so it accepts quoted ETags from already-open browsers and clean unquoted ETags from updated clients. Even if Pages finishes first, nothing breaks — clients simply receive `200`s until Render restarts, then settle to `304`s.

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
| D23 | One shared `TranscriptBadge` component, with two icon states driven by the companion tier | One capability, one signal; an abstract can only exist if a transcript exists, so one badge encodes two states |
| D24 | The badge is a plain `<a>` with no `stopPropagation` | Astro's delegated router listener requires the click to reach `document`; stopping propagation would force a native navigation and destroy playback |
| D25 | Route state lives in a small `routeStore`, not in each component | The persisted `<Player>` does not remount on navigation, so a badge inside it needs shared route state to know whether it is "active" |
| D26 | The slim cache stores gzip bytes exactly as served | No extra compression CPU, smaller on disk, and a true parallel of the MP3 cache |
| D27 | Slim cache keys are content-addressed by `slim-hash` | A replaced transcript gets a new key, so a stale local copy can never be served |
| D28 | A manifest entry exists only for a file present on disk | Intent is not a substitute for fact; the alternative silently claimed content the cache did not hold |
| D29 | Shell routes are cached by pathname, not full URL | The query selects data at runtime; the document is identical, so full-URL keying stored one entry per lecture |
| D30 | The service worker never intercepts cross-origin requests | R2 signed URLs rotate their signature; caching them would grow the cache without bound and duplicate the OPFS cache |
| D31 | ETag comparison normalizes both sides; the client stores unquoted tokens | Resilient to weak tags, proxies, and legacy stored values, while keeping the HTTP header spec-compliant |
| D32 | The phrase highlight mirrors the gate's substring semantics | A highlight that disagrees with the result set is more confusing than a generous one |
| D33 | The highlight is applied regardless of the Abstract toggle | The toggle controls whether the abstract can *cause* a match, not whether it is useful to read |
| D34 | The match count is a superscript on the badge, not a sibling in the action row | The count and the badge describe the same subject — the abstract — so the annotation belongs on the badge; a text chip costs 60–90 px on a mobile-tight row and a third line makes every result taller |
| D35 | The count is gated on the Abstract toggle; the highlight is not | With the toggle off, a count beside the badge could be misread as the reason the result appeared. The highlight answers a different question — "where else does this term appear" — which remains useful either way |
| D36 | The count and the marks share one regex construction | The invariant "the badge number equals the number of highlights on expansion" is only meaningful if the two can never drift |
| D37 | Only the text query is debounced; every discrete filter control publishes immediately | A click is a deliberate action; an unexplained 300 ms lag reads as a broken control, not as throttling |
| D38 | The URL is written synchronously on every keystroke; only the dispatch is debounced | The URL is cheap and is the durable record of the query; the dispatch is expensive and disposable. A soft navigation unmounts the component and cancels a pending dispatch, so a synchronous URL write is what preserves the query across navigation |
| D39 | Option-list derivation is gated on the popover's open state, and the pool query trails the query by its own debounce | Deriving three pools per keystroke refreshed lists the user may not be looking at, at ~2,036 haystack constructions each. Gating is safe because `FilterPopover` renders its option list only while open, so an empty array is unobservable |
| D40 | The catalogue, not a CSV, is the authority for bulk STT publication | The workflow "transcripts produced for an existing library" has no natural spreadsheet; the catalogue already answers "which lectures exist" and "what transcript is published", so a second list would be a second source of truth |
| D41 | A differing pack over a `stt-reviewed` transcript skips by default; `-force-reviewed` is the explicit override | Review state represents a human sign-off; replacing it from disk would silently clear it. The guard is opt-out rather than opt-in because the safe default is the one that requires a decision |


---

## 15. Risks and Mitigations

| # | Risk | Status | Mitigation |
|---|---|---|---|
| R1 | Renderer bandwidth exceeded by media traffic | Mitigated | Direct R2 access from the CLI; slim artefacts for the browser |
| R2 | R2 metadata encoding issues with non-ASCII values | Mitigated | Existing RFC 2047 codec preserved exactly |
| R3 | Case or Unicode mismatch between local pack and R2 key | Mitigated | Exact-case index; mismatches reported, never guessed |
| R4 | Concurrent catalogue load/save has no compare-and-swap | Accepted | Crawl single-flight removes the concurrent-crawl case; individual hot-patches remain inherently racy and are repaired by the next crawl |
| R5 | Partial R2/catalogue failure | Mitigated | Explicit partial-success reporting; reconciliation converges; `fatalPartialRebuild` names the partial position |
| R6 | Abstract index becomes a second source of truth | Mitigated | Strictly derived; never independently editable |
| R7 | Signed URL exposes more than intended | Mitigated | Dedicated transcript endpoint; download restricted to `.mp3` |
| R8 | Browser local-storage pressure from two indexes | Open | Separate cache entries; measured against catalogue size; IndexedDB if the corpus grows materially |
| R9 | Loop-flagged transcript published with a warning only | Accepted | Warning surfaced in CLI and admin UI |
| R10 | Orphan companion objects after a failed deletion | Mitigated | `bulk-delete` verifies absence and exits non-zero |
| R11 | Companion deletion breaks catalogue consistency | Mitigated | All deletions flow through server-owned ordered paths |
| R12 | Manual `/api/start-crawl` and automatic regeneration can run concurrently | Mitigated | Both entry points serialise through `requestCrawl`; a request arriving mid-crawl joins the live job and schedules exactly one collapsed re-run. **In-process lock** — valid for the single-instance Render deployment, not across multiple instances |
| R13 | `stt-hash` changes on any byte edit, including `updated_utc` | Accepted | Documented as exact identity, not semantic change detection |
| R14 | Browser cache serves a stale catalogue or abstract index | Mitigated | ETag revalidation with `304`; `catalog-updated` event; parallel merged cold start |
| R15 | Build failure leaves the previous deployment live | Mitigated | Documented; use a new route's 404 as a build-failure fingerprint |
| R16 | A crawl poller treats progress 100 as terminal while a re-run is pending | Mitigated | `finish` publishes 100 per pass and `runCrawlJob` resets it to 0 if a re-run follows; `PollCrawlStatus` keys on terminal **status**, never progress |
| R17 | Server restart mid-crawl strands a half-finished run | Mitigated | `ErrCrawlJobLost` is distinguished from failure; one retrigger is safe because a crawl is idempotent |
| R18 | Two crawls starting in the same clock tick share a job ID | Mitigated | IDs carry a per-process monotonic sequence |
| R19 | A deleted transcript remains readable in a browser whose catalogue is momentarily stale | Accepted | Removal in this archive always means *superseded* or *duplicate*, never *withdrawn*. The stale file is purged within one revalidation; the rendered page corrects on the next navigation. A blocking catalogue fetch was considered and rejected: it would impose a certain cost on every load to prevent an unlikely, self-healing case |
| R20 | Offline cold start — a first-ever visit that goes offline before any transcript has been opened | Accepted | The shell precache scrapes asset references from the shell HTML; lazily-imported chunks may be missing. A build-time asset manifest would close it. In practice every chunk needed to render a transcript is cached by the first online visit |
| R21 | Browser evicts OPFS under storage pressure, silently losing cached transcripts | Open | `navigator.storage.persist()` is deferred to the PWA milestone. Until then, the cache is a convenience that may be reclaimed |
| R22 | The service worker replaces itself mid-session without notice | Accepted | `skipWaiting` + `clients.claim` means a new deploy swaps the worker silently. A user-visible update flow is deferred to the PWA milestone |
| R23 | Admin navigation interrupts playback | Accepted | The admin area is isolated and roughly complete; its layout is scheduled for redesign, at which point the integration will be addressed as a design issue |
| R24 | The catalogue ETag was previously sent double-quoted, causing a full re-download on every revalidation | Mitigated | Normalized on both sides; steady-state reloads now transfer 4 bytes per endpoint |
| R25 | `backgroundRevalidate` was left with an empty body during a refactor | Mitigated | Body restored; a placeholder inside an awaited function is a failure mode specific to refactoring-by-patch, and is recorded so it is checked for explicitly |
| R26 | Browser extensions and a stale service worker contaminate performance measurements | Open | Documented in §12.10 as a standing measurement hazard. Extensions must be disabled and stale workers unregistered before profiling. No application fix is warranted; this is a workflow constraint |
| R27 | Rendering cost on the search page is high and grows with corpus size | Open | **Quantified in §12.13.** Two components: a *scaling* cost (~606 ms extra rendering, ~1,332 ms extra scripting for 18,323 additional DOM nodes ≈ 9.0 nodes/card) and a *fixed* cost (~337 ms pre-paint on a 540-node page) that is not proportional to page content. Candidate remedies, in order of preference: (a) bound the initial render — a capped first page with a "show more" affordance, which is a small change preserving the search UX; (b) the player bar's `backdrop-blur`, which forces a costly repaint of the blurred region on every content change — replaceable with a solid or semi-transparent background, a one-component fix; (c) check whether cover images are re-fetched on re-render (the Network filmstrip in every trace showed a continuous run of near-identical thumbnails); (d) pagination, which changes the search UX; (e) virtualisation, which is the hardest — cards have variable height when expanded and it must coexist with `TrackCardGroup`'s single-expanded state. **Trigger:** re-measure with extensions disabled and the stale worker cleared, then address whichever component dominates |
| R28 | Debounce reduces search frequency but not per-pass cost | Accepted | One pass over a wide query still renders every matching card. This is a deliberate trade: the debounce removes 5–8× redundant passes at zero risk, whereas the per-pass cost needs the structural remedy in R27 |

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
$ms    = [IO.MemoryStream]::new($bytes, $false)
$gz    = [IO.Compression.GZipStream]::new($ms, [IO.Compression.CompressionMode]::Decompress)
$rdr   = [IO.StreamReader]::new($gz, [Text.Encoding]::UTF8)
$json  = $rdr.ReadToEnd(); $rdr.Close(); $gz.Close(); $ms.Close()
($json | ConvertFrom-Json).abstracts | Format-Table filename, 'abstract-hash'
```

Note that `Expand-Gz` is a PowerShell **function**, not a permanent command — it must be redefined in each new shell session.

### 16.4 Local preview of a pack

```powershell
go run ./cmd/stt-preview -in "<stem>.stt.json" -out ".\out\preview"
```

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
curl.exe -s "http://localhost:8080/api/crawl-status?job_id=$($r.job_id)" `
  -H "Authorization: Bearer $token"
```

A rebuild is always safe to repeat: it re-derives the catalogue from R2 and has no partial state to preserve.

**What not to do:** do not re-run `bulk-delete` blindly to "finish" the job. Trigger the crawl explicitly instead.

### 16.6 Diagnosing the offline slim cache

In the browser console on the site:

```js
window.slimReport = async () => {
  const root = await navigator.storage.getDirectory();
  let files = [];
  try {
    const dir = await root.getDirectoryHandle('labri-slim');
    for await (const [name, handle] of dir.entries()) {
      if (handle.kind === 'file') files.push(name);
    }
  } catch { files = []; }

  const manifest = JSON.parse(localStorage.getItem('labri_slim_manifest') || '{}');
  const byHash = new Map(Object.entries(manifest).map(([f, h]) => [h + '.slim.gz', f]));

  const phantoms = Object.entries(manifest)
    .filter(([, h]) => !files.includes(h + '.slim.gz'))
    .map(([f]) => f);
  const orphans = files.filter((f) => !byHash.has(f));

  console.log(`files: ${files.length}   manifest: ${Object.keys(manifest).length}`);
  console.table(manifest);
  console.log('⚠️ manifest entries with no file:', phantoms.length ? phantoms : 'none ✓');
  console.log('⚠️ files with no manifest entry:', orphans.length ? orphans : 'none ✓');
};
```

Both ⚠️ lines must read `none ✓` at every checkpoint. **This helper is defined on `window` deliberately** — a bare `const` declaration is discarded on reload *and* on any Astro `ClientRouter` navigation, and a pasted URL creates a fresh document.

**Note:** clearing site data while the app is open does **not** clear the queue. `Player.svelte` flushes the queue on `pagehide`/`beforeunload`, which re-writes `labri_queue` after the clear. To genuinely reset the queue, close the tab first, then clear, then reopen.

### 16.7 Interpreting crawl log lines

| Line | Meaning |
|---|---|
| `[ADMIN] Crawl started: job …` | A crawl genuinely began (manual) |
| `[crawl] joining job …` | A second request joined a live crawl; no second crawl started |
| `[crawl …] change arrived during the crawl …; re-running once to publish it` | The re-run collapse fired; the job will report two passes on one ID |
| `[crawl …] re-run requested during a failed pass …; deferring` | A pending re-run was deliberately not retried after a failure |
| `[ADMIN] Automatic catalog regeneration triggered` | The self-healing path ran |
| `Regeneration cooldown active (N minute window)` | Self-healing suppressed by the cooldown |
| `[reconcile] abstracts index up to date (no changes)` | No spurious index write |

### 16.8 Profiling the search page

The procedure, in order. Each step exists because skipping it produced a wrong answer at least once.

```powershell
cd C:\Users\Barbara\docker\labriideas\site
npm run dev        # dev, NOT preview — see step 2
```

1. **Disable browser extensions.** Kaspersky's polling call was the source of a recurring ~500 ms pattern in the CPU track that was repeatedly mistaken for an application timer.
2. **Use the dev server for profiling.** `npm run preview` serves minified bundles; Chrome's Bottom-up panel shows mangled runtime names, so every function search returns nothing. `npm run dev` serves unminified modules with source maps.
3. **Unregister any stale service worker** (registration is PROD-gated, so a worker from an earlier preview session persists on `localhost:4321`):

```js
const regs = await navigator.serviceWorker.getRegistrations();
for (const r of regs) await r.unregister();
```

4. **Clear the stale worker from disk too** — DevTools → Application → Service Workers → *Unregister*; then DevTools → Application → Cache Storage → delete `labri-app-shell-v2`.
5. **Record only the interaction.** Start recording after the page has settled; stop 2 seconds after the last keystroke.
6. **Select a time range** in the timeline before reading aggregates.
7. **Set the Bottom-up grouping dropdown to "Function"** (it defaults to "No grouping", which lists browser activity categories).
8. **Search by function name** in the Filter box.

**The faster alternative,** which works in either build and needs no Performance-panel familiarity:

```ts
// temporary diagnostic inside the function under test
console.log('[probe]', arguments);
```

Remove it before committing.

**A measurement-free check of the search pipeline** — DOM node count is a direct proxy for render cost:

```js
console.log('nodes:', document.querySelectorAll('*').length);
```

| Page | Expected |
|---|---|
| `/search/search3/?q=psalm` | ~540 |
| `/search/search3/` | ~18,863 |

### 16.9 Publishing transcripts in bulk from a directory

Use `bulk-upload-stt` when the transcripts exist for lectures already in
the catalogue and no CSV lists them. The catalogue decides what may be
published; the directory decides what is offered.

```powershell
cd C:\Users\Barbara\docker\labriideas\publisher

# R2 credentials are not inherited from .env by the shell
Get-Content .env | ForEach-Object {
  if ($_ -match '^([A-Z0-9_]+)=(.*)$') { Set-Item "env:$($matches[1])" $matches[2] }
}

# 1. Dry run — the default; nothing is written
go run ./cmd/bulk-upload-stt -stt-dir "C:\Users\Barbara\labri_audio_files\stt\finalised"

# 2. Apply — publishes NEW and UPDATE packs
go run ./cmd/bulk-upload-stt -stt-dir "C:\Users\Barbara\labri_audio_files\stt\finalised" -apply -yes

# 3. Re-run the dry run: must settle to UNCHANGED, exit 0
```

**Reading the plan:**

| Line | Meaning | Action |
|---|---|---|
| `NEW` / `UPDATE` | Will be published | None |
| `UNCHANGED` | Disk hash equals the published hash | None |
| `NOT IN CATALOGUE` | No `<stem>.mp3` in the catalogue | Usually a stale catalogue — start the server to rebuild, then re-run. If the reason says *case mismatch*, rename the pack |
| `REVIEWED` | Published copy is reviewed and differs | Confirm the replacement is intended, then add `-force-reviewed` |
| `REJECTED` | Validation failure | Fix the pack; the reason names the failing gate |

**Exit codes:** `0` clean · `1` data problems (`REJECTED`/`REVIEWED`) · `2` runtime failures · `3` both.

**The second dry run is the confirmation.** A clean apply leaves every
published pack `UNCHANGED`. Anything still `NEW` or `UPDATE` after an
apply means the write did not land — check the log for `FAILED`.

---

## 17. Deferred Work

### 17.1 PWA milestone (named, scoped, not started)

The service worker foundation is in place. The following completes the PWA:

| Item | Note |
|---|---|
| `manifest.webmanifest` | `name`, `short_name`, `start_url: '/'`, `display: 'standalone'`, `theme_color`, `background_color` |
| Icons | 192, 512, maskable 512. **No project branding exists yet, so icon creation is a design task** |
| `<link rel="manifest">`, `theme-color`, iOS meta tags | In the layout head |
| Install prompt | `beforeinstallprompt` capture and a deferred UI affordance |
| Update-available flow | The worker currently `skipWaiting`s silently; a `registration.waiting` → toast → `skipWaiting` + reload flow should replace it |
| `navigator.storage.persist()` | **The highest-value, lowest-effort item** — protects the OPFS slim cache from eviction |
| Cold-start offline coverage | A small Astro integration emitting the hashed asset list into the worker would close the regex-scraping gap |
| `@vite-pwa/astro` migration | **Not recommended.** Its navigation handling does not map cleanly onto per-route static HTML where the query selects data at runtime; a build-time asset list injected into the existing, tested worker is the better trade |

### 17.2 Admin area redesign

The admin layout is isolated and roughly complete. The playback interruption on admin navigation (R23) is a design issue to be addressed in that redesign, not patched in the current layout.

### 17.3 Smaller deferred items

| Item | Notes |
|---|---|
| **Rendering cost on the search page** | Quantified in R27 and §12.13. The next step is a re-measurement with extensions disabled and the stale worker cleared, then addressing whichever component dominates — the scaling cost (bounded initial render, or pagination/virtualisation) or the fixed cost (player-bar blur). |
| Server-side identical-pack short-circuit | `/api/upload-stt` could return `status: "unchanged"` when the incoming `stt-hash` matches the published one, skipping the R2 PUTs. The check must require the companion to be **fully published** — pack, slim, catalogue, and abstract entry — not merely the same hash; otherwise it would refuse to repair a half-failed upload. An additive response field (`unchanged: true` alongside `status: "success"`) is preferred over a new status value, so existing consumers do not need updating in lockstep |
| Queued-track abstract prose | The badge needs only the companion hashes, so no prose is persisted. A tooltip carrying the abstract text would require rehydrating the prose at boot |
| Search-result phrase highlighting in collapsed results | Superseded in practice by the badge match count (§11.16), which answers the same question without snippet extraction or layout risk. A snippet with surrounding context remains a possible enhancement if the count proves insufficient |
| IndexedDB for catalogue/abstract caches | Only if the corpus grows materially |
| `npm audit` advisories | Confined to build tooling. `css-what` can be resolved with an `overrides` entry to `^8.1.0` on a dedicated branch, **with a visual check of every SVG in the pipeline** — `css-select`'s use of `css-what` could fail silently rather than at build time. `npm audit fix --force` must never be used: it resolves the advisory by downgrading Astro 7 to Astro 5. The `ws` advisory (via `wrangler`/`miniflare`) affects only the local dev server and is **accepted** |

---

## 18. Final State

Phase 1, Phase 2, Phase 3, the ETag/caching work, and the search-performance work are complete and verified.

The system supports: producing a canonical STT pack; publishing it individually, in bulk, or paired with its audio; deleting it individually or with its track; finding lectures by transcript or abstract presence; searching abstract prose; reading an abstract inline with the matched phrase highlighted; seeing at a glance how many times the phrase occurs in an abstract; reading a full, accurately seekable transcript without interrupting playback; opening and closing that transcript from a single badge wherever a lecture is displayed; reading queued lectures' transcripts with no network at all; searching without redundant per-keystroke work; and rebuilding the catalogue with exactly one crawl in flight, with mid-crawl changes preserved and terminal state never misreported.

The most durable lessons were not about the feature itself, but about how the feature exposed latent weaknesses in the existing system:

1. **Verify by behaviour, not by inspection.** The bulk-delete verification caught the orphaned-companion defect on its first run; a code search had missed it because two similar handlers existed and only one had been updated.

2. **Make invalid states unreachable, not merely discouraged.** Fetching and merging the catalogue and abstract index *before* returning them removed the startup race entirely, rather than patching its symptoms with event handlers.

3. **Names should state intent.** `LoadIndex` / `LoadIndexNoTrigger` / `readIndex` made the cascade fix self-explanatory; `quiet` and case-only variations did not.

4. **A failed build looks like stale content.** When a deployment "doesn't show my feature", check the build log and probe a route that only exists in the new build.

5. **Boundary assumptions are worth naming.** `>=22.12.0` permitted a Node version that Astro rejected, because a constraint is not a selection.

6. **Tests that assert internal state and uniqueness find what manual runs cannot.** The `auto`-flag bug left the cooldown silently inoperative, and the job-ID collision overwrote registry entries — both invisible to a passing manual crawl.

7. **Long-running operations need bounds, and their callers need a recovery path.** A poll without a deadline turns an outage into a hang; a fatal error on job loss turns a completed delete into an unreported success.

8. **One shared constructor can disable several features at once.** `buildTrack` dropping four fields silently broke the badge in two places *and* the background offline caching — three symptoms, one omission.

9. **A cache must record what it holds, not what it intended to hold.** The manifest claimed a transcript was cached when the file was never fetched. Listing the directory before writing the manifest turned a two-state ambiguity into a single rule.

10. **Never leave a placeholder inside a function that other code awaits.** The empty `backgroundRevalidate` body was invisible to the type checker and to every test except the one that exercised the behaviour end to end.

11. **A cached artefact is only useful if the shell that loads it is also cached.** The offline transcript cache was perfect and completely unreachable, because navigation failed at the document fetch before any application code ran.

12. **Know when to rewrite rather than refactor.** A file that has never run has no behaviour to preserve; patching it preserves its structure — and its defects — for no benefit.

13. **Do not derive work that the user cannot see.** Deriving three option pools per keystroke refreshed lists the user was not looking at. Gating on visibility eliminated the cost entirely rather than merely reducing it.

14. **Measure the thing that was changed, not the thing that is easy to measure.** The Performance panel's totals were dominated by page load and browser-extension noise; the `console.log` probe and a DOM node count answered the actual questions in seconds.

15. **Your own tooling can mislead you.** A minified production bundle made four function searches return nothing; a browser extension masqueraded as an application timer; a stale service worker served cached code in a dev session. Each was a wrong conclusion waiting to be written down as fact.

---

## 19. Performance and Indicator Decisions — Consolidated

For reference, the decisions introduced in rev A, gathered in one place.

### 19.1 Search-input debounce

| Decision | Outcome |
|---|---|
| 300 ms trailing-edge debounce on the query only | Six keystrokes produce one dispatch; ~5–8× less search work per query |
| Filter controls, the Abstract toggle, and Clear all remain immediate | A discrete click must not feel laggy |
| `publishState()` cancels a pending query dispatch before publishing | No duplicate search with identical state |
| The URL is written synchronously on every keystroke | The query survives a fast navigation; only the dispatch is deferred |
| Enter flushes the pending dispatch | A deliberate submit does not wait out the timer |
| `waitMs <= 0` is a true pass-through, not `setTimeout(fn, 0)` | A zero-delay timer would still be a macrotask and would collapse multiple same-task input events — ambiguous semantics avoided |
| `isPending()` returns false in pass-through mode | The Enter guard correctly no-ops rather than firing a redundant search |

### 19.2 Pool derivation

| Decision | Outcome |
|---|---|
| `FilterPopover` gains a one-way `onOpenChange` callback | The parent learns when a popover opens or closes |
| All `open` mutations funnel through one `setOpen` function | A future mutation site cannot silently skip the notification |
| The `open === next` guard | Click-outside fires on every document click; the parent is not notified pointlessly |
| `else if (openPopover === dimension)` on close | Opening one popover closes the previous one on the same click; a bare null could cancel the incoming popover |
| Each pool is gated on its own dimension | Opening Speaker computes only the speakers pool |
| `NO_OPTIONS` is a stable shared array | A closed pool does not hand `FilterPopover` a new array each recomputation |
| The pool query trails by 400 ms | Option lists are secondary to results; a pool rebuild is far more expensive than a dispatch |
| Pool sync is flushed when a popover opens | The list is narrowed from its first render, not visibly widened later |
| Every other pool parameter stays live | A filter click must update the pools immediately |

### 19.3 Match-count indicator

| Decision | Outcome |
|---|---|
| A superscript count on the badge | Annotates the abstract, which the badge already represents |
| The count is the whole trimmed phrase, counted case-insensitively | Mirrors the search gate exactly, so count and marks agree |
| Count and marks share one regex construction | They cannot drift |
| The count is gated on the Abstract toggle | With it off, a count could be misread as the reason the result appeared |
| The highlight is not gated | "Where else does this term appear" remains useful either way |
| Only `TrackCard` supplies the count | The queue, player, and mobile pill have no query in context |
| A count of zero renders nothing | There is no visual difference between "no abstract" and "no match" |
| Counts above 9 render as `9+` | The circle never grows enough to crowd the Play button |
| The numeral carries `aria-hidden` | The count is already in the link's accessible name; it must not be announced twice |


### 19.4 Catalogue-driven STT publication

| Decision | Outcome |
|---|---|
| The catalogue decides what may be published; the directory decides what is offered | No spreadsheet is needed for the "existing library" workflow, and there is no second list of lectures to keep in sync |
| "Newer" is defined as "different", via `stt-hash` | Clock-independent and exact; copying the directory cannot trigger a mass re-upload |
| Catalogue lookup before validation | Unknown lectures cost one map lookup, not a full pack parse |
| Exact-case filename matching, with a near-miss hint | NTFS resolves case silently, so the operator is told which catalogue name was actually held |
| Reviewed packs skip by default | A human sign-off is not overwritten without an explicit decision |
| One catalogue write and one abstract-index write per run | Same batched-write discipline as `bulk-upload` |
| `NOT IN CATALOGUE` is report-only, not an exit-code failure | An unknown lecture is a fact to report, not a data error |
