package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/joho/godotenv"

	"github.com/mikebarb/labriideas-publisher/pkg/abstracts"
	"github.com/mikebarb/labriideas-publisher/pkg/cache"
	"github.com/mikebarb/labriideas-publisher/pkg/catalog"
	"github.com/mikebarb/labriideas-publisher/pkg/metadata"
	"github.com/mikebarb/labriideas-publisher/pkg/schema"
	"github.com/mikebarb/labriideas-publisher/pkg/storage"
	"github.com/mikebarb/labriideas-publisher/pkg/stt"
)

// Global storage and cache singletons
var storageClient *storage.Client
var catalogCache *cache.CatalogCache

// The shared catalog store: ONE implementation of the catalog
// read-modify-write lifecycle, used by the update, delete and upload
// handlers (previously three near-identical copies lived inline).
var catalogStore *catalog.Store

// The abstract index is a derferred companion to the catalogue: same
// lifecycle, same ETag revalidation, same RAM cache. A separate cache and
// store keep the two files independent so an abstract update never
// rewrites the larger catalogue cache.
var abstractsCache *cache.CatalogCache
var abstractsStore *abstracts.Store

// Timestamp of the last successful menu.json commit — the baseline
// deploy-status polling compares against, so a SUCCESSFUL OLD build
// (from before this admin's commit) never reads as "deployed".
var lastMenuCommitAt time.Time
var lastMenuCommitMu sync.Mutex

// In-memory store for background crawl tasks
var jobRegistry sync.Map

// Pre-cached schema bytes served to the frontend editor
var menuSchemaBytes []byte

// Auto-crawl guarding. crawlActive is the single-flight lock: many
// simultaneous failures coalesce into ONE crawl. lastAutoCrawl is the
// cooldown: a crawl that FAILED to produce the catalog must not be
// immediately re-triggered by every subsequent request.
//
// ─── Crawl single-flight coordination ───
//
// crawlMu guards every field below. crawlActive is the authority; the
// other three are derived state and must only be read or written while
// holding it.
//
// INVARIANT: crawlActive == true implies activeCrawlJobID names a job
// that is present in jobRegistry and still running. Both are published
// inside one critical section by startCrawlLocked(), which is the only
// place that sets them.
var crawlMu sync.Mutex
var crawlActive bool
var activeCrawlJobID string

// pendingCrawlRerun collapses every request that arrived while a
// crawl was in flight into ONE extra pass. It is deliberately a
// boolean, not a queue: if five metadata writes land during a
// single crawl, one more pass after it publishes all five, and a
// queue would only buy redundant extra enumerations.
var pendingCrawlRerun bool
var pendingCrawlReason string

// crawlWorkerFunc is the seam between the coordination layer
// (requestCrawl / runCrawlJob) and the crawl itself.
//
// Production code must NEVER assign this. It exists solely so tests can
// substitute a deterministic stub and exercise the coordination rules
// (join, collapse, deferral, terminal-state ownership) without R2, without
// a running server, and without timing dependence on a real crawl.
//
// Declared as a var rather than a plain func call so a test can swap it and
// restore it with defer.
var crawlWorkerFunc = startCrawlWorker

var lastAutoCrawl time.Time

// crawlSeq guarantees unique job IDs even when two crawls start within the
// same clock tick.
//
// WHY THIS EXISTS: job IDs were derived from time.Now().UnixNano() alone.
// Windows' clock resolution is coarse (often 0.5-15ms), so two calls in the
// same tick return identical values — observed in practice as a manual crawl
// and an automatic regeneration sharing one ID. A collision is not cosmetic:
// startCrawlLocked Stores the new job at the same key, silently overwriting
// the first job's registry entry, so anything polling the first ID begins
// reading the second job's progress.
//
// A monotonic counter makes the ID unique regardless of clock behaviour.
var crawlSeq atomic.Uint64

// newCrawlJobID returns a collision-free job identifier.
func newCrawlJobID() string {
	return fmt.Sprintf("crawl-%d-%d", time.Now().UnixNano(), crawlSeq.Add(1))
}

// autoCrawlCooldown bounds how often a missing catalog can trigger a
// regeneration, so a persistently broken environment cannot spawn an
// endless sequence of crawls.
const autoCrawlCooldown = 10 * time.Minute

// Request Payloads
type MetadataUpdateRequest struct {
	Filename string            `json:"filename"`
	Metadata map[string]string `json:"metadata"`
}

// UploadTrackRequest defines the metadata payload sent alongside the file
type UploadTrackRequest struct {
	Filename string            `json:"filename"`
	Metadata map[string]string `json:"metadata"`
}

// startCrawlLocked registers a job and spawns its runner.
//
// PRECONDITION: the caller holds crawlMu AND has already set
// crawlActive = true. Registration and the active flag must be published
// atomically — if a caller set the flag, released the lock, and only then
// registered, another caller could pass its own "is it active?" test in
// that window and start a second crawl.
//
// auto is threaded through to runCrawlJob so the exit can decide whether
// to stamp lastAutoCrawl. It is a parameter rather than package state
// because a re-run inside runCrawlJob is the same kind as the pass that
// started it.
func startCrawlLocked(message string, auto bool) string {
	jobID := newCrawlJobID()
	activeCrawlJobID = jobID

	jobRegistry.Store(jobID, &CrawlJob{
		ID:       jobID,
		Status:   "running",
		Progress: 0,
		Message:  message,
	})

	go runCrawlJob(jobID, auto)
	return jobID
}

// runCrawlJob executes the crawl and keeps the job open across any re-run
// requested while this one was in flight.
//
// WHY THE LOOP: a crawl reads R2, then writes catalog.json.gz wholesale and
// reconciles abstracts.json.gz. If an upload or metadata write lands after
// this crawl took its R2 listing snapshot but before it published, the
// published catalogue lacks that change. Refusing the second request would
// silently drop it. Collapsing all mid-crawl requests into one extra pass
// keeps the cost bounded while guaranteeing the final write reflects
// everything that happened.
//
// WHY THE SAME JOB ID: an existing poller (cmd/bulk-delete polls
// /api/crawl-status until progress reaches 100 and treats that as "the
// catalogue is written and authoritative"). Reporting the extra pass as a
// separate job would let that poller return at the first pass's 100% — i.e.
// exactly when its verification could observe a stale catalogue. One job
// ID, one final terminal state.
//
// auto distinguishes an automatic regeneration from a manual crawl for ONE
// purpose: whether to stamp lastAutoCrawl (see the comment at the exit).
func runCrawlJob(jobID string, auto bool) {
	for {
		crawlWorkerFunc(jobID) // one full pass; writes no terminal success state

		crawlMu.Lock()
		rerun := pendingCrawlRerun
		reason := pendingCrawlReason
		pendingCrawlRerun = false
		pendingCrawlReason = ""

		if !rerun {
			// Final pass. Publish the terminal state now, and only now:
			// every previous pass deliberately left Status as "running"
			// so a poller could never observe completion of a pass that
			// was about to be superseded.
			//
			// GUARD: a failed pass already wrote Status = "failed" inside
			// startCrawlWorker's finish closure. Overwriting it here would
			// report a failed crawl as a success, and the cooldown would
			// then suppress the retry that failure calls for.
			if v, ok := jobRegistry.Load(jobID); ok {
				if job, ok := v.(*CrawlJob); ok && job.Status != "failed" {
					job.Status = "completed"
					job.Progress = 100
					jobRegistry.Store(jobID, job)
				}
			}

			crawlActive = false
			activeCrawlJobID = ""

			// lastAutoCrawl records when an AUTOMATIC regeneration last
			// RAN — success OR failure — matching the pre-5g behaviour.
			//
			// It is deliberately stamped on failure too: a broken
			// credential or an R2 outage must not be retried in a tight
			// loop by every subsequent metadata write. The cooldown is a
			// rate limiter, not a success marker.
			//
			// It is NOT stamped for manual crawls. A manual crawl is an
			// operator action; the next automatic trigger after it is
			// genuine — a metadata write or a delete-sync failure that the
			// manual crawl did not address.
			if auto {
				lastAutoCrawl = time.Now()
			}
			crawlMu.Unlock()
			return
		}

		// A re-run is needed. If the pass that just finished FAILED, do not
		// retry immediately: a persistent failure would otherwise be
		// attempted twice back to back. Leave the change to the next
		// trigger and say so — a silent drop is worse than a logged
		// deferral.
		failed := false
		if v, ok := jobRegistry.Load(jobID); ok {
			if job, ok := v.(*CrawlJob); ok && job.Status == "failed" {
				failed = true
			}
		}
		if failed {
			crawlActive = false
			activeCrawlJobID = ""
			crawlMu.Unlock()
			log.Printf("[crawl %s] re-run requested during a failed pass (%s); deferring to the next trigger", jobID, reason)
			return
		}

		// Reset to running BEFORE the next pass. finish no longer writes a
		// success status, so there is nothing to un-write; this only
		// restores progress, because the previous pass left it at 100.
		if v, ok := jobRegistry.Load(jobID); ok {
			if job, ok := v.(*CrawlJob); ok {
				job.Status = "running"
				job.Progress = 0
				job.Message = "Re-running crawl (change arrived mid-run): " + reason
				jobRegistry.Store(jobID, job)
			}
		}
		crawlMu.Unlock()

		log.Printf("[crawl %s] change arrived during the crawl (%s); re-running once to publish it", jobID, reason)
	}
}

// requestCrawl is the single entry point for starting a manual crawl.
//
// Every caller must come through here: startCrawlHandler, and anything
// added later. Before this existed, startCrawlHandler spawned its worker
// directly and never set crawlActive, so a manual /api/start-crawl could
// run in parallel with an automatic regeneration — two full R2
// enumerations and two competing wholesale writes of catalog.json.gz.
//
// Returns the job ID to poll and whether this call actually started it.
// When a crawl is already running, the caller JOINS that job: the
// returned ID is the existing job's, so the caller keeps polling the same
// /api/crawl-status endpoint with no protocol change.
//
// LOCK DISCIPLINE: one acquisition, one deferred release. startCrawlLocked
// is called while holding it (its precondition), and the spawned goroutine
// takes its OWN lock later — that is a separate acquisition, not a release
// of this one.
func requestCrawl(reason string) (jobID string, started bool) {
	crawlMu.Lock()
	defer crawlMu.Unlock()

	if crawlActive {
		// Join rather than duplicate. Record that one extra pass is needed
		// after the current one, because this request exists precisely
		// because something changed — and the in-flight crawl may have
		// snapshotted R2 before that change landed.
		pendingCrawlRerun = true
		pendingCrawlReason = reason
		log.Printf("[crawl] joining job %s instead of starting another (%s)", activeCrawlJobID, reason)
		return activeCrawlJobID, false
	}

	crawlActive = true
	jobID = startCrawlLocked("Manual crawl: "+reason, false)
	log.Printf("[ADMIN] Crawl started: job %s (%s)", jobID, reason)
	return jobID, true
}

