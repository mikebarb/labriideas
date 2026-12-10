// Package abstracts owns the read-modify-write lifecycle of
// abstracts.json.gz in R2, tracking the published abstract for every
// transcript-bearing lecture.
//
// It is the deliberate parallel of pkg/catalog:
//
//   - Same R2 access pattern (HEAD → cache check → GET → decode → mutate
//     → encode → PUT → HEAD new ETag → cache update).
//   - Same derivation posture: the index is fully regenerable from the
//     catalogue and companion material.
//   - Same honest-failure posture: no path silently discards an error.
//
// The differences are architectural, not incidental:
//
//   - The index is a map keyed by exact MP3 filename, not a dense array
//     of tracks (an entry exists or it does not — there is no "" state).
//   - There is no third tier of fields, no derived-field concept, and no
//     append-only track lifecycle. One abstract per filename is the
//     entire contract.
//   - Missing is a first-class state (ErrAbstractsMissing) that the
//     caller reconciles by treating the world as "no abstracts yet" and
//     letting the crawl rebuild from companion material.
package abstracts

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"sort"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/mikebarb/labriideas-publisher/pkg/cache"
	"github.com/mikebarb/labriideas-publisher/pkg/storage"
)

// abstractsKey is the R2 object key for the consolidated abstract index.
const abstractsKey = "abstracts.json.gz"

// ErrAbstractsMissing reports that abstracts.json.gz does not exist in R2.
// Distinct from a transient read failure: a missing index is a valid
// starting state (rebuild-from-empty) and the caller may treat it as such.
var ErrAbstractsMissing = errors.New("abstracts.json.gz does not exist in R2")

// Entry is one published abstract.
//
// Filename is the exact MP3 R2 key (e.g. "<stem>.mp3"), matching the
// catalogue's primary key. AbstractHash is the SHA-256 hex of Abstract's
// UTF-8 bytes; empty when no abstract exists.
type Entry struct {
	Filename     string `json:"filename"`
	Abstract     string `json:"abstract"`
	AbstractHash string `json:"abstract-hash"`
}

// Index is the on-disk shape of abstracts.json.gz.
type Index struct {
	Release   string  `json:"release"`
	Count     int     `json:"count"`
	Abstracts []Entry `json:"abstracts"`
}

// Store couples the R2 client with the process-lifetime index cache.
type Store struct {
	client *storage.Client
	cache  *cache.CatalogCache

	// onMissing, when set, is invoked whenever LoadIndex discovers the
	// index is ABSENT from R2 (distinct from a transient failure). The
	// server wires this to a guarded crawl trigger; CLI tools leave it
	// nil and rebuild explicitly.
	onMissing func(reason string)
}

// NewStore builds a Store. Typically one per server process, constructed
// in main() alongside the catalog store.
func NewStore(client *storage.Client, c *cache.CatalogCache) *Store {
	return &Store{client: client, cache: c}
}

// SetOnMissing installs the regeneration hook. Kept as a setter rather
// than a NewStore parameter for symmetry with catalog.Store.
func (s *Store) SetOnMissing(fn func(reason string)) {
	s.onMissing = fn
}

// LoadIndex returns the current abstract index, using the RAM cache when
// its ETag matches R2's. A missing index is reported as
// ErrAbstractsMissing AND fires the onMissing hook so a rebuild starts.
// This is the public read path used by HTTP handlers.
func (s *Store) LoadIndex(ctx context.Context) (*Index, string, error) {
	return s.readIndex(ctx, true)
}

// LoadIndexNoTrigger is the repair-path read. A missing index is
// reported as ErrAbstractsMissing but does NOT fire the onMissing hook,
// because the caller IS the repair: reconcileAbstracts is about to
// create the index from the catalogue. Firing the trigger from within
// the repair would spawn a redundant full crawl for every reconcile
// that runs after the index was deleted. Used exclusively by
// reconcileAbstracts.
func (s *Store) LoadIndexNoTrigger(ctx context.Context) (*Index, string, error) {
	return s.readIndex(ctx, false)
}

