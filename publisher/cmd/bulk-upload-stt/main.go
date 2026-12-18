// bulk-upload-stt publishes canonical STT packs to R2, taking the
// catalogue as the authority on what may be published.
//
// Unlike bulk-upload there is no CSV: the candidate set is every
// "*.stt.json" file in -stt-dir whose target <stem>.mp3 exists in the
// catalogue. A pack is uploaded when the catalogue's stt-hash is empty
// (NEW) or differs from the pack's hash (UPDATE); equal hashes skip.
//
// Dry run by default: it prints the plan and writes nothing.
// -apply performs the writes.
//
// No crawl is triggered: parity with bulk-upload, which reads and writes
// R2 directly and leaves regeneration to the server.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/joho/godotenv"

	"github.com/mikebarb/labriideas-publisher/pkg/abstracts"
	"github.com/mikebarb/labriideas-publisher/pkg/bulk"
	"github.com/mikebarb/labriideas-publisher/pkg/catalog"
	"github.com/mikebarb/labriideas-publisher/pkg/params"
	"github.com/mikebarb/labriideas-publisher/pkg/stt"
)

const defaultLogDir = `C:\Users\Barbara\labri_other_files\logs`

func main() {
	// Load .env BEFORE the flags are declared: flag.String evaluates its
	// default argument at declaration time, so bulk.EnvOr() reads the
	// environment the moment the flag is created.
	_ = godotenv.Load()

	var (
		sttDir        = flag.String("stt-dir", bulk.EnvOr("STT_DIR", ""), "directory holding canonical *.stt.json packs (required)")
		logDir        = flag.String("log-dir", bulk.EnvOr("BULK_LOG_DIR", defaultLogDir), "run log directory ('' to disable)")
		apply         = flag.Bool("apply", false, "perform writes (default: dry run)")
		yes           = flag.Bool("yes", false, "skip the confirmation prompt with -apply")
		forceReviewed = flag.Bool("force-reviewed", false, "also replace packs whose published copy is marked reviewed")
		limit         = flag.Int("limit", 0, "process at most N candidate packs (0 = all)")
		skipSchema    = flag.Bool("skip-schema-check", false, "skip the server schema checksum check")
		apiBase       = flag.String("api", "http://localhost:8080", "base URL of the Go server (schema check only)")
	)
	flag.Parse()

	changed := map[string]bool{}
	flag.Visit(func(f *flag.Flag) { changed[f.Name] = true })

	// log-dir has an existing contract: an explicit '' disables logging.
	logDirDisabled := changed["log-dir"] && *logDir == ""
	if !logDirDisabled {
		v, err := params.Resolve(params.Spec{
			Flag: "log-dir", Env: "BULK_LOG_DIR", What: "log directory", Dir: true,
		}, *logDir, changed["log-dir"])
		if err != nil {
			log.Printf("log dir unavailable (%v) — logging to console only", err)
			*logDir = ""
		} else {
			*logDir = v
		}
	}

	// stt-dir is required: no value from flag, env, or dialog is a
	// usage error (exit 2).
	*sttDir = resolveOrDie(params.Spec{
		Flag: "stt-dir", Env: "STT_DIR", What: "STT pack directory", Dir: true,
	}, *sttDir, changed["stt-dir"])

	bulk.SetupLogging(*logDir, "bulk-upload-stt")
	defer bulk.CloseLogging()

	log.Printf("STT dir:  %s", *sttDir)
	log.Printf("Log dir:  %s", *logDir)
	log.Printf("Mode:     %s", map[bool]string{true: "APPLY", false: "DRY RUN"}[*apply])

	ctx := context.Background()

	client, store, abstractsStore := bulk.BuildClient()

	if !*skipSchema {
		bulk.CheckServerSchema(*apiBase)
	}

	// ── 1. The catalogue is the authority on what may be published ──
	index, err := bulk.LoadCatalogIndex(ctx, store)
	if err != nil {
		if errors.Is(err, catalog.ErrCatalogMissing) {
			log.Fatal("catalog.json.gz is missing from R2 — start the server so warmup " +
				"can rebuild it, then rerun")
		}
		log.Fatalf("read catalog: %v", err)
	}
	nPublished := 0
	for _, row := range index {
		if row["stt-hash"] != "" {
			nPublished++
		}
	}
	bulk.Say("Catalogue: %d tracks, %d with a published transcript\n", len(index), nPublished)

	// ── 2. Scan the directory once for *.stt.json ────────────────
	//
	// Names come from the directory listing, exactly as stored: never
	// os.Stat or a path resolve, which on NTFS would match a
	// case-mismatched name silently.
	packNames, err := scanSTTDir(*sttDir)
	if err != nil {
		log.Fatalf("cannot read STT dir %s: %v", *sttDir, err)
	}
	log.Printf("STT dir contains %d .stt.json file(s)", len(packNames))

	if *limit > 0 && len(packNames) > *limit {
		packNames = packNames[:*limit]
		log.Printf("-limit %d: considering the first %d pack(s) only", *limit, len(packNames))
	}

	// ── 3. Classify every pack before anything is written ────────
	cands := make([]candidate, 0, len(packNames))
	for _, packName := range packNames {
		raw, err := os.ReadFile(filepath.Join(*sttDir, packName))
		if err != nil {
			cands = append(cands, candidate{
				PackFile: packName,
				Outcome:  outcomeRejected,
				Reason:   "read failed: " + err.Error(),
			})
			continue
		}
		cands = append(cands, classifyPack(packName, raw, index, *forceReviewed))
	}

	// ── 4. Plan ──────────────────────────────────────────────────
	for _, c := range cands {
		switch c.Outcome {
		case outcomeUpdate:
			bulk.Say("  UPDATE  %s\n", c.TrackFile)
			bulk.Say("          stt   %s → %s\n",
				bulk.FirstN(c.OldSTTHash, 8), bulk.FirstN(c.Prepared.STTHash, 8))
			bulk.Say("          slim  %s → %s\n",
				bulk.FirstN(c.OldSlimHash, 8), bulk.FirstN(c.Prepared.SlimHash, 8))
		case outcomeNew:
			bulk.Say("  NEW     %s\n", c.TrackFile)
			bulk.Say("          stt   %s   slim  %s   abstract %s\n",
				bulk.FirstN(c.Prepared.STTHash, 8),
				bulk.FirstN(c.Prepared.SlimHash, 8),
				bulk.HashOrDash(c.Prepared.AbstractHash))
		case outcomeReviewed:
			bulk.Say("  REVIEWED  %s\n", c.TrackFile)
			bulk.Say("          %s\n", c.Reason)
			bulk.Say("          stt   %s → %s\n",
				bulk.FirstN(c.OldSTTHash, 8), bulk.FirstN(c.Prepared.STTHash, 8))
		case outcomeNotInCatalogue:
			bulk.Say("  NOT IN CATALOGUE  %s\n", c.PackFile)
			bulk.Say("          %s\n", c.Reason)
		case outcomeRejected:
			bulk.Say("  REJECTED  %s\n", c.PackFile)
			bulk.Say("          %s\n", c.Reason)
		}
		if c.Prepared != nil && len(c.Prepared.Warnings) > 0 &&
			(c.Outcome == outcomeNew || c.Outcome == outcomeUpdate) {
			bulk.Say("          ⚠ %s\n", strings.Join(c.Prepared.Warnings, "; "))
		}
	}

	// ── 5. Tally ─────────────────────────────────────────────────
	nNew, nUpd, nSkip, nRev, nNotInCat, nRej := 0, 0, 0, 0, 0, 0
	for _, c := range cands {
		switch c.Outcome {
		case outcomeNew:
			nNew++
		case outcomeUpdate:
			nUpd++
		case outcomeSkip:
			nSkip++
		case outcomeReviewed:
			nRev++
		case outcomeNotInCatalogue:
			nNotInCat++
		case outcomeRejected:
			nRej++
		}
	}
	actionable := nNew + nUpd
	problems := nRej + nRev

	bulk.Say("\n=== STT DIFFING RESULTS ===\n")
	bulk.Say("🟢 NEW:                  %d\n", nNew)
	bulk.Say("🟡 CHANGED:              %d\n", nUpd)
	bulk.Say("⚪ UNCHANGED:            %d\n", nSkip)
	bulk.Say("🔒 REVIEWED (skipped):   %d\n", nRev)
	bulk.Say("🔵 NOT IN CATALOGUE:     %d\n", nNotInCat)
	bulk.Say("❌ REJECTED:             %d\n", nRej)

	if !*apply {
		bulk.Say("\nDry run — nothing written. Re-run with -apply to perform these changes.\n")
		if code := exitCode(problems, 0); code != 0 {
			os.Exit(code)
		}
		return
	}

	if actionable == 0 {
		bulk.Say("\nNothing to publish.\n")
		if code := exitCode(problems, 0); code != 0 {
			os.Exit(code)
		}
		return
	}

	// ── 6. Confirmation gate ─────────────────────────────────────
	if !*yes {
		bulk.Say("\nApply %d change(s) — %d new, %d update? [y/N]: ", actionable, nNew, nUpd)
		var input string
		fmt.Scanln(&input)
		if strings.ToLower(strings.TrimSpace(input)) != "y" {
			bulk.Say("Aborted by the user.\n")
			return
		}
	}

	// ── 7. Apply ─────────────────────────────────────────────────
	fmt.Println("\nApplying…")

	patches := make(map[string]catalog.TrackPatch, actionable)
	var abstractsUpserts []abstracts.Entry
	var abstractsRemoves []string
	var failed []string
	okNew, okUpd := 0, 0

	actioned := 0
	for _, c := range cands {
		if c.Outcome != outcomeNew && c.Outcome != outcomeUpdate {
			continue
		}
		actioned++
		work := c.Prepared

		log.Printf("[%d/%d] %s %s", actioned, actionable, c.Outcome, c.TrackFile)

		if err := bulk.UploadCompanionObjects(ctx, client, work); err != nil {
			log.Printf("[%d/%d] FAILED %s: %v", actioned, actionable, c.TrackFile, err)
			failed = append(failed, c.TrackFile)
			continue
		}
		if err := client.UpdateMetadata(ctx, c.TrackFile, work.UpdateMetadataChanges()); err != nil {
			log.Printf("[%d/%d] METADATA FAILED %s: %v", actioned, actionable, c.TrackFile, err)
			failed = append(failed, c.TrackFile)
			continue
		}

		cv, cd := work.CatalogPatch()
		patches[c.TrackFile] = catalog.TrackPatch{
			CompanionValues:  cv,
			CompanionDeletes: cd,
		}
		if work.AbstractHash != "" {
			abstractsUpserts = append(abstractsUpserts, abstracts.Entry{
				Filename:     c.TrackFile,
				Abstract:     work.Slim.Abstract,
				AbstractHash: work.AbstractHash,
			})
		} else {
			abstractsRemoves = append(abstractsRemoves, c.TrackFile)
		}
		if c.Outcome == outcomeNew {
			okNew++
		} else {
			okUpd++
		}
	}

	// ── 8. One catalog write for the whole run ───────────────────
	if len(patches) > 0 {
		// No inserts: this tool never creates tracks, it only attaches
		// companions to tracks the catalogue already knows.
		report, err := store.ApplyChanges(ctx, patches, nil)
		if err != nil {
			log.Printf("CATALOG WRITE FAILED: %v", err)
			log.Printf("R2 metadata is updated but the catalog is stale. " +
				"Trigger a regeneration (start the server, or POST /api/start-crawl) " +
				"to rebuild it from R2 metadata.")
		} else if report != nil {
			bulk.Say("\nCatalog: %d updated\n", report.Updated)
		}
	} else {
		bulk.Say("\nNo catalog changes needed.\n")
	}

	// ── 9. One abstract-index write for the whole run ────────────
	//
	// Runs even when the catalog write failed: the two tiers are
	// architecturally independent, and the next server-side reconcile
	// re-derives the catalogue from R2 anyway.
	if len(abstractsUpserts) > 0 || len(abstractsRemoves) > 0 {
		report, err := abstractsStore.ApplyChanges(ctx, abstractsUpserts, abstractsRemoves)
		if err != nil {
			log.Printf("ABSTRACTS WRITE FAILED: %v", err)
			log.Printf("R2 objects and catalog are updated but the abstracts " +
				"index is stale. Trigger a regeneration (start the server, or " +
				"POST /api/start-crawl) to rebuild it.")
		} else if report != nil {
			bulk.Say("Abstracts: %d upserted, %d removed\n", report.Upserted, report.Removed)
		}
	}

	// ── 10. Summary ──────────────────────────────────────────────
	bulk.Say("\n=== BULK UPLOAD (STT) COMPLETE ===\n")
	bulk.Say("🟢 NEW (uploaded):        %d\n", okNew)
	bulk.Say("🟡 CHANGED (updated):     %d\n", okUpd)
	bulk.Say("⚪ UNCHANGED (skip):      %d\n", nSkip)
	bulk.Say("🔒 REVIEWED (skipped):    %d\n", nRev)
	bulk.Say("🔵 NOT IN CATALOGUE:      %d\n", nNotInCat)
	bulk.Say("❌ REJECTED:              %d\n", nRej)
	bulk.Say("❌ FAILED:                %d\n", len(failed))

	if len(failed) > 0 {
		bulk.Say("\n❌ Failed (%d):\n", len(failed))
		for i, fn := range failed {
			if i >= 20 {
				bulk.Say("    … and %d more (see log)\n", len(failed)-20)
				break
			}
			bulk.Say("    %s\n", fn)
		}
	}

	if code := exitCode(problems, len(failed)); code != 0 {
		os.Exit(code)
	}
}