// maybeTriggerRegeneration starts an asynchronous catalogue regeneration
// if none is running AND the cooldown has elapsed. It is the recovery path
// for a MISSING catalogue or abstracts index: both are derivable
// artefacts, so one regeneration restores the hot-patch surface and the
// public read path. Returns the job ID, or "" when suppressed.
//
// BEHAVIOUR CHANGE (deliberate): when a crawl is ALREADY running, this
// used to log and return "". It now records a pending re-run instead.
// Refusing was unsafe in a specific case: an upload whose metadata write
// failed calls this, and the in-flight crawl may have taken its R2
// snapshot before that metadata landed — refusing meant the published
// catalogue silently lacked the change until some later, unrelated
// trigger. One extra pass is cheap next to a stale publication.
//
// The cooldown applies only when NOT already running, which preserves its
// original purpose: rate-limiting repeated self-healing triggers, not
// serialising work that is already serialised by crawlActive.
//
// LOCK DISCIPLINE: crawlMu is acquired exactly ONCE and released by a
// single deferred Unlock. Do NOT add an explicit Unlock anywhere in this
// function — mixing defer with a manual Unlock causes "sync: unlock of
// unlocked mutex", a fatal error that cannot be recovered.
func maybeTriggerRegeneration(reason string) string {
	crawlMu.Lock()
	defer crawlMu.Unlock()

	if crawlActive {
		pendingCrawlRerun = true
		pendingCrawlReason = "automatic: " + reason
		log.Printf("Regeneration already in progress; a re-run will follow (%s)", reason)
		return activeCrawlJobID
	}
	if !lastAutoCrawl.IsZero() && time.Since(lastAutoCrawl) < autoCrawlCooldown {
		log.Printf("Regeneration cooldown active (%.0f minute window); not starting another (%s)",
			autoCrawlCooldown.Minutes(), reason)
		return ""
	}

	crawlActive = true
	jobID := startCrawlLocked("Automatic regeneration: "+reason, true)
	log.Printf("[ADMIN] Automatic catalog regeneration triggered (%s): job %s", reason, jobID)
	return jobID
}

// CrawlJob represents the state of an asynchronous crawl task
type CrawlJob struct {
	ID       string `json:"id"`
	Status   string `json:"status"` // "running", "completed", "failed"
	Progress int    `json:"progress"`
	Message  string `json:"message"`
}

// Root-level validation contract derived from the schema — populated
// at startup, used by updateMenuHandler's structural gate. Single
// source of truth: the required root keys come from the schema's
// "required" array, so schema revisions automatically update the
// deploy gate with no Go code changes.
var menuSchemaRequiredKeys []string

func init() {
	var err error
	// Read and verify menu JSON schema at application startup
	menuSchemaBytes, err = os.ReadFile("pkg/schema/menu.schema.json")
	if err != nil {
		log.Printf("⚠️  WARNING: Could not load pkg/schema/menu.schema.json: %v", err)
		return
	}

	// Parse the schema's TOP-LEVEL contract only — we are not a full
	// JSON Schema validator (the browser editor already does that via
	// codemirror-json-schema). We extract the root "required" keys so
	// the deploy gate enforces exactly what the schema declares,
	// instead of a hard-coded key list that can drift from the schema.
	var schemaDoc struct {
		Required []string `json:"required"`
	}
	if err := json.Unmarshal(menuSchemaBytes, &schemaDoc); err != nil {
		log.Printf("⚠️  WARNING: menu.schema.json is not valid JSON — root-key gate will use fallback: %v", err)
		return
	}
	menuSchemaRequiredKeys = schemaDoc.Required
}

func main() {
	err := godotenv.Load()
	if err != nil {
		log.Println("No .env file found, relying on system env vars")
	}
	// --- NEW: Initialize Auth system ---
	InitAuth()
	if len(adminPasswords()) == 0 {
		log.Println("⚠️  WARNING: ADMIN_PASSWORDS is empty — browser login will fail.")
	}
	if len(adminAPITokens()) == 0 {
		log.Println("⚠️  WARNING: ADMIN_API_TOKENS is empty — CLI tools will be rejected.")
	}

	accessKey := os.Getenv("R2_ACCESS_KEY_ID")
	secretKey := os.Getenv("R2_SECRET_ACCESS_KEY")
	accountID := os.Getenv("R2_ACCOUNT_ID")
	bucketName := os.Getenv("R2_BUCKET_NAME")

	cfg, err := config.LoadDefaultConfig(context.TODO(),
		config.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(accessKey, secretKey, "")),
		config.WithRegion("auto"),
	)
	if err != nil {
		log.Fatalf("Failed to load config: %v", err)
	}

	// 1. Get the Port from the environment (Render provides this)
	// If it's not set (like on your local machine), default to 8080
	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}

	// Create the raw S3 Client
	s3Client := s3.NewFromConfig(cfg, func(o *s3.Options) {
		o.BaseEndpoint = aws.String("https://" + accountID + ".r2.cloudflarestorage.com")
	})

	// Initialize YOUR Library Client!
	storageClient = storage.NewClient(s3Client, bucketName)
	catalogCache = cache.NewCatalogCache() // Initialize empty cache

	// The shared catalog store. SetOnMissing installs the
	// auto-regeneration hook. The hook is a closure rather than the
	// function itself because maybeTriggerRegeneration returns the job
	// ID (useful to direct callers that want to log it), while the hook
	// contract is fire-and-report-nothing: Store.Load only needs the
	// side effect triggered.
	catalogStore = catalog.NewStore(storageClient, catalogCache)
	catalogStore.SetOnMissing(func(reason string) {
		maybeTriggerRegeneration(reason)
	})

	abstractsCache = cache.NewCatalogCache()
	abstractsStore = abstracts.NewStore(storageClient, abstractsCache)
	abstractsStore.SetOnMissing(func(reason string) {
		// Reuse the regeneration pipeline: a full catalogue crawl ends
		// with ReconcileAbstracts (Step 5d), so a missing index triggers
		// the same self-healing path as a missing catalogue. The shared
		// cooldown limits the cost of repeated requests.
		maybeTriggerRegeneration(reason)
	})

	// Setup HTTP Routes
	mux := http.NewServeMux()

	// --- Public endpoints (no token required) ---
	mux.HandleFunc("/api/catalog", corsMiddleware(catalogHandler))
	mux.HandleFunc("/api/download", corsMiddleware(downloadHandler))
	mux.HandleFunc("/api/schema/menu", corsMiddleware(menuSchemaHandler))
	mux.HandleFunc("/api/schema/catalog", corsMiddleware(catalogSchemaHandler))
	mux.HandleFunc("/api/abstracts", corsMiddleware(abstractsHandler))
	mux.HandleFunc("/api/transcript", corsMiddleware(transcriptHandler))

	// --- Auth endpoints (must be reachable without a token) ---
	mux.HandleFunc("/api/auth/login", corsMiddleware(loginHandler))
	mux.HandleFunc("/api/auth/logout", corsMiddleware(logoutHandler))
	mux.HandleFunc("/api/auth/status", corsMiddleware(authStatusHandler))

	// --- Admin endpoints (Protected: Bearer token or Cookie session required) ---
	// Middleware order: CORS runs first (handles headers/preflight), then Auth (gates access)
	mux.HandleFunc("/api/upload", corsMiddleware(authMiddleware(uploadHandler)))
	mux.HandleFunc("/api/upload-track", corsMiddleware(authMiddleware(uploadTrackHandler)))
	mux.HandleFunc("/api/update-metadata", corsMiddleware(authMiddleware(updateMetadataHandler)))
	mux.HandleFunc("/api/delete-track", corsMiddleware(authMiddleware(deleteTrackHandler)))
	mux.HandleFunc("/api/get-upload-url", corsMiddleware(authMiddleware(getSignedUploadURLHandler)))
	mux.HandleFunc("/api/start-crawl", corsMiddleware(authMiddleware(startCrawlHandler)))
	mux.HandleFunc("/api/crawl-status", corsMiddleware(authMiddleware(crawlStatusHandler)))
	mux.HandleFunc("/api/update-menu", corsMiddleware(authMiddleware(updateMenuHandler)))
	mux.HandleFunc("/api/deploy-status", corsMiddleware(authMiddleware(deployStatusHandler)))
	mux.HandleFunc("/api/upload-stt", corsMiddleware(authMiddleware(uploadSTTHandler)))
	mux.HandleFunc("/api/delete-stt", corsMiddleware(authMiddleware(deleteSTTHandler)))

	// BACKGROUND CACHE WARMUP
	go func() {
		log.Println("Warming up catalog cache...")
		ctx := context.Background()

		// 1. Get ETag from R2
		head, err := storageClient.GetMetadata(ctx, "catalog.json.gz")
		if err != nil {
			// A fresh environment (or deleted catalog) should self-heal
			// at boot rather than waiting for the first admin action —
			// this is arguably the most valuable trigger site, because
			// it covers "deployed to a new/empty bucket".
			var nf *types.NotFound
			if errors.As(err, &nf) {
				maybeTriggerRegeneration("startup warmup: catalog missing")
			} else {
				log.Printf("Cache warmup failed (metadata): %v", err)
			}
			return
		}
		r2ETag := *head.ETag

		// 2. Get compressed bytes from R2
		rawBytes, err := storageClient.GetObjectBytes(ctx, "catalog.json.gz")
		if err != nil {
			log.Printf("Cache warmup failed (download): %v", err)
			return
		}

		// 3. Validate the bytes before caching. A corrupt catalog (plain
		//    text, truncated, or bad gzip) would otherwise be cached and
		//    served until the first mutation detects the failure — the
		//    warmup is the only site that can catch it at boot.
		if err := validateCatalogBytes(rawBytes); err != nil {
			log.Printf("Catalog cache warmup failed (validation): %v", err)
			maybeTriggerRegeneration("startup warmup: catalog corrupt")
			return
		}

		// 4. Update RAM Cache
		catalogCache.Update(r2ETag, rawBytes)
		log.Println("✅ Catalog cache warmed up successfully!")

		// --- abstracts.json.gz warmup (companion to the catalogue) ---
		//
		// The abstract index is optional: lectures may exist before any
		// transcript is published, and the index is created by the first
		// successful ReconcileAbstracts run. A missing index is therefore
		// NOT an error at boot; it is simply "no abstracts yet". It also
		// cannot be repaired by a catalogue crawl alone, so we do not
		// trigger regeneration here.
		headA, err := storageClient.GetMetadata(ctx, "abstracts.json.gz")
		if err != nil {
			var nfA *types.NotFound
			if errors.As(err, &nfA) {
				log.Println("Abstracts index not yet published — nothing to warm")
			} else {
				log.Printf("Abstracts cache warmup failed (metadata): %v", err)
			}
			return
		}
		r2ETagA := *headA.ETag

		rawA, err := storageClient.GetObjectBytes(ctx, "abstracts.json.gz")
		if err != nil {
			log.Printf("Abstracts cache warmup failed (download): %v", err)
			return
		}
		if err := validateAbstractsBytes(rawA); err != nil {
			log.Printf("Abstracts cache warmup failed (validation): %v", err)
			abstractsCache.Clear()
			return
		}
		abstractsCache.Update(r2ETagA, rawA)
		log.Println("✅ Abstracts cache warmed up successfully!")
	}()

	// --- Statistics collector: periodic flush to R2, final flush on shutdown ---
	// NOTE: signal.NotifyContext CAPTURES SIGINT/SIGTERM — once registered,
	// Ctrl+C no longer terminates the process by default. The signal only
	// cancels statsCtx. Therefore main() must observe the shutdown and stop
	// the HTTP server itself (below), or the process hangs forever with the
	// port held open. This is the whole point of the select at the end.
	statsCtx, statsStop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer statsStop()

	// statsDone closes AFTER StartStatsLoop's final flush completes — main
	// waits on it so the server isn't killed mid-flush.
	//statsDone := make(chan struct{})
	//go func() {
	//	StartStatsLoop(statsCtx) // returns after final flush on shutdown
	//	close(statsDone)
	//}()

	// statsDone receives the final flush outcome (true = flushed, false =
	// requeued/failed) when StartStatsLoop returns on shutdown — main waits
	// on it so the server isn't torn down mid-flush, and uses the result
	// for an honest shutdown message.
	statsDone := make(chan bool, 1)
	go func() {
		ok := StartStatsLoop(statsCtx) // true if final flush succeeded
		statsDone <- ok
	}()

	// CHANGED: http.Server instead of http.ListenAndServe — Shutdown()
	// requires a server object; the package-level function can't be stopped.
	srv := &http.Server{Addr: ":" + port, Handler: mux}

	// Run the server in a goroutine so main can supervise both the server
	// and the shutdown signal.
	serverErr := make(chan error, 1)
	go func() { serverErr <- srv.ListenAndServe() }()

	log.Printf("🚀 Server running on http://localhost:%s", port)

	select {
	case err := <-serverErr:
		// The server failed on its own (port bind error, etc.) — fatal.
		// ErrServerClosed is the normal return from Shutdown() and is NOT
		// an error.
		if err != nil && err != http.ErrServerClosed {
			log.Fatalf("Server listener failed: %v", err)
		}
	//case <-statsDone:
	// Signal received AND final stats flush complete. Now stop the
	// HTTP server: Shutdown closes the listener (main's select would
	// otherwise block on it) and waits up to 5s for in-flight requests
	// to finish before returning. Then main returns → process exits.
	//	log.Println("🛑 Shutting down (stats flushed)...")
	//	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	//	defer cancel()
	//	if err := srv.Shutdown(shutdownCtx); err != nil {
	//		log.Printf("Forcing listener close: %v", err)
	//	}
	case flushed := <-statsDone:
		// Signal received AND final stats flush ATTEMPT completed. Now stop
		// the HTTP server: Shutdown closes the listener (main's select
		// would otherwise block on it) and waits up to 5s for in-flight
		// requests to finish before returning. Then main returns → exit.
		if flushed {
			log.Println("🛑 Shutting down (stats flushed cleanly)...")
		} else {
			log.Println("🛑 Shutting down (stats flush failed — events requeued, will be lost at exit)...")
		}
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			log.Printf("Forcing listener close: %v", err)
		}
	}
}