// readIndex is the shared implementation. When fireOnMissing is true, a
// missing index invokes the onMissing hook so the caller's recovery
// pipeline can begin. When it is false, the missing state is returned
// to the caller silently, so a repair in progress does not trigger its
// own repair.
func (s *Store) readIndex(ctx context.Context, fireOnMissing bool) (*Index, string, error) {
	r2Head, err := s.client.GetMetadata(ctx, abstractsKey)
	if err != nil {
		var nf *types.NotFound
		if errors.As(err, &nf) {
			if fireOnMissing && s.onMissing != nil {
				s.onMissing("abstracts index missing")
			}
			return nil, "", fmt.Errorf("%w: %v", ErrAbstractsMissing, err)
		}
		return nil, "", fmt.Errorf("could not check abstracts ETag: %w", err)
	}
	r2Etag := ""
	if r2Head.ETag != nil {
		r2Etag = *r2Head.ETag
	}

	var gzBytes []byte
	ramEtag, ramBytes := s.cache.Get()
	if ramEtag == r2Etag && len(ramBytes) > 0 {
		gzBytes = ramBytes
	} else {
		fresh, err := s.client.GetObjectBytes(ctx, abstractsKey)
		if err != nil {
			s.cache.Clear()
			return nil, r2Etag, fmt.Errorf("could not fetch abstracts from R2: %w", err)
		}
		gzBytes = fresh
	}

	idx, err := decodeIndex(gzBytes)
	if err != nil {
		s.cache.Clear()
		return nil, r2Etag, err
	}
	return idx, r2Etag, nil
}

// SaveIndex serialises, compresses and uploads the abstract index, then
// refreshes the RAM cache with the NEW ETag (fetched, not assumed).
//
// Sort and count are recomputed here so no caller can violate the
// deterministic-ordering invariant.
func (s *Store) SaveIndex(ctx context.Context, idx *Index) error {
	if idx.Abstracts == nil {
		idx.Abstracts = []Entry{}
	}
	sort.Slice(idx.Abstracts, func(i, j int) bool {
		return idx.Abstracts[i].Filename < idx.Abstracts[j].Filename
	})
	idx.Count = len(idx.Abstracts)

	jsonBytes, err := json.Marshal(idx)
	if err != nil {
		return fmt.Errorf("failed to marshal abstracts: %w", err)
	}

	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	gz.Name = "abstracts.json"
	if _, err := gz.Write(jsonBytes); err != nil {
		return fmt.Errorf("failed to compress abstracts: %w", err)
	}
	if err := gz.Close(); err != nil {
		return fmt.Errorf("failed to finish compressing abstracts: %w", err)
	}
	gzBytes := buf.Bytes()

	if err := s.client.PutObjectBytes(ctx, abstractsKey, gzBytes); err != nil {
		return fmt.Errorf("failed to upload abstracts to R2: %w", err)
	}

	newHead, err := s.client.GetMetadata(ctx, abstractsKey)
	if err != nil {
		log.Printf("Warning: abstracts saved but new ETag check failed: %v", err)
		s.cache.Clear()
		return nil
	}
	newEtag := ""
	if newHead != nil && newHead.ETag != nil {
		newEtag = *newHead.ETag
	}
	s.cache.Update(newEtag, gzBytes)
	return nil
}

// ApplyReport summarises an ApplyChanges run.
type ApplyReport struct {
	Upserted int
	Removed  int
}