// ─────────────────────────────────────────────────────────────

// Outcome classes for one pack. The wording matches the plan and the
// summary so the operator sees the same word in both places.
const (
	outcomeNew            = "NEW"
	outcomeUpdate         = "UPDATE"
	outcomeSkip           = "SKIP"
	outcomeReviewed       = "REVIEWED" // differs, but the published copy is reviewed
	outcomeNotInCatalogue = "NOT IN CATALOGUE"
	outcomeRejected       = "REJECTED"
)

// candidate is one pack's classification, decided before any write.
type candidate struct {
	PackFile    string // "<stem>.stt.json" — as found on disk
	TrackFile   string // "<stem>.mp3" — the catalogue key
	Outcome     string
	Reason      string // why NOT IN CATALOGUE / REJECTED / REVIEWED
	OldSTTHash  string
	OldSlimHash string
	Prepared    *stt.PreparedCompanion // nil unless validation passed
}

// resolveOrDie resolves a required parameter; a missing value is a
// usage error (exit 2, per the agreed exit-code scheme).
func resolveOrDie(spec params.Spec, val string, changed bool) string {
	v, err := params.Resolve(spec, val, changed)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	return v
}

// scanSTTDir returns the names of the "*.stt.json" files in dir,
// exactly as stored (case is the disk's case). Non-recursive: a pack in
// a subdirectory is not a candidate.
func scanSTTDir(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if strings.HasSuffix(strings.ToLower(e.Name()), ".stt.json") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	return names, nil
}