// =============================================================================
// HTTP HANDLERS
// =============================================================================

// --- MENU SCHEMA HANDLER ---
func menuSchemaHandler(w http.ResponseWriter, r *http.Request) {
	if len(menuSchemaBytes) == 0 {
		http.Error(w, "Menu schema not available on server", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(menuSchemaBytes)
}

// requiredMenuKeys returns the root keys the deploy gate enforces.
// Schema-derived when the schema loaded and declared a "required"
// array; hard-coded fallback when the schema file is missing or
// unreadable — the deploy path must never become ungated.
func requiredMenuKeys() []string {
	if len(menuSchemaRequiredKeys) > 0 {
		return menuSchemaRequiredKeys
	}
	// FALLBACK: mirrors the current schema's required roots. Only
	// engages if the schema failed to load at startup (deployment
	// misconfiguration); the startup warning makes that visible.
	return []string{"Topics", "featuredLectures", "Playlists", "schaefferCollection", "Contact L'Abri"}
}

// updateMenuHandler acts as the GitOps CI/CD orchestrator. It performs structural
// sanity checks on incoming menu data and commits it directly to the GitHub repository.
func updateMenuHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// CHANGED: read the RAW request body BEFORE decoding. The decoded map
	// is used for the structural validation gate below (key presence is
	// order-insensitive), but the COMMIT (step 2) now uses the raw bytes.
	// Rationale: unmarshal-then-marshal round-trips through a Go map,
	// which serializes keys ALPHABETICALLY — silently discarding the
	// admin's physical key ordering from the editor. The menu.json
	// consumers (MegaMenu, TopicsTree) render sections in file order, so
	// section reordering in the editor only survives deploy if the commit
	// preserves the original byte order. json.Indent (step 2) reformats
	// whitespace only and never re-sorts keys.
	rawBody, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "Failed to read request body", http.StatusBadRequest)
		return
	}

	// Decode into a map for VALIDATION ONLY. Key order is lost here by
	// design — the gate only checks that required root keys exist, and
	// key-presence is identical regardless of ordering.
	var menuData map[string]interface{}
	if err := json.Unmarshal(rawBody, &menuData); err != nil {
		http.Error(w, "Invalid JSON payload", http.StatusBadRequest)
		return
	}

	// ─── STRUCTURAL VALIDATION GATE (SCHEMA-DRIVEN) ───
	// Required root keys are read from menu.schema.json at startup —
	// the same file served to the browser editor via
	// menuSchemaHandler. Revising the schema (adding a section,
	// renaming a key) automatically revises this gate; the two can no
	// longer drift apart. Deep validation (nested objects, arrays,
	// item fields) remains the editor's job client-side via
	// codemirror-json-schema; this gate enforces only the root-level
	// contract before the payload is committed to GitHub.
	for _, key := range requiredMenuKeys() {
		if _, exists := menuData[key]; !exists {
			http.Error(w, fmt.Sprintf("Schema violation: missing root key '%s'", key), http.StatusBadRequest)
			return
		}
	}

	// ─── GITHUB API COMMIT PIPELINE ───
	owner := os.Getenv("GITHUB_OWNER")
	repo := os.Getenv("GITHUB_REPO")
	branch := os.Getenv("GITHUB_BRANCH")
	if branch == "" {
		branch = "main"
	}
	token := os.Getenv("GITHUB_PAT")
	path := "site/src/data/menu.json"

	if owner == "" || repo == "" || token == "" {
		log.Println("[ERROR] GitHub configuration missing (GITHUB_OWNER, GITHUB_REPO, or GITHUB_PAT)")
		http.Error(w, "Server GitHub integration not configured", http.StatusInternalServerError)
		return
	}

	// 1. Fetch current file SHA from GitHub
	getURL := fmt.Sprintf("https://api.github.com/repos/%s/%s/contents/%s?ref=%s", owner, repo, path, branch)
	getReq, err := http.NewRequestWithContext(r.Context(), "GET", getURL, nil)
	if err != nil {
		http.Error(w, "Failed to create GitHub request", http.StatusInternalServerError)
		return
	}
	getReq.Header.Set("Authorization", "Bearer "+token)
	getReq.Header.Set("Accept", "application/vnd.github.v3+json")

	httpClient := &http.Client{Timeout: 10 * time.Second}
	getResp, err := httpClient.Do(getReq)
	if err != nil || getResp.StatusCode != http.StatusOK {
		log.Printf("GitHub fetch file info failed (status: %d): %v", getResp.StatusCode, err)
		http.Error(w, "Failed to retrieve current menu state from GitHub", http.StatusBadGateway)
		return
	}

	var getResult struct {
		Sha string `json:"sha"`
	}
	json.NewDecoder(getResp.Body).Decode(&getResult)
	getResp.Body.Close()

	// 2. Format JSON and encode to Base64
	// CHANGED: json.Indent on the RAW body instead of json.MarshalIndent
	// on the decoded map. MarshalIndent re-sorts all map keys
	// alphabetically (Go maps are unordered); json.Indent only
	// normalizes whitespace (indentation/newlines) and preserves key
	// order byte-for-byte — so the admin's section ordering from the
	// editor survives the commit. Note json.Indent also re-validates
	// the JSON (it errors on malformed input), a harmless second check
	// given Unmarshal already passed.
	var formattedBuffer bytes.Buffer
	if err := json.Indent(&formattedBuffer, rawBody, "", "  "); err != nil {
		http.Error(w, "Failed to serialize JSON for commit", http.StatusInternalServerError)
		return
	}
	// Append newline to match standard POSIX file conventions
	formattedJSON := append(formattedBuffer.Bytes(), '\n')
	encodedContent := base64.StdEncoding.EncodeToString(formattedJSON)

	// 3. Send commit PUT request to GitHub
	putURL := fmt.Sprintf("https://api.github.com/repos/%s/%s/contents/%s", owner, repo, path)
	putPayload := map[string]string{
		"message": "chore(menu): update navigation configuration from admin dashboard",
		"content": encodedContent,
		"sha":     getResult.Sha,
		"branch":  branch,
	}
	putBody, _ := json.Marshal(putPayload)

	putReq, err := http.NewRequestWithContext(r.Context(), "PUT", putURL, bytes.NewBuffer(putBody))
	if err != nil {
		http.Error(w, "Failed to prepare commit request", http.StatusInternalServerError)
		return
	}
	putReq.Header.Set("Authorization", "Bearer "+token)
	putReq.Header.Set("Accept", "application/vnd.github.v3+json")
	putReq.Header.Set("Content-Type", "application/json")

	putResp, err := httpClient.Do(putReq)
	if err != nil || (putResp.StatusCode != http.StatusOK && putResp.StatusCode != http.StatusCreated) {
		log.Printf("GitHub commit failed (status: %d): %v", putResp.StatusCode, err)
		http.Error(w, "Failed to commit changes to GitHub repository", http.StatusBadGateway)
		return
	}
	putResp.Body.Close()

	// Record the commit time — /api/deploy-status uses this to decide
	// whether the latest Cloudflare deployment includes this change.
	lastMenuCommitMu.Lock()
	lastMenuCommitAt = time.Now().UTC()
	lastMenuCommitMu.Unlock()

	log.Printf("[ADMIN] Successfully committed updated menu.json to GitHub on branch %s", branch)

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{
		"status":  "success",
		"message": "Menu committed successfully. Build triggered on Cloudflare.",
	})
}

// deployStatusHandler reports whether the Cloudflare Pages build that
// includes the admin's last menu.json commit has finished. The editor
// polls this after "Save & Deploy" and reloads the page only once the
// NEW build is live — closing the gap where a reload fired before the
// build existed and served the previous (stale) bundle.
//
// Status lives one level deep in the Pages API: the deployment object
// carries created_on, and its latest_stage object carries the live
// status (name: queued/build/deploy, status: idle/active/success/
// failure/canceled). The deployment is complete only when
// latest_stage.status is a terminal state.
//
// Requires env vars: CLOUDFLARE_ACCOUNT_ID, CLOUDFLARE_PROJECT_NAME,
// CLOUDFLARE_API_TOKEN (Pages:Read scope is sufficient).
func deployStatusHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	lastMenuCommitMu.Lock()
	commitAt := lastMenuCommitAt
	lastMenuCommitMu.Unlock()

	if commitAt.IsZero() {
		// No menu commit has happened since the server booted.
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"state": "idle", "message": "No menu deploy in progress."})
		return
	}

	accountID := os.Getenv("CLOUDFLARE_ACCOUNT_ID")
	project := os.Getenv("CLOUDFLARE_PROJECT_NAME")
	token := os.Getenv("CLOUDFLARE_API_TOKEN")
	if accountID == "" || project == "" || token == "" {
		// Misconfiguration must be visible in server logs, not just the
		// editor's "not configured" message.
		log.Println("[ADMIN] Cloudflare status check skipped: environment variables not fully configured.")
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"state": "unknown", "message": "Cloudflare status not configured on server."})
		return
	}

	// Latest deployment for the project (list is newest-first).
	url := fmt.Sprintf("https://api.cloudflare.com/client/v4/accounts/%s/pages/projects/%s/deployments?per_page=1", accountID, project)
	req, err := http.NewRequestWithContext(r.Context(), "GET", url, nil)
	if err != nil {
		http.Error(w, "Failed to build status request", http.StatusInternalServerError)
		return
	}
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		log.Printf("[ADMIN] Cloudflare API request failed (status: %d): %v", resp.StatusCode, err)
		http.Error(w, "Failed to query Cloudflare status", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	// latest_stage is nested one level inside each deployment object.
	var cfResp struct {
		Result []struct {
			CreatedOn   time.Time `json:"created_on"`
			LatestStage struct {
				Name   string `json:"name"`
				Status string `json:"status"`
			} `json:"latest_stage"`
		} `json:"result"`
	}

	bodyBytes, _ := io.ReadAll(resp.Body)
	if err := json.Unmarshal(bodyBytes, &cfResp); err != nil || len(cfResp.Result) == 0 {
		log.Printf("[ADMIN] Failed to parse Cloudflare status response. Raw body: %s", string(bodyBytes))
		http.Error(w, "Failed to parse Cloudflare status", http.StatusBadGateway)
		return
	}

	latest := cfResp.Result[0]

	state := "building"
	message := "Cloudflare build in progress..."

	// latest_stage.status is the CURRENT stage's state. Terminal states:
	// success / failure / canceled. Anything else (active, idle, empty
	// while queued) means the build is still running — keep polling.
	switch strings.ToLower(latest.LatestStage.Status) {
	case "success":
		// The 15s buffer absorbs minor clock skew between Render and
		// Cloudflare so a SUCCESSFUL OLD build never reads as deployed
		// for a commit that just happened.
		if latest.CreatedOn.After(commitAt.Add(-15 * time.Second)) {
			state, message = "deployed", "New build is live."
			// One log line per OUTCOME — the deploy-half of the story the
			// commit log line started. Per-poll logging stays out: the
			// 6-second poll cadence is operational noise.
			log.Printf("[ADMIN] Cloudflare deployment live for menu commit at %s", commitAt.Format(time.RFC3339))
		} else {
			// SUCCESS, but from BEFORE this commit — the build for this
			// commit hasn't appeared as a deployment yet (or was skipped).
			state, message = "pending", "Waiting for the build to start..."
		}
	case "failure":
		state, message = "failed", "Cloudflare build failed — check the Pages dashboard."
		log.Printf("[ADMIN] Cloudflare build FAILED for menu commit at %s", commitAt.Format(time.RFC3339))
	case "canceled":
		state, message = "failed", "Cloudflare build was canceled — check the Pages dashboard."
		log.Printf("[ADMIN] Cloudflare build CANCELED for menu commit at %s", commitAt.Format(time.RFC3339))
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"state": state, "message": message})
}