// ApplyChanges applies many abstract updates and removals in ONE load/save
// cycle. A missing index is treated as rebuild-from-empty, so the first
// run after a fresh deployment succeeds without operator intervention.
//
// If nothing changed, nothing is written: no HTTP call, no new ETag.
func (s *Store) ApplyChanges(ctx context.Context, upserts []Entry, removes []string) (*ApplyReport, error) {
	report := &ApplyReport{}
	if len(upserts) == 0 && len(removes) == 0 {
		return report, nil
	}

	idx, _, err := s.LoadIndex(ctx)
	if err != nil {
		if errors.Is(err, ErrAbstractsMissing) {
			idx = &Index{
				Release:   "rebuilt-" + time.Now().UTC().Format("2006-01-02T15:04:05Z"),
				Abstracts: []Entry{},
			}
		} else {
			return nil, err
		}
	}

	next, upserted, removed := mergeIndex(idx, upserts, removes)
	report.Upserted = upserted
	report.Removed = removed
	if upserted == 0 && removed == 0 {
		return report, nil
	}

	if err := s.SaveIndex(ctx, next); err != nil {
		return report, err
	}
	return report, nil
}

// MergeAndSave applies upserts and removes to a caller-provided base
// index and writes the result. Unlike ApplyChanges, it does NOT re-load
// from R2: the caller supplies the base it already holds, saving a
// round-trip and — critically for the reconciliation stage — avoiding
// the onMissing hook firing during a repair that is itself about to fix
// that same condition. ReconcileAbstracts is the only caller.
func (s *Store) MergeAndSave(ctx context.Context, base *Index, upserts []Entry, removes []string) (*ApplyReport, error) {
	report := &ApplyReport{}
	if base == nil {
		base = &Index{Abstracts: []Entry{}}
	}
	next, upserted, removed := mergeIndex(base, upserts, removes)
	report.Upserted = upserted
	report.Removed = removed
	if upserted == 0 && removed == 0 {
		return report, nil
	}
	if err := s.SaveIndex(ctx, next); err != nil {
		return report, err
	}
	return report, nil
}

// mergeIndex is the pure upsert/remove core of ApplyChanges, separated so
// it can be tested without R2. It preserves the current Release string
// when the source index already had one, and sorts by filename.
func mergeIndex(idx *Index, upserts []Entry, removes []string) (*Index, int, int) {
	byFilename := make(map[string]Entry, len(idx.Abstracts)+len(upserts))
	for _, e := range idx.Abstracts {
		byFilename[e.Filename] = e
	}

	upserted := 0
	for _, u := range upserts {
		if u.Filename == "" {
			continue
		}
		prev, exists := byFilename[u.Filename]
		if exists && prev.Abstract == u.Abstract && prev.AbstractHash == u.AbstractHash {
			continue
		}
		byFilename[u.Filename] = u
		upserted++
	}

	removed := 0
	for _, fn := range removes {
		if _, exists := byFilename[fn]; exists {
			delete(byFilename, fn)
			removed++
		}
	}

	next := &Index{
		Release:   idx.Release,
		Abstracts: make([]Entry, 0, len(byFilename)),
	}
	for _, e := range byFilename {
		next.Abstracts = append(next.Abstracts, e)
	}
	sort.Slice(next.Abstracts, func(i, j int) bool {
		return next.Abstracts[i].Filename < next.Abstracts[j].Filename
	})
	next.Count = len(next.Abstracts)
	return next, upserted, removed
}

// decodeIndex gunzips and unmarshals an abstracts.json.gz payload.
func decodeIndex(gzBytes []byte) (*Index, error) {
	r, err := gzip.NewReader(bytes.NewReader(gzBytes))
	if err != nil {
		return nil, fmt.Errorf("abstracts gunzip failed: %w", err)
	}
	defer r.Close()
	raw, err := io.ReadAll(r)
	if err != nil {
		return nil, fmt.Errorf("failed to read decompressed abstracts: %w", err)
	}
	var idx Index
	if err := json.Unmarshal(raw, &idx); err != nil {
		return nil, fmt.Errorf("abstracts JSON unmarshal failed: %w", err)
	}
	if idx.Abstracts == nil {
		idx.Abstracts = []Entry{}
	}
	// Dense within the index: an entry with an empty filename is
	// nonsensical and rejected loudly rather than silently dropped.
	for i, e := range idx.Abstracts {
		if e.Filename == "" {
			return nil, fmt.Errorf("abstracts entry %d has an empty filename", i)
		}
	}
	return &idx, nil
}