// deriveTrackName maps a pack filename to its target MP3 name:
// "<stem>.stt.json" -> "<stem>.mp3".
func deriveTrackName(packName string) (string, error) {
	if !strings.HasSuffix(packName, ".stt.json") {
		return "", fmt.Errorf("%q does not end in .stt.json", packName)
	}
	stem := strings.TrimSuffix(packName, ".stt.json")
	if stem == "" {
		return "", fmt.Errorf("%q has an empty stem", packName)
	}
	return stem + ".mp3", nil
}

// nearMissCatalogueName returns the catalogue entry that differs from
// name only by case, or "" when there is none. Used to explain an
// exact-case miss: NTFS would have resolved the file silently, so the
// operator needs to see which name the catalogue actually holds.
func nearMissCatalogueName(index map[string]map[string]string, name string) string {
	for existing := range index {
		if strings.EqualFold(existing, name) {
			return existing
		}
	}
	return ""
}

// decideOutcome is the pure classification step: it turns the hashes
// and review state into an outcome, with no I/O. Split out so it can be
// tested without constructing a valid pack or touching R2.
func decideOutcome(existingSTTHash, newSTTHash, existingReviewed string, forceReviewed bool) string {
	switch {
	case existingSTTHash == "":
		return outcomeNew
	case existingSTTHash == newSTTHash:
		return outcomeSkip
	case existingReviewed == "true" && !forceReviewed:
		return outcomeReviewed
	default:
		return outcomeUpdate
	}
}