// normalizeETag strips surrounding whitespace, any RFC 7232 weak prefix
// ("W/"), and surrounding double quotes so ETag equality is resilient across
// proxies, R2's quoted ETags, and clients that send unquoted hex tokens.
//
// The HTTP ETag response header is still emitted verbatim (quoted) per RFC 7232;
// normalization is used only for comparison.
func normalizeETag(etag string) string {
	s := strings.TrimSpace(etag)
	s = strings.TrimPrefix(s, "W/")
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, `"`)
	s = strings.TrimSuffix(s, `"`)
	return strings.TrimSpace(s)
}

// etagsMatch reports whether a client-supplied version token matches the
// authoritative R2 ETag. Rejects empty tokens (including `""`) so a blank
// version can never produce a false 304.
func etagsMatch(clientVersion, r2ETag string) bool {
	c := normalizeETag(clientVersion)
	r := normalizeETag(r2ETag)
	return c != "" && c == r
}

// catalogHandler streams the compressed catalog.json.gz with 304 ETag revalidation.
func catalogHandler(w http.ResponseWriter, r *http.Request) {
	//log.Println("called catalogHandler")
	clientVersion := r.URL.Query().Get("version")
	//fmt.Printf("catalogHandler - clientVersion: %s\n", clientVersion)
	ctx := r.Context()

	// 1. Ask R2 for the current ETag (The Source of Truth)
	head, err := storageClient.GetMetadata(ctx, "catalog.json.gz")
	var nf *types.NotFound
	if err != nil {
		if errors.As(err, &nf) {
			// The catalog is missing: a regeneration is already triggered
			// (or running). This is a rebuild-in-progress state, not a
			// server fault — the editor should retry, not treat it as a
			// crash. 503 + Retry-After tells the editor the difference.
			maybeTriggerRegeneration("public catalog request: catalog missing")
			w.Header().Set("Retry-After", "30")
			http.Error(w, "Catalog is being regenerated; try again shortly", http.StatusServiceUnavailable)
			return
		}
		log.Printf("Error heading catalog: %v", err)
		http.Error(w, "Failed to read catalog", http.StatusInternalServerError)
		return
	}

	var r2ETag string
	if head.ETag != nil {
		r2ETag = *head.ETag
	}

	// Tell browsers and intermediate caches to revalidate on every request
	// rather than heuristically caching a cold-start ?version= response.
	w.Header().Set("Cache-Control", "no-cache")

	// 2. If client version matches R2 ETag (quoted, unquoted, or weak), up to date!
	if etagsMatch(clientVersion, r2ETag) {
		w.Header().Set("ETag", r2ETag)
		w.WriteHeader(http.StatusNotModified) // 304
		return
	}

	// 3. Client needs an update. Let's check our Go Server Cache.
	cachedETag, cachedBytes := catalogCache.Get()
	// 4. If Go Cache is stale or empty, fetch fresh bytes from R2
	if cachedETag != r2ETag || len(cachedBytes) == 0 {
		//log.Println("Go Server Cache Miss. Fetching catalog from R2...")
		freshBytes, err := storageClient.GetObjectBytes(ctx, "catalog.json.gz")
		if err != nil {
			http.Error(w, "Failed to fetch catalog from R2", http.StatusInternalServerError)
			return
		}
		// Update the Go Server RAM Cache
		catalogCache.Update(r2ETag, freshBytes)
		cachedETag = r2ETag
		cachedBytes = freshBytes
	}

	// 5. Stream the compressed bytes to the client
	// CHANGED: Tell the browser it's a binary blob, NOT auto-decompressing gzip
	w.Header().Set("Content-Type", "application/octet-stream")
	// REMOVED: w.Header().Set("Content-Encoding", "gzip")
	// Tell the browser it's JSON, but it's Gzipped (Browser will auto-decompress!)
	//w.Header().Set("Content-Type", "application/json")
	//w.Header().Set("Content-Encoding", "gzip")

	w.Header().Set("ETag", cachedETag) // Send the ETag so the client can save it
	w.Write(cachedBytes)

}

// abstractsHandler streams abstracts.json.gz with ETag revalidation,
// mirroring catalogHandler. The abstract index is derived and may not
// exist yet on a fresh deployment (no transcript published): that is a
// legitimate "no abstracts yet" state, not an error, so the handler
// still returns 503 + Retry-After to give the regeneration chain a
// chance to create the index instead of surfacing a scary error string
// to the browser.
func abstractsHandler(w http.ResponseWriter, r *http.Request) {
	clientVersion := r.URL.Query().Get("version")
	ctx := r.Context()

	head, err := storageClient.GetMetadata(ctx, "abstracts.json.gz")
	var nf *types.NotFound
	if err != nil {
		if errors.As(err, &nf) {
			// Reuse the regeneration chain: catalogue crawl then
			// ReconcileAbstracts (Step 5d). Until that completes, the
			// browser sees 503 and retries, which is the same contract
			// used for a missing catalogue.
			maybeTriggerRegeneration("public abstracts request: abstracts index missing")
			w.Header().Set("Retry-After", "30")
			http.Error(w, "Abstracts index is being regenerated; try again shortly", http.StatusServiceUnavailable)
			return
		}
		log.Printf("Error heading abstracts: %v", err)
		http.Error(w, "Failed to read abstracts", http.StatusInternalServerError)
		return
	}

	var r2ETag string
	if head.ETag != nil {
		r2ETag = *head.ETag
	}

	w.Header().Set("Cache-Control", "no-cache")

	if etagsMatch(clientVersion, r2ETag) {
		w.Header().Set("ETag", r2ETag)
		w.WriteHeader(http.StatusNotModified) // 304
		return
	}

	cachedETag, cachedBytes := abstractsCache.Get()
	if cachedETag != r2ETag || len(cachedBytes) == 0 {
		freshBytes, err := storageClient.GetObjectBytes(ctx, "abstracts.json.gz")
		if err != nil {
			http.Error(w, "Failed to fetch abstracts from R2", http.StatusInternalServerError)
			return
		}
		abstractsCache.Update(r2ETag, freshBytes)
		cachedETag = r2ETag
		cachedBytes = freshBytes
	}

	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("ETag", cachedETag)
	w.Write(cachedBytes)
}

// transcriptHandler returns a short-lived signed URL for the slim
// working file of a specific lecture. Public, but deliberately narrow:
// only the companion slim object is ever signed for browser consumption.
// The canonical pack (.stt.json.gz) and the two global indexes
// (catalog.json.gz, abstracts.json.gz) are never signed through here.
//
// The query parameter is the exact MP3 filename so the caller can pass
// the same identifier used everywhere else in the catalogue, rather than
// having to remember the .slim.json.gz suffix or derive the stem
// themselves. The suffix is added here.
func transcriptHandler(w http.ResponseWriter, r *http.Request) {
	filename := r.URL.Query().Get("file")
	if filename == "" {
		http.Error(w, "Missing 'file' query parameter", http.StatusBadRequest)
		return
	}

	// Derive and validate the slim key from the exact MP3 filename. A
	// filename that is not <stem>.mp3 cannot have a slim companion; the
	// caller is told plainly rather than having a signed URL handed back
	// for a key that will 404.
	slimKey, err := stt.SlimKey(filename)
	if err != nil {
		http.Error(w, "Invalid filename", http.StatusBadRequest)
		return
	}

	// HEAD before signing. This is the one place the pattern differs
	// from downloadHandler, because a slim file can legitimately be
	// absent when the catalogue has not caught up yet: an admin removed
	// the transcript between the browser loading the catalogue and the
	// user tapping the icon. Returning 404 here gives the browser a
	// clear "transcript no longer available" instead of a signed URL
	// that fails on fetch.
	if _, err := storageClient.GetMetadata(r.Context(), slimKey); err != nil {
		var nf *types.NotFound
		if errors.As(err, &nf) {
			http.Error(w, "No transcript available for this lecture", http.StatusNotFound)
			return
		}
		log.Printf("Error heading slim %s: %v", slimKey, err)
		http.Error(w, "Failed to check transcript availability", http.StatusInternalServerError)
		return
	}

	url, err := storageClient.GetDownloadURL(r.Context(), slimKey, 5*time.Minute)
	if err != nil {
		http.Error(w, "Failed to generate signed URL", http.StatusInternalServerError)
		log.Printf("Error signing transcript URL for %s: %v", filename, err)
		return
	}

	stats.Record(Event{Kind: "transcript_view", File: filename, IP: clientIP(r)})

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"url": url})
}

// catalogSchemaHandler serves the authoritative catalog schema: the full
// field list, its writable/derived classification, and a checksum over a
// canonical (sorted, deduplicated, newline-joined) form.
//
// It is the single source of truth for the CLI tools: they fetch this at
// startup rather than compiling a copy of schema.go, so a stale binary
// can never silently disagree with the server about which fields exist.
// The checksum is compared (not a version number): "same or different;
// rectify if different" is all the contract requires.
//
// Public by design: the field list is not sensitive, and an
// unauthenticated dry-run (diffing a CSV against the catalog) must be
// possible without admin credentials.
func catalogSchemaHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"fields":    schema.CatalogSchema,
		"writable":  schema.CatalogSchemaWritable,
		"derived":   schema.CatalogSchemaDerived,
		"companion": schema.CatalogSchemaCompanion,
		"checksum":  schema.Checksum(),
	})
}

// --- TRANSPORT LAYER (HTTP Handlers) ---

// downloadHandler generates short-lived presigned URLs for track audio and logs stats.
func downloadHandler(w http.ResponseWriter, r *http.Request) {
	fileName := r.URL.Query().Get("file")
	if fileName == "" {
		http.Error(w, "Missing 'file' query parameter", http.StatusBadRequest)
		return
	}

	// Restrict to audio only. This endpoint is the general "get me an
	// audio file" path; disguising it as a companion or index endpoint
	// would break the deliberate separation between audio download and
	// transcript fetch. Transcript slim files are served by
	// /api/transcript, and the canonical pack and index files are never
	// signed on any public route.
	if !strings.HasSuffix(strings.ToLower(fileName), ".mp3") {
		http.Error(w, "Only .mp3 files can be downloaded", http.StatusBadRequest)
		return
	}

	// Ask the library for the URL
	url, err := storageClient.GetDownloadURL(r.Context(), fileName, 5*time.Minute)
	if err != nil {
		// Note: The library automatically skips .json files and folders
		http.Error(w, "Failed to generate signed URL", http.StatusInternalServerError)
		log.Printf("Error signing downloadURL: %v", err)
		return
	}

	// Usage statistics: what was requested, from where, when. The primary
	// public-usage signal. Catalog fetches are deliberately NOT logged —
	// they fire on every page load and would be pure noise.
	stats.Record(Event{Kind: "track_download", File: fileName, IP: clientIP(r)})

	response := map[string]string{"url": url}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(response)
}

