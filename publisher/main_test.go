package main

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// resetCrawlState puts the package-level coordination state back to its
// zero value. Every test must start from a known state because the
// coordination layer is package state by design (it guards process-wide
// resources: one crawl, one R2 enumeration at a time).
func resetCrawlState() {
	crawlMu.Lock()
	crawlActive = false
	activeCrawlJobID = ""
	pendingCrawlRerun = false
	pendingCrawlReason = ""
	lastAutoCrawl = time.Time{}
	crawlMu.Unlock()
	jobRegistry = sync.Map{}
}

// waitForCrawlIdle blocks until the coordination layer reports no active
// crawl, or fails the test after a short deadline. Polling beats a channel
// here because runCrawlJob has no completion signal of its own — the
// absence of an active crawl IS the completion signal.
func waitForCrawlIdle(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		crawlMu.Lock()
		active := crawlActive
		crawlMu.Unlock()
		if !active {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatal("crawl did not become idle within 2s")
}

// statusOf returns the terminal status of a job, or "" when absent.
func statusOf(t *testing.T, jobID string) string {
	t.Helper()
	v, ok := jobRegistry.Load(jobID)
	if !ok {
		t.Fatalf("job %s not found in registry", jobID)
	}
	job, ok := v.(*CrawlJob)
	if !ok {
		t.Fatalf("job %s has unexpected type %T", jobID, v)
	}
	return job.Status
}

// TestRequestCrawlSecondJoinsFirst asserts the core single-flight rule:
// a request that arrives while a crawl is running must JOIN it, not start
// a second one — and, because something changed, must leave exactly one
// extra pass to run afterwards.
func TestRequestCrawlSecondJoinsFirst(t *testing.T) {
	resetCrawlState()
	defer func() { crawlWorkerFunc = startCrawlWorker; resetCrawlState() }()

	release := make(chan struct{})
	var passes atomic.Int32
	crawlWorkerFunc = func(string) {
		passes.Add(1)
		<-release // hold the first pass open so the second request arrives mid-crawl
	}

	id1, started1 := requestCrawl("first")
	if !started1 {
		t.Fatalf("first request did not start a crawl")
	}

	id2, started2 := requestCrawl("second")
	if started2 {
		t.Fatalf("second request started a second crawl; it must join the live one")
	}
	if id1 != id2 {
		t.Fatalf("join returned a different job ID: %q vs %q", id1, id2)
	}

	close(release)
	waitForCrawlIdle(t)

	// One held pass + exactly one collapsed re-run.
	if got := passes.Load(); got != 2 {
		t.Fatalf("want 2 passes (1 live + 1 collapsed re-run), got %d", got)
	}
	if got := statusOf(t, id1); got != "completed" {
		t.Fatalf("want terminal status completed, got %q", got)
	}
}

// TestPendingRerunCollapses asserts that many requests during one crawl
// still produce ONE extra pass. The pending flag is a boolean rather than a
// queue precisely so five metadata writes cost one enumeration, not five.
func TestPendingRerunCollapses(t *testing.T) {
	resetCrawlState()
	defer func() { crawlWorkerFunc = startCrawlWorker; resetCrawlState() }()

	release := make(chan struct{})
	var passes atomic.Int32
	crawlWorkerFunc = func(string) {
		passes.Add(1)
		<-release
	}

	id, started := requestCrawl("first")
	if !started {
		t.Fatal("first request did not start a crawl")
	}
	for i := 0; i < 5; i++ {
		requestCrawl("concurrent")
	}

	close(release)
	waitForCrawlIdle(t)

	if got := passes.Load(); got != 2 {
		t.Fatalf("want 2 passes (1 live + 1 collapsed), got %d", got)
	}
	if got := statusOf(t, id); got != "completed" {
		t.Fatalf("want completed, got %q", got)
	}
}

// TestFailedPassDefersRerun asserts the safety rule: if the pass that just
// finished FAILED, a pending re-run is deferred rather than retried
// immediately. Otherwise a persistent fault (bad credentials, R2 outage)
// would be attempted twice back to back.
func TestFailedPassDefersRerun(t *testing.T) {
	resetCrawlState()
	defer func() { crawlWorkerFunc = startCrawlWorker; resetCrawlState() }()

	release := make(chan struct{})
	var passes atomic.Int32
	crawlWorkerFunc = func(jobID string) {
		passes.Add(1)
		// Mimic what startCrawlWorker's finish closure does on failure:
		// write Status = "failed" and leave it alone.
		if v, ok := jobRegistry.Load(jobID); ok {
			if job, ok := v.(*CrawlJob); ok {
				job.Status = "failed"
				jobRegistry.Store(jobID, job)
			}
		}
		<-release
	}

	id, _ := requestCrawl("first")
	requestCrawl("during-failure") // sets pendingCrawlRerun

	close(release)
	waitForCrawlIdle(t)

	if got := passes.Load(); got != 1 {
		t.Fatalf("want 1 pass (re-run must be deferred after failure), got %d", got)
	}
	if got := statusOf(t, id); got != "failed" {
		t.Fatalf("terminal status must remain failed, got %q", got)
	}
}

// TestFailedPassNotRelabelledCompleted is the direct regression test for
// Correction B: runCrawlJob must not overwrite a "failed" status written by
// the worker's finish closure.
func TestFailedPassNotRelabelledCompleted(t *testing.T) {
	resetCrawlState()
	defer func() { crawlWorkerFunc = startCrawlWorker; resetCrawlState() }()

	crawlWorkerFunc = func(jobID string) {
		if v, ok := jobRegistry.Load(jobID); ok {
			if job, ok := v.(*CrawlJob); ok {
				job.Status = "failed"
				jobRegistry.Store(jobID, job)
			}
		}
	}

	id, _ := requestCrawl("only-pass")
	waitForCrawlIdle(t)

	if got := statusOf(t, id); got != "failed" {
		t.Fatalf("failed pass was relabelled %q; it must stay failed", got)
	}
}

// TestCooldownStampedForAutoOnly asserts the distinction between the two
// entry points: an automatic regeneration arms the cooldown, a manual crawl
// does not. A manual crawl is an operator action; the next automatic
// trigger after it is genuine.
func TestCooldownStampedForAutoOnly(t *testing.T) {
	resetCrawlState()
	defer func() { crawlWorkerFunc = startCrawlWorker; resetCrawlState() }()

	crawlWorkerFunc = func(string) {} // instant success

	requestCrawl("manual")
	waitForCrawlIdle(t)

	crawlMu.Lock()
	manualStamp := lastAutoCrawl
	crawlMu.Unlock()
	if !manualStamp.IsZero() {
		t.Fatalf("manual crawl must not stamp lastAutoCrawl, got %v", manualStamp)
	}

	// Clear the cooldown's effect on this call path by triggering directly;
	// maybeTriggerRegeneration is the automatic entry point.
	if id := maybeTriggerRegeneration("test"); id == "" {
		t.Fatal("automatic regeneration was suppressed unexpectedly")
	}
	waitForCrawlIdle(t)

	crawlMu.Lock()
	autoStamp := lastAutoCrawl
	crawlMu.Unlock()
	if autoStamp.IsZero() {
		t.Fatal("automatic regeneration must stamp lastAutoCrawl")
	}
}