// classifyPack resolves one pack's outcome.
//
// The catalogue lookup runs BEFORE validation, so a pack for an unknown
// lecture is reported as NOT IN CATALOGUE without paying for a full
// parse — and a malformed pack for a known lecture is then reported as
// REJECTED rather than silently comparing an unusable hash.
func classifyPack(
	packName string,
	raw []byte,
	index map[string]map[string]string,
	forceReviewed bool,
) candidate {
	c := candidate{PackFile: packName}

	trackName, err := deriveTrackName(packName)
	if err != nil {
		c.Outcome = outcomeRejected
		c.Reason = err.Error()
		return c
	}
	c.TrackFile = trackName

	row, ok := index[trackName]
	if !ok {
		c.Outcome = outcomeNotInCatalogue
		if near := nearMissCatalogueName(index, trackName); near != "" {
			c.Reason = fmt.Sprintf("case mismatch: catalogue has %q", near)
		} else {
			c.Reason = fmt.Sprintf("no %q in the catalogue", trackName)
		}
		return c
	}

	// Validate, hash, and project. The expected audio-hash comes from
	// the catalogue; an empty one makes that gate a no-op, which is
	// correct when neither side has a fingerprint.
	pc, err := stt.PrepareUpload(raw, trackName, row["audio-hash"])
	if err != nil {
		c.Outcome = outcomeRejected
		c.Reason = err.Error()
		return c
	}

	c.OldSTTHash = row["stt-hash"]
	c.OldSlimHash = row["slim-hash"]
	c.Prepared = pc
	c.Outcome = decideOutcome(row["stt-hash"], pc.STTHash, row["stt-reviewed"], forceReviewed)
	if c.Outcome == outcomeReviewed {
		c.Reason = "published copy is marked reviewed (use -force-reviewed to replace)"
	}
	return c
}

// exitCode mirrors bulk-upload's scheme:
//
//	0 = clean
//	1 = completed, but some packs were rejected or review-skipped (data problems)
//	2 = completed, but some failed at runtime
//	3 = both
//
// NOT IN CATALOGUE does not affect the exit code: an unknown lecture is
// a reportable fact, not a data error.
func exitCode(problems, failures int) int {
	code := 0
	if problems > 0 {
		code = 1
	}
	if failures > 0 {
		if code == 1 {
			code = 3
		} else {
			code = 2
		}
	}
	return code
}