func uploadHandler(w http.ResponseWriter, r *http.Request) {
	// 1. Limit upload size to 50MB to protect your server
	r.ParseMultipartForm(50 << 20) // 50MB limit

	// 2. Get the file from the form data (key name: "file")
	file, header, err := r.FormFile("file")
	if err != nil {
		http.Error(w, "Failed to get file from request", http.StatusBadRequest)
		return
	}
	defer file.Close()

	// 3. Get metadata from form data
	title := r.FormValue("title")
	artist := r.FormValue("artist")
	audioHash := r.FormValue("audio-hash")

	metadata := map[string]string{
		"title":      title,
		"artist":     artist,
		"audio-hash": audioHash, // Saves the fingerprint to R2
	}

	// 4. Call the library to upload!
	err = storageClient.UploadFile(r.Context(), header.Filename, header.Size, file, metadata)
	if err != nil {
		http.Error(w, "Failed to upload file to R2", http.StatusInternalServerError)
		log.Printf("Error uploading: %v", err)
		return
	}

	//5. Return success
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": "success", "file": header.Filename})
}

// updateMetadataHandler processes a request from the admin UI to overwrite
// the custom metadata for a specific track in R2.
// Because R2 does not allow patching metadata directly, this triggers a
// server-side "Copy-Over-Self" operation via the storage client.
// The catalog is then hot-patched through the shared store, in the same
// request: step 1 (R2 metadata) and step 2 (catalog) are both durable
// before the response is sent.

func updateMetadataHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req MetadataUpdateRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	if req.Filename == "" {
		http.Error(w, "Filename is required", http.StatusBadRequest)
		return
	}

	// ─── Schema filtering boundary ───
	// This filter covers both consumers of req.Metadata: the R2
	// metadata write AND the catalog hot-patch. It enforces the same
	// rules as the creation path's filter (uploadTrackHandler), so both
	// paths produce the same R2 shape — the only difference is the
	// treatment of an empty value, which on this EDIT path is an
	// explicit deletion instruction (on creation it means merely
	// "not provided" and is dropped).
	//
	// 1. SCHEMA: only fields in CatalogSchema survive (permissive drop
	//    of non-schema pollution).
	// 2. NOT CUSTOM METADATA: filename and hash are excluded. filename
	//    IS the object key — storing it as metadata duplicates the key.
	//    hash IS the ETag — storing it would contradict the value the
	//    crawler observes.
	// 3. DERIVED, NEVER AUTHORED: audio-hash is rejected here. The
	//    server's merge (inside UpdateMetadata) preserves the object's
	//    existing fingerprint; a client-supplied value could overwrite
	//    it BEFORE the store's PatchTrack guard ever runs, because the
	//    R2 write happens first. Creation is the one legitimate supply
	//    point, and that path's filter does NOT reject it.
	// 4. DELETION CONTRACT: an empty writable value is an explicit
	//    instruction to REMOVE the field from R2. It is captured in
	//    `deletes` for the catalog (which writes "" per the dense
	//    invariant) while the merged map conveys the same intent to
	//    UpdateMetadata (where empty means remove).
	// 5. TRIM: values are trimmed — header transport strips edge
	//    whitespace anyway, so trimming here keeps the verification
	//    step's sent-vs-stored comparison in agreement with what R2
	//    can hold.
	filtered := make(map[string]string, len(req.Metadata))
	var deletes []string
	for _, field := range schema.CatalogSchema {
		if field == "filename" || field == "hash" || schema.IsDerived(field) {
			continue
		}
		if v, ok := req.Metadata[field]; ok {
			v = strings.TrimSpace(v)
			filtered[field] = v
			if v == "" {
				deletes = append(deletes, field)
			}
		}
	}
	req.Metadata = filtered

	ctx := r.Context()

	// 1. Update the MP3's metadata in R2 (copy-based: the body never
	//    leaves R2). If this fails, NOTHING has changed — the caller
	//    should retry, so this is a hard 500, not a partial.
	if err := storageClient.UpdateMetadata(ctx, req.Filename, req.Metadata); err != nil {
		log.Printf("Failed to update metadata for %s: %v", req.Filename, err)
		http.Error(w, "Failed to update metadata", http.StatusInternalServerError)
		return
	}

	// 2. HOT PATCH — the step that was missing. R2 metadata is already
	//    updated (step 1 succeeded); the catalog must now reflect it in
	//    the same request, before the response is sent.
	found, err := catalogStore.PatchTrack(ctx, req.Filename, req.Metadata, deletes)
	if err != nil {
		detail := "R2 metadata updated; catalog sync failed — automatic regeneration triggered"
		if errors.Is(err, catalog.ErrCatalogMissing) {
			// Load already fired the onMissing hook; no explicit trigger needed.
			detail = "R2 metadata updated; catalog missing — automatic regeneration started"
		} else {
			// F3: transient write failure (corrupt gzip, R2 error). The
			// catalog is stale as of this moment; regeneration repairs it.
			maybeTriggerRegeneration("catalog sync failed after metadata update: " + req.Filename)
		}
		log.Printf("Metadata updated for %s but catalog sync issue: %v", req.Filename, err)
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{
			"status": "partial",
			"detail": detail,
		})
		return
	}
	if !found {
		// R2 metadata was updated, but the rebuilt catalog has no entry
		// for this filename. Nothing to patch — the catalog's copy is
		// rebuilt from R2 metadata by the next regeneration, which is
		// triggered here so the entry appears automatically.
		log.Printf("[ADMIN] WARNING: R2 metadata updated for %q but catalog has NO matching entry — patch skipped. Regeneration triggered.", req.Filename)
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{
			"status": "partial",
			"detail": "R2 metadata updated; track has no catalog entry — automatic regeneration triggered",
		})
		maybeTriggerRegeneration("catalog entry missing for " + req.Filename)
		return
	}

	// 3. Return Success — same shape as before.
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": "success"})
}

// deleteTrackHandler deletes a single lecture from R2 — the MP3, both
// companion objects (if present), the catalogue entry, and the abstract
// index entry — through the shared store, in that order.
//
// Order mirrors the publisher contract "R2 first, catalogue second":
//
//   1. Delete <stem>.mp3.                     (hard fail — nothing else runs)
//   2. Delete <stem>.stt.json.gz.             (idempotent — missing is fine)
//   3. Delete <stem>.slim.json.gz.            (idempotent — missing is fine)
//   4. Remove the catalogue entry.
//   5. Remove the abstract-index entry.
//
// Every step after 1 is reported as partial on failure rather than
// returning 500, because the primary operation (the MP3) has succeeded.
// The catalogue rebuild that bulk-delete triggers afterwards reconciles
// any partial state, so a transient failure here is safe to retry.
func deleteTrackHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req struct {
		Filename string `json:"filename"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "Invalid request body", http.StatusBadRequest)
		return
	}
	if req.Filename == "" {
		http.Error(w, "Filename is required", http.StatusBadRequest)
		return
	}

	ctx := r.Context()

	// 1. Delete the object from R2. If this fails, nothing has changed
	//    and the caller should retry — hard 500, not partial.
	if err := storageClient.DeleteObject(ctx, req.Filename); err != nil {
		log.Printf("Failed to delete %s from R2: %v", req.Filename, err)
		http.Error(w, "Failed to delete from R2", http.StatusInternalServerError)
		return
	}

	// 2. Delete companion objects. R2 DeleteObject is idempotent: a
	//    missing key is not an error. A track that never had a
	//    transcript simply hits two no-ops here. The keys are derived
	//    from the MP3 stem by stt.STTKey / stt.SlimKey using the same
	//    rules as every other companion path, so this never guesses.
	companionOK := true
	if sttKey, err := stt.STTKey(req.Filename); err == nil {
		if err := storageClient.DeleteObject(ctx, sttKey); err != nil {
			log.Printf("[ADMIN] delete %s: companion %s delete failed: %v", req.Filename, sttKey, err)
			companionOK = false
		}
	}
	if slimKey, err := stt.SlimKey(req.Filename); err == nil {
		if err := storageClient.DeleteObject(ctx, slimKey); err != nil {
			log.Printf("[ADMIN] delete %s: companion %s delete failed: %v", req.Filename, slimKey, err)
			companionOK = false
		}
	}

	// 3. Hot-patch: remove the entry through the shared store.
	found, err := catalogStore.RemoveTrack(ctx, req.Filename)
	if err != nil {
		detail := "R2 object deleted; catalog sync failed — automatic regeneration triggered"
		if errors.Is(err, catalog.ErrCatalogMissing) {
			detail = "R2 object deleted; catalog missing — automatic regeneration started"
		} else {
			// F3: R2 delete succeeded but the catalog write failed. The
			// catalog now references a deleted object — regeneration is
			// the repair, and it must not wait for the next scheduled crawl.
			maybeTriggerRegeneration("catalog sync failed after delete: " + req.Filename)
		}
		log.Printf("Track deleted from R2 but catalog sync issue %v: %v", req.Filename, err)
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{
			"status": "partial",
			"detail": detail,
		})
		return
	}
	if !found {
		// Catalog already consistent — no entry, nothing to repair.
		log.Printf("Deleted %s from R2; catalog had no matching entry", req.Filename)
	}

	// 4. Remove the abstract-index entry. Missing index is a no-op
	//    (ApplyChanges treats ErrAbstractsMissing as "nothing to
	//    remove"). A genuine failure is partial, not fatal — the
	//    catalogue is already consistent, and the next regeneration's
	//    ReconcileAbstracts sweep would clear the entry anyway. Doing
	//    it here keeps the fast path fast.
	if _, aerr := abstractsStore.ApplyChanges(ctx, nil, []string{req.Filename}); aerr != nil &&
		!errors.Is(aerr, abstracts.ErrAbstractsMissing) {
		log.Printf("[ADMIN] delete %s: abstract removal failed: %v", req.Filename, aerr)
		maybeTriggerRegeneration("abstracts removal failed after delete: " + req.Filename)
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{
			"status": "partial",
			"detail": "MP3 deleted and catalog cleaned; abstracts index update failed — regeneration will converge",
		})
		return
	}

	// 5. If companion deletion partially failed, report partial. The
	//    catalog and abstract index are already correct; the only
	//    leftover state is orphan objects in R2, which a console sweep
	//    or a future bucket-level orphan tool can clean up.
	if !companionOK {
		log.Printf("[ADMIN] delete %s: some companion objects may remain in R2 (see log above)", req.Filename)
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{
			"status": "partial",
			"detail": "MP3 deleted and catalog/index cleaned; some companion objects may remain in R2 — safe to reconcile later",
		})
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": "success"})
}

// UploadTrackRequest defines the metadata payload sent alongside the file - defined at the top for reuse in both the uploadTrackHandler and updateMetadataHandler
// This handler is designed for an admin tool that allows uploading a new track
//
//	along with its metadata in one request.
func uploadTrackHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	ctx := r.Context()

	// 1. Parse the multipart form (max 50MB in memory)
	err := r.ParseMultipartForm(50 << 20)
	if err != nil {
		http.Error(w, "Error parsing form", http.StatusBadRequest)
		return
	}

	// 2. Retrieve the file from the form
	file, _, err := r.FormFile("audioFile")
	if err != nil {
		http.Error(w, "Missing audio file", http.StatusBadRequest)
		return
	}
	defer file.Close()

	// Read the file into a byte slice (for an admin tool, buffering up to 50MB in RAM is safe)
	fileBytes, err := io.ReadAll(file)
	if err != nil {
		http.Error(w, "Error reading file", http.StatusInternalServerError)
		return
	}

	// 3. Retrieve the metadata JSON string from the form
	metadataStr := r.FormValue("metadata")
	var req UploadTrackRequest
	if err := json.Unmarshal([]byte(metadataStr), &req); err != nil {
		http.Error(w, "Invalid metadata JSON", http.StatusBadRequest)
		return
	}

	// ─── INSERT: SCHEMA ENFORCEMENT ───
	// Schema filter + sparse rule. This is the CREATION path: an empty
	// value means "not provided", not "delete" (deletion is the edit
	// path's contract, in updateMetadataHandler). R2 metadata is sparse
	// — absent is the only representation of "no value" — so empty
	// values must never reach the PUT. The browser sends ALL schema
	// fields blank-filled; the catalog's dense representation is
	// AppendTrack's job, not R2's.
	//
	// filename and hash are also excluded: filename IS the object key
	// (storing it as metadata duplicates the key), and hash IS the
	// ETag (storing it would contradict the value the crawler observes).
	// audio-hash passes: at creation it is legitimately supplied —
	// the one supply point for a derived field, matching the CLI.
	filtered := make(map[string]string, len(req.Metadata))
	for _, field := range schema.CatalogSchema {
		if field == "filename" || field == "hash" {
			continue
		}
		if v, ok := req.Metadata[field]; ok && strings.TrimSpace(v) != "" {
			filtered[field] = v
		}
	}
	req.Metadata = filtered
	// ─── END INSERT ───

	// 4. Upload the file to R2 with custom metadata
	err = storageClient.PutObjectWithMetadata(ctx, req.Filename, fileBytes, req.Metadata)
	if err != nil {
		log.Printf("Failed to upload file to R2: %v", err)
		http.Error(w, "Failed to upload to R2", http.StatusInternalServerError)
		return
	}

	// 5. Get the R2 ETag (MD5) of the newly uploaded file.
	head, err := storageClient.GetMetadata(ctx, req.Filename)
	if err != nil {
		log.Printf("Warning: Failed to get ETag for new file: %v", err)
	}
	r2Hash := ""
	if head != nil && head.ETag != nil {
		r2Hash = strings.Trim(*head.ETag, `"`)
	}

	// 6. Append to the catalog via the shared store.
	if err := catalogStore.AppendTrack(ctx, req.Filename, r2Hash, req.Metadata); err != nil {
		detail := "file uploaded; catalog sync failed — automatic regeneration triggered"
		if errors.Is(err, catalog.ErrCatalogMissing) {
			detail = "file uploaded; catalog missing — automatic regeneration started"
		} else {
			// F3: the file is in R2 but the catalog doesn't know it. The
			// regeneration will enumerate the new object and add the entry.
			maybeTriggerRegeneration("catalog sync failed after upload: " + req.Filename)
		}
		log.Printf("File uploaded to R2 but catalog sync issue %v: %v", req.Filename, err)
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{
			"status": "partial",
			"hash":   r2Hash,
			"detail": detail,
		})
		return
	}

	// 7. Success — same shape as before.
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": "success", "hash": r2Hash})
}

// uploadSTTHandler accepts one canonical stt-pack/1 file for an existing
// MP3 and publishes the ledger of companion artefacts:
//
//   1. <stem>.stt.json.gz   (the canonical pack, compressed)
//   2. <stem>.slim.json.gz  (the derived browser working file)
//   3. MP3 R2 metadata      (four companion pointer fields)
//   4. catalog.json.gz      (companion tier fields on the catalogue entry)
//   5. abstracts.json.gz    (upsert of one abstract-index entry)
//
// Failure ordering matters: the canonical and slim objects are uploaded
// before any metadata/catalogue/index write so a partial success can
// always be repaired by re-running this endpoint (both R2 objects are
// idempotent replacements at fixed keys). Steps 3 onward treat the
// catalogue as the authoritative index, so the response reports partial
// with a specific detail for every intermediate failure rather than
// masking it as success.
//
// The endpoint reads the target MP3's current `audio-hash` from R2 and
// hands it to stt.PrepareUpload so a proof-grounded pack/audio mismatch
// is a hard reject rather than a silently-mispaired transcript.
func uploadSTTHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	ctx := r.Context()

	// 1. Parse the multipart form. The canonical pack can be 1–2 MB
	//    with tokens; 10 MB of headroom leaves room for a mid-sized
	//    pack plus normal form overhead.
	if err := r.ParseMultipartForm(10 << 20); err != nil {
		http.Error(w, "Error parsing form", http.StatusBadRequest)
		return
	}

	file, header, err := r.FormFile("sttFile")
	if err != nil {
		http.Error(w, "Missing stt file (form field 'sttFile')", http.StatusBadRequest)
		return
	}
	defer file.Close()

	// 2. The target MP3 is named explicitly. It is not derived from the
	//    uploaded filename: the pack's source.file is the authoritative
	//    identity, and stt.PrepareUpload checks that the two match by
	//    exact stem. Naming the target separately keeps that check
	//    meaningful (a derived target would hide a misnamed upload).
	targetMP3 := r.FormValue("filename")
	if targetMP3 == "" {
		http.Error(w, "Missing 'filename' form field", http.StatusBadRequest)
		return
	}

	packBytes, err := io.ReadAll(file)
	if err != nil {
		http.Error(w, "Error reading stt file", http.StatusInternalServerError)
		return
	}
	if len(packBytes) == 0 {
		http.Error(w, "Empty stt file", http.StatusBadRequest)
		return
	}

	// 3. Confirm the target MP3 exists and capture its audio-hash. Both
	//    are part of the hard-reject contract in stt.PrepareUpload.
	head, err := storageClient.GetMetadata(ctx, targetMP3)
	if err != nil {
		var nf *types.NotFound
		if errors.As(err, &nf) {
			http.Error(w, "Target MP3 does not exist in R2 — upload the MP3 first", http.StatusNotFound)
			return
		}
		log.Printf("[ADMIN] upload-stt: HEAD %s: %v", targetMP3, err)
		http.Error(w, "Failed to check target MP3", http.StatusInternalServerError)
		return
	}
	expectedAudioHash := ""
	if head != nil && head.Metadata != nil {
		expectedAudioHash = metadata.Decode(head.Metadata["audio-hash"])
	}

	// 4. Validate, hash, project. Any hard-reject rule (schema, stem,
	//    audio-hash, empty transcript) returns a 400 with the exact
	//    reason. Warnings (loop-flagged, stale abstract) come back
	//    alongside a successful PrepareUpload and are surfaced in the
	//    response body for the browser to display.
	pc, err := stt.PrepareUpload(packBytes, targetMP3, expectedAudioHash)
	if err != nil {
		log.Printf("[ADMIN] upload-stt rejected %s (%s): %v", targetMP3, header.Filename, err)
		http.Error(w, "Pack rejected: "+err.Error(), http.StatusBadRequest)
		return
	}

	// 5. Publish the canonical pack, then the slim file. If the slim
	//    upload fails the canonical object is still in R2, but the
	//    MP3 metadata and catalogue are untouched: the previous
	//    published state remains the browser's source of truth until
	//    the operator re-runs upload-stt. No regeneration is triggered,
	//    because nothing that the browser reads has changed.
	if err := storageClient.PutObjectBytes(ctx, pc.STTKey, pc.STTGz); err != nil {
		log.Printf("[ADMIN] upload-stt ~ %s: PUT %s failed: %v", targetMP3, pc.STTKey, err)
		http.Error(w, "Failed to upload canonical pack to R2", http.StatusInternalServerError)
		return
	}
	if err := storageClient.PutObjectBytes(ctx, pc.SlimKey, pc.SlimGz); err != nil {
		log.Printf("[ADMIN] upload-stt ~ %s: PUT %s failed (canonical already uploaded): %v", targetMP3, pc.SlimKey, err)
		writeCompanionPartial(w, "canonical pack uploaded; slim file failed — re-run upload-stt to retry", pc)
		return
	}

	// 6. Update the MP3's companion metadata (four fields in one
	//    copy-over-self write). If this fails, the two R2 objects are
	//    present but the catalogue is untouched: exactly the state
	//    that a re-run of upload-stt repairs.
	if err := storageClient.UpdateMetadata(ctx, targetMP3, pc.UpdateMetadataChanges()); err != nil {
		log.Printf("[ADMIN] upload-stt ~ %s: UpdateMetadata failed (objects present): %v", targetMP3, err)
		writeCompanionPartial(w, "R2 companion objects uploaded; MP3 metadata update failed — re-run upload-stt to retry", pc)
		return
	}

	// 7. Patch the catalogue companion fields through the dedicated
	//    companion path. PatchCompanion refuses non-companion fields,
	//    so the writable tier is untouched.
	cvals, cdels := pc.CatalogPatch()
	found, err := catalogStore.PatchCompanion(ctx, targetMP3, cvals, cdels)
	if err != nil {
		log.Printf("[ADMIN] upload-stt ~ %s: PatchCompanion failed: %v", targetMP3, err)
		if !errors.Is(err, catalog.ErrCatalogMissing) {
			maybeTriggerRegeneration("upload-stt: catalog patch failed for " + targetMP3)
		}
		writeCompanionPartial(w, "MP3 metadata updated; catalog patch failed — regeneration will converge", pc)
		return
	}
	if !found {
		log.Printf("[ADMIN] upload-stt ~ %s: catalog has no entry for track", targetMP3)
		maybeTriggerRegeneration("upload-stt: catalog entry missing for " + targetMP3)
		writeCompanionPartial(w, "MP3 metadata updated; catalog has no entry — regeneration will create it", pc)
		return
	}

	// 8. Patch the abstract index. A package-present abstract becomes an
	//    upsert; the absence of an abstract in the new pack becomes an
	//    explicit remove so a superseded entry cannot outlive the pack
	//    that no longer carries it.
	var absUpserts []abstracts.Entry
	var absRemoves []string
	if pc.AbstractHash != "" {
		absUpserts = append(absUpserts, abstracts.Entry{
			Filename:     targetMP3,
			Abstract:     pc.Slim.Abstract,
			AbstractHash: pc.AbstractHash,
		})
	} else {
		absRemoves = append(absRemoves, targetMP3)
	}
	if _, aerr := abstractsStore.ApplyChanges(ctx, absUpserts, absRemoves); aerr != nil {
		log.Printf("[ADMIN] upload-stt ~ %s: abstracts patch failed: %v", targetMP3, aerr)
		if !errors.Is(aerr, abstracts.ErrAbstractsMissing) {
			maybeTriggerRegeneration("upload-stt: abstracts patch failed for " + targetMP3)
		}
		writeCompanionPartial(w, "companion published; abstracts index update failed — regeneration will converge", pc)
		return
	}

	// 9. Full success.
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"status":        "success",
		"stt-hash":      pc.STTHash,
		"slim-hash":     pc.SlimHash,
		"abstract-hash": pc.AbstractHash,
		"reviewed":      pc.Reviewed,
		"blocks":        len(pc.Slim.Blocks),
		"warnings":      pc.Warnings,
	})
}

// deleteSTTHandler removes only the STT material for an existing track.
// The MP3 and its descriptive metadata are untouched; the track remains
// a lecture with no transcript. This is the counterpart to upload-stt
// for an administrator who wants to withdraw a transcript without
// losing the recording.
//
// Ordering:
//
//   1. Delete <stem>.stt.json.gz and <stem>.slim.json.gz. R2 DeleteObject
//      is idempotent, so a missing companion is not a failure.
//   2. Clear the four companion fields on the MP3's R2 metadata
//      (empty-means-delete per UpdateMetadata's contract).
//   3. Clear the four companion fields on the catalogue entry.
//   4. Remove the abstract-index entry.
//
// Any failure after step 1 is partial: the R2 objects are gone, so the
// browser's own catalogue check on slim-hash will fail, but a full crawl
// reconciles the metadata and indexes in one pass.
func deleteSTTHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Filename string `json:"filename"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "Invalid request body", http.StatusBadRequest)
		return
	}
	if req.Filename == "" {
		http.Error(w, "Filename is required", http.StatusBadRequest)
		return
	}
	ctx := r.Context()

	sttKey, err := stt.STTKey(req.Filename)
	if err != nil {
		http.Error(w, "Invalid filename", http.StatusBadRequest)
		return
	}
	slimKey, err := stt.SlimKey(req.Filename)
	if err != nil {
		http.Error(w, "Invalid filename", http.StatusBadRequest)
		return
	}

	// Confirm the MP3 exists. Deleting STT for a track that is not in R2
	// is almost certainly a mistake, and a clean 404 here is more useful
	// than a silent success.
	if _, err := storageClient.GetMetadata(ctx, req.Filename); err != nil {
		var nf *types.NotFound
		if errors.As(err, &nf) {
			http.Error(w, "Target MP3 does not exist in R2", http.StatusNotFound)
			return
		}
		log.Printf("[ADMIN] delete-stt: HEAD %s: %v", req.Filename, err)
		http.Error(w, "Failed to check target MP3", http.StatusInternalServerError)
		return
	}

	// 1. Delete companion objects (idempotent).
	companionOK := true
	if err := storageClient.DeleteObject(ctx, sttKey); err != nil {
		log.Printf("[ADMIN] delete-stt ~ %s: DELETE %s failed: %v", req.Filename, sttKey, err)
		companionOK = false
	}
	if err := storageClient.DeleteObject(ctx, slimKey); err != nil {
		log.Printf("[ADMIN] delete-stt ~ %s: DELETE %s failed: %v", req.Filename, slimKey, err)
		companionOK = false
	}

	// 2. Clear companion metadata on the MP3.
	if err := storageClient.UpdateMetadata(ctx, req.Filename, stt.ClearCompanionMetadataChanges()); err != nil {
		log.Printf("[ADMIN] delete-stt ~ %s: UpdateMetadata clear failed: %v", req.Filename, err)
		maybeTriggerRegeneration("delete-stt: metadata clear failed for " + req.Filename)
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{
			"status": "partial",
			"detail": "companion objects deleted; MP3 metadata clear failed — regeneration will converge",
		})
		return
	}

	// 3. Clear catalogue companion fields.
	if _, err := catalogStore.PatchCompanion(ctx, req.Filename, nil, stt.ClearCompanionCatalogDeletes()); err != nil {
		log.Printf("[ADMIN] delete-stt ~ %s: PatchCompanion clear failed: %v", req.Filename, err)
		if !errors.Is(err, catalog.ErrCatalogMissing) {
			maybeTriggerRegeneration("delete-stt: catalog clear failed for " + req.Filename)
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{
			"status": "partial",
			"detail": "companion objects deleted; catalog clear failed — regeneration will converge",
		})
		return
	}

	// 4. Remove the abstract-index entry.
	if _, aerr := abstractsStore.ApplyChanges(ctx, nil, []string{req.Filename}); aerr != nil && !errors.Is(aerr, abstracts.ErrAbstractsMissing) {
		log.Printf("[ADMIN] delete-stt ~ %s: abstract removal failed: %v", req.Filename, aerr)
		maybeTriggerRegeneration("delete-stt: abstract removal failed for " + req.Filename)
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{
			"status": "partial",
			"detail": "catalog cleared; abstracts index update failed — regeneration will converge",
		})
		return
	}

	if !companionOK {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{
			"status": "partial",
			"detail": "metadata and catalog cleared; some companion objects may remain in R2 — safe to reconcile later",
		})
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": "success"})
}

func getSignedUploadURLHandler(w http.ResponseWriter, r *http.Request) {
	filename := r.URL.Query().Get("filename")
	if filename == "" {
		http.Error(w, "Filename required", http.StatusBadRequest)
		return
	}

	// Generate a URL that expires in 15 minutes (plenty of time for large file uploads)
	url, err := storageClient.GetUploadURL(r.Context(), filename, 15*time.Minute)
	if err != nil {
		http.Error(w, "Failed to generate upload URL", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"url": url})
}

// startCrawlWorker is the background Goroutine that does the heavy lifting.
//
// Concurrency contract (this replaces the earlier defer-close pattern):
//
//   - The progress channel feeds a listener goroutine. Every progress
//     message is applied to the job registry from the LISTENER, never
//     from this function — the single-writer rule keeps concurrent
//     updates from clobbering each other.
//   - The terminal write is performed by finish(), which closes the
//     channel, WAITS for the listener to drain, and only then writes
//     the terminal status/progress/message. Without that wait, a
//     buffered progress message arriving after the completion write
//     would overwrite it — which is exactly what happened when
//     reconcileAbstracts began sending its final message immediately
//     before returning.
//   - finish() is called exactly once per return path.
func startCrawlWorker(jobID string) {
	progressChan := make(chan storage.CrawlProgress, 10)

	listenerDone := make(chan struct{})
	go func() {
		defer close(listenerDone)
		for progress := range progressChan {
			job, _ := jobRegistry.Load(jobID)
			j, ok := job.(*CrawlJob)
			if !ok {
				continue
			}
			j.Progress = progress.Percent
			j.Message = progress.Message
			jobRegistry.Store(jobID, j)
		}
	}()

	// finish closes the progress channel, drains the listener, and
	// publishes this pass's outcome.
	//
	// REFACTORED (Step 5g): it is no longer the ONLY writer of terminal
	// job state, and it writes a terminal Status ONLY for a failure.
	//
	//   "failed"  → written here. runCrawlJob reads Status to decide not
	//               to retry immediately; a persistent failure (bad
	//               credentials, R2 outage) must not be attempted twice
	//               back to back.
	//
	//   completed → Status is deliberately LEFT as "running".
	//               runCrawlJob owns that decision, because a change may
	//               have arrived while this pass ran. In that case one
	//               more pass runs on the SAME job ID, and the job must
	//               not appear finished in the meantime — a poller that
	//               saw "completed" here would treat a superseded
	//               catalogue as final.
	//
	// Progress and Message are ALWAYS published: they describe the pass
	// that just finished, and the message is load-bearing on the
	// reconcile-failed path below, where it is the only place the
	// operator learns the abstracts index needs another crawl.
	finish := func(status, message string, progress int) {
		close(progressChan)
		<-listenerDone
		job, _ := jobRegistry.Load(jobID)
		j, ok := job.(*CrawlJob)
		if !ok {
			return
		}
		if status == "failed" {
			j.Status = status
		}
		j.Progress = progress
		j.Message = message
		jobRegistry.Store(jobID, j)
	}

	catalogData, err := storageClient.CrawlCatalog(context.Background(), progressChan)
	if err != nil {
		finish("failed", err.Error(), 0)
		return
	}

	// Marshal and compress the catalog. Sent through the channel so the
	// listener (not this goroutine) is the only writer of progress.
	sendProgress(progressChan, 95, "Compressing catalog...")

	jsonData, err := json.MarshalIndent(catalogData, "", "  ")
	if err != nil {
		finish("failed", "Failed to marshal JSON", 0)
		return
	}

	var buf bytes.Buffer
	gzWriter := gzip.NewWriter(&buf)
	gzWriter.Name = "catalog.json"
	gzWriter.Write(jsonData)
	gzWriter.Close()
	gzBytes := buf.Bytes()

	sendProgress(progressChan, 96, "Uploading catalog to R2...")

	if err := storageClient.PutObjectBytes(context.Background(), "catalog.json.gz", gzBytes); err != nil {
		finish("failed", "Failed to upload catalog to R2", 0)
		return
	}

	catalogCache.Clear()

	if recErr := reconcileAbstracts(context.Background(), progressChan); recErr != nil {
		log.Printf("[crawl %s] abstracts reconciliation failed: %v", jobID, recErr)
		finish("completed",
			"Catalogue updated; abstracts reconciliation failed — will retry on next crawl",
			100)
		return
	}

	abstractsCache.Clear()
	finish("completed", "Catalogue and abstracts index updated successfully.", 100)
}

// 1. Trigger the Crawl
//
// REFACTORED (Step 5g): no longer spawns a worker directly. Going straight
// to startCrawlWorker bypassed crawlActive entirely, so a manual crawl
// could run concurrently with an automatic regeneration and with a second
// manual trigger (two admins, or an admin click overlapping a CLI
// bulk-delete). All three now serialise through requestCrawl.
//
// A caller that arrives while a crawl is running receives THAT job's ID and
// polls it as usual; `already_running` lets the admin UI say "a
// regeneration is already in progress" instead of appearing to ignore the
// click. `job_id` remains a plain string so cmd/bulk-delete's existing
// parsing is untouched, and 202 Accepted is preserved for the same reason.
func startCrawlHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	jobID, started := requestCrawl("manual")

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	json.NewEncoder(w).Encode(map[string]any{
		"job_id":          jobID,
		"already_running": !started,
	})
}

// 2. Check the Status
func crawlStatusHandler(w http.ResponseWriter, r *http.Request) {
	jobID := r.URL.Query().Get("job_id")
	if jobID == "" {
		http.Error(w, "Missing job_id", http.StatusBadRequest)
		return
	}

	job, exists := jobRegistry.Load(jobID)
	if !exists {
		http.Error(w, "Job not found", http.StatusNotFound)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(job)
}

// validateCatalogBytes checks that the compressed bytes are a valid
// gzip stream containing a JSON object with a tracks array. It mirrors
// the decode the catalog store performs, so the warmup can detect a
// corrupt object at boot instead of caching bytes that will fail on
// first use.
func validateCatalogBytes(rawBytes []byte) error {
	gz, err := gzip.NewReader(bytes.NewReader(rawBytes))
	if err != nil {
		return fmt.Errorf("catalog gunzip failed: %w", err)
	}
	defer gz.Close()
	jsonBytes, err := io.ReadAll(gz)
	if err != nil {
		return fmt.Errorf("catalog read after gunzip failed: %w", err)
	}
	var data map[string]interface{}
	if err := json.Unmarshal(jsonBytes, &data); err != nil {
		return fmt.Errorf("catalog unmarshal failed: %w", err)
	}
	if _, ok := data["tracks"]; !ok {
		return fmt.Errorf("catalog has no tracks array")
	}
	return nil
}

// validateAbstractsBytes checks that a compressed payload is a valid
// gzip stream containing a JSON document with an "abstracts" array.
// Mirrors validateCatalogBytes so the warmup can reject a corrupt or
// truncated index at boot instead of caching bytes that will fail on
// first use.
func validateAbstractsBytes(rawBytes []byte) error {
	gz, err := gzip.NewReader(bytes.NewReader(rawBytes))
	if err != nil {
		return fmt.Errorf("abstracts gunzip failed: %w", err)
	}
	defer gz.Close()
	jsonBytes, err := io.ReadAll(gz)
	if err != nil {
		return fmt.Errorf("abstracts read after gunzip failed: %w", err)
	}
	var data map[string]interface{}
	if err := json.Unmarshal(jsonBytes, &data); err != nil {
		return fmt.Errorf("abstracts unmarshal failed: %w", err)
	}
	if _, ok := data["abstracts"]; !ok {
		return fmt.Errorf("abstracts has no abstracts array")
	}
	return nil
}

// writeCompanionPartial writes a partial-success response for a companion
// publication step. It always includes the four hashes and any warnings
// so the administrator can correlate the state in R2 with the response
// even when no catalogue or abstract-index entry was written yet.
func writeCompanionPartial(w http.ResponseWriter, detail string, pc *stt.PreparedCompanion) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"status":        "partial",
		"detail":        detail,
		"stt-hash":      pc.STTHash,
		"slim-hash":     pc.SlimHash,
		"abstract-hash": pc.AbstractHash,
		"reviewed":      pc.Reviewed,
		"warnings":      pc.Warnings,
	})
}

// sendProgress safely pushes a crawl progress update so main.go can
// report abstracts-stage progress through the same channel the crawl
// listener is already consuming. Mirrors storage.Client's method of the
// same name; defined here because main.go has no access to it.
func sendProgress(ch chan<- storage.CrawlProgress, pct int, msg string) {
	if ch == nil {
		return
	}
	select {
	case ch <- storage.CrawlProgress{Percent: pct, Message: msg}:
	default:
	}
}

// healCompanionFromPack rebuilds the slim working file from the canonical
// pack that is already in R2. The canonical object is never re-uploaded
// during healing: it is the authority, and re-uploading it would risk
// silently overwriting the source that produced the original pack.
//
// PrepareUpload re-applies the audio-hash and stem hard gates, so a pack
// that has been replaced with one for a different recording is rejected
// rather than paired with the wrong lecture.
func healCompanionFromPack(ctx context.Context, targetMP3, expectedAudioHash string) (*stt.PreparedCompanion, error) {
	sttKey, err := stt.STTKey(targetMP3)
	if err != nil {
		return nil, fmt.Errorf("derive canonical key: %w", err)
	}
	gzBytes, err := storageClient.GetObjectBytes(ctx, sttKey)
	if err != nil {
		return nil, fmt.Errorf("GET %s: %w", sttKey, err)
	}
	rawPack, err := stt.DecompressJSON(gzBytes)
	if err != nil {
		return nil, fmt.Errorf("decompress %s: %w", sttKey, err)
	}
	pc, err := stt.PrepareUpload(rawPack, targetMP3, expectedAudioHash)
	if err != nil {
		return nil, fmt.Errorf("prepare from %s: %w", sttKey, err)
	}
	// Only the slim is written: the canonical pack is already in R2 and
	// remains the authoritative record.
	if err := storageClient.PutObjectBytes(ctx, pc.SlimKey, pc.SlimGz); err != nil {
		return nil, fmt.Errorf("PUT %s: %w", pc.SlimKey, err)
	}
	return pc, nil
}

// reconcileAbstracts is the post-crawl stage that brings abstracts.json.gz
// into agreement with the freshly rebuilt catalogue, self-healing any slim
// file that is missing, corrupt, or no longer matches its catalogue hashes.
//
// Design properties:
//
//  1. Runs AFTER CrawlCatalog, not interleaved: the abstract index is
//     derived FROM the catalogue, so it can never reference a track the
//     catalogue does not advertise.
//  2. Fast path is free: a track whose index entry already matches the
//     catalogue's abstract-hash is a pure in-memory comparison. On a
//     normal rebuild where nothing changed, zero slim downloads occur.
//  3. Self-healing is contained to tracks whose slim cannot be verified:
//     one damaged companion does not stall the whole rebuild. The
//     canonical pack is the recovery source, so self-healing cannot
//     invent content — it only rebuilds derived bytes.
//  4. Convergence writes happen at most once each, deferred to the end
//     of the walk: one abstracts ApplyChanges covers every upsert and
//     every removal in the same load/save cycle.
func reconcileAbstracts(ctx context.Context, progressChan chan<- storage.CrawlProgress) error {
	sendProgress(progressChan, 91, "Reconciling abstracts index...")

	// 1. Read the catalogue (freshly written, so the RAM cache is current).
	data, _, err := catalogStore.Load(ctx)
	if err != nil {
		return fmt.Errorf("load catalog: %w", err)
	}
	tracks, ok := data["tracks"].([]interface{})
	if !ok {
		return errors.New("catalog has no tracks array")
	}

	// 2. Read the current abstract index, or start from empty. A missing
	//    index is a valid first-run state (fresh bucket, first transcript
	//    just published); ApplyChanges treats the eventual write as a
	//    create rather than an update.
	var idx *abstracts.Index

	// Trigger-suppressing load: a missing index is a legitimate
	// "first run, no abstracts published yet" state and MUST NOT fire
	// the onMissing hook. This function IS the repair; firing the
	// repair trigger from inside the repair spawned a redundant full
	// crawl on every reconcile after the index was deleted (measured:
	// 2 fires per first-post-deletion crawl).
	idx, _, err = abstractsStore.LoadIndexNoTrigger(ctx)
	if err != nil {
		if errors.Is(err, abstracts.ErrAbstractsMissing) {
			idx = &abstracts.Index{
				Release:   "rebuilt-" + time.Now().UTC().Format("2006-01-02T15:04:05Z"),
				Abstracts: []abstracts.Entry{},
			}
		} else {
			return fmt.Errorf("load abstracts index: %w", err)
		}
	}

	existing := make(map[string]abstracts.Entry, len(idx.Abstracts))
	for _, e := range idx.Abstracts {
		existing[e.Filename] = e
	}

	// stateByFilename records, for every catalogue track, the abstract-hash
	// the catalogue claims. The leftover sweep at step 4 uses it to decide
	// filename by filename whether an index entry should be preserved,
	// overwritten, or removed — without a second pass over the tracks.
	type trackState struct{ abstractHash string }
	stateByFilename := make(map[string]trackState, len(tracks))

	// 3. Walk the catalogue.
	var upserts []abstracts.Entry
	catalogCompanionPatches := map[string]catalog.TrackPatch{}
	mp3MetadataChanges := map[string]map[string]string{}

	for _, t := range tracks {
		m, ok := t.(map[string]interface{})
		if !ok {
			continue
		}
		fn := catalog.NormaliseValue(m["filename"])
		if fn == "" {
			continue
		}
		absHash := catalog.NormaliseValue(m["abstract-hash"])
		sttHash := catalog.NormaliseValue(m["stt-hash"])
		slimHash := catalog.NormaliseValue(m["slim-hash"])
		reviewedStr := catalog.NormaliseValue(m["stt-reviewed"])
		audioHash := catalog.NormaliseValue(m["audio-hash"])
		stateByFilename[fn] = trackState{abstractHash: absHash}

		// No abstract in the catalogue: the leftover sweep removes any
		// stale entry from the index.
		if absHash == "" {
			continue
		}

		// Fast path: index already carries the current abstract.
		if prev, ok := existing[fn]; ok && prev.AbstractHash == absHash {
			continue
		}

		// Slow path: about to fetch the slim file. Either the index is
		// missing this entry, or its hash disagrees with the catalogue.
		slimKey, kerr := stt.SlimKey(fn)
		if kerr != nil {
			log.Printf("[reconcile] %s: invalid filename stem: %v", fn, kerr)
			continue
		}

		slimGz, gerr := storageClient.GetObjectBytes(ctx, slimKey)
		if gerr == nil {
			s, verr := stt.DecodeAndVerifySlim(slimGz, slimHash, sttHash, absHash)
			if verr == nil {
				upserts = append(upserts, abstracts.Entry{
					Filename:     fn,
					Abstract:     s.Abstract,
					AbstractHash: s.AbstractSHA256,
				})
				continue
			}
			log.Printf("[reconcile] %s: slim verification failed (%v); attempting self-heal from canonical pack", fn, verr)
		} else {
			var nf *types.NotFound
			if errors.As(gerr, &nf) {
				log.Printf("[reconcile] %s: slim missing; attempting self-heal from canonical pack", fn)
			} else {
				log.Printf("[reconcile] %s: GET %s failed: %v", fn, slimKey, gerr)
			}
		}

		// Self-heal from the authoritative canonical pack.
		pc, hErr := healCompanionFromPack(ctx, fn, audioHash)
		if hErr != nil {
			log.Printf("[reconcile] %s: self-heal failed: %v — omitting from abstract index", fn, hErr)
			continue
		}
		if pc.AbstractHash != "" {
			upserts = append(upserts, abstracts.Entry{
				Filename:     fn,
				Abstract:     pc.Slim.Abstract,
				AbstractHash: pc.AbstractHash,
			})
		}

		// Divergence check: if the healed companion disagrees with what
		// the catalogue currently claims, converge both the catalogue and
		// the MP3 metadata. This happens when a pack was replaced outside
		// the publication path (a direct R2 PUT); the pack in R2 is the
		// authority, so divergence is repaired toward the pack.
		if pc.STTHash != sttHash || pc.SlimHash != slimHash ||
			pc.AbstractHash != absHash || pc.ReviewedString() != reviewedStr {
			log.Printf("[reconcile] %s: catalogue stale after self-heal; converging towards the pack in R2", fn)
			cv, cd := pc.CatalogPatch()
			catalogCompanionPatches[fn] = catalog.TrackPatch{
				CompanionValues:  cv,
				CompanionDeletes: cd,
			}
			mp3MetadataChanges[fn] = pc.UpdateMetadataChanges()
		}
	}

	// 4. Leftover sweep: remove index entries whose track has been deleted
	//    from the catalogue OR whose abstract-hash is now empty. An entry
	//    whose hash merely changed is overwritten by the upsert above and
	//    needs no explicit removal.
	var removes []string
	for _, e := range idx.Abstracts {
		st, present := stateByFilename[e.Filename]
		if !present {
			removes = append(removes, e.Filename)
			continue
		}
		if st.abstractHash == "" {
			removes = append(removes, e.Filename)
		}
	}

	// 5. Convergence writes. Each R2 mutation happens at most once and
	//    only when there is something to change.
	for fn, changes := range mp3MetadataChanges {
		if err := storageClient.UpdateMetadata(ctx, fn, changes); err != nil {
			log.Printf("[reconcile] %s: metadata convergence update failed: %v", fn, err)
		}
	}
	if len(catalogCompanionPatches) > 0 {
		if _, err := catalogStore.ApplyChanges(ctx, catalogCompanionPatches, nil); err != nil {
			log.Printf("[reconcile] catalogue companion patch failed: %v", err)
		}
	}

	sendProgress(progressChan, 97, fmt.Sprintf("Writing abstracts index (upserts=%d removals=%d)...", len(upserts), len(removes)))

	// Merge from the caller-held snapshot rather than re-loading. The
	// index may not exist yet; `idx` starts as an empty Index in that
	// case, so mergeIndex produces the correct new set either way.
	report, err := abstractsStore.MergeAndSave(ctx, idx, upserts, removes)
	if err != nil {
		return fmt.Errorf("write abstracts index: %w", err)
	}
	if report.Upserted == 0 && report.Removed == 0 {
		log.Printf("[reconcile] abstracts index up to date (no changes)")
	} else {
		log.Printf("[reconcile] abstracts index updated: %d upserted, %d removed",
			report.Upserted, report.Removed)
	}

	sendProgress(progressChan, 99, "Abstracts index up to date.")
	return nil
}

// =============================================================================
// CORS MIDDLEWARE
// =============================================================================

func corsMiddleware(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// 1. Define your allowed origins
		allowedOrigins := []string{
			"http://localhost:4321",        // Local Development
			"https://labriideas.pages.dev", // Production Cloudflare Site
		}

		// 2. Get the origin from the incoming request; if it is in our
		//    allow-list, reflect it back exactly. Unlisted origins get
		//    no ACAO header at all — the browser then blocks the
		//    response, which is the CORS layer doing its (limited) job.
		//    NOTE: CORS is a browser convenience, NOT the security
		//    boundary — authMiddleware is. curl ignores CORS entirely.
		origin := r.Header.Get("Origin")
		for _, allowed := range allowedOrigins {
			if origin == allowed {
				w.Header().Set("Access-Control-Allow-Origin", origin)
				break
			}
		}

		// 3. Allow the methods we use
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")

		// 4. Allow request headers. CHANGED: added Authorization —
		//    REQUIRED for the Bearer-token auth overlay. It is a
		//    non-simple header, so any authed request triggers a
		//    preflight (OPTIONS); without it listed here the browser
		//    kills the request client-side (ERR_FAILED) and it never
		//    reaches authMiddleware at all. Content-Type remains for
		//    JSON bodies and multipart/form-data uploads.
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")

		// 5. Expose the ETag header so the frontend can read it (for caching)
		w.Header().Set("Access-Control-Expose-Headers", "ETag")

		// 6. Cache the preflight result for a day — the browser stops
		//    re-sending OPTIONS for repeated uploads/fetches to the
		//    same route. Free performance win, no behavior change.
		w.Header().Set("Access-Control-Max-Age", "86400")

		// 7. Intercept the Preflight OPTIONS request and return 204.
		//    Must stay BEFORE next(w, r): preflights never carry
		//    credentials by design, so authMiddleware would 401 them.
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}

		// 8. Pass normal requests to the actual handler
		next(w, r)
	}
}
