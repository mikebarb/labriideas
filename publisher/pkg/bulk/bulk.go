// Package bulk holds the pieces shared by the bulk CLI tools: the
// direct-R2 client wiring, the catalogue index loader, the companion
// object publisher, the server schema check, and the run-log plumbing.
//
// The tools talk to R2 directly rather than through the Go API, so
// neither one can trigger a catalogue rebuild; both surface
// ErrCatalogMissing / ErrAbstractsMissing and leave regeneration to the
// server.
package bulk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/mikebarb/labriideas-publisher/pkg/abstracts"
	"github.com/mikebarb/labriideas-publisher/pkg/cache"
	"github.com/mikebarb/labriideas-publisher/pkg/catalog"
	"github.com/mikebarb/labriideas-publisher/pkg/schema"
	"github.com/mikebarb/labriideas-publisher/pkg/storage"
	"github.com/mikebarb/labriideas-publisher/pkg/stt"
)

// logFile is the run log opened by SetupLogging. Package-level because
// each CLI binary is a single process with a single run log: Say writes
// to it, and the tools' own log.Printf output reaches it via
// log.SetOutput.
var logFile *os.File

// SetupLogging opens one timestamped log file per run and mirrors
// log.Printf to console and file. An empty dir disables logging
// (console only). prefix distinguishes the tools' log files, e.g.
// "bulk-upload" or "bulk-upload-stt".
func SetupLogging(dir, prefix string) {
	if dir == "" {
		return
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		log.Printf("warning: log directory unavailable (%v); console only", err)
		return
	}
	path := filepath.Join(dir,
		fmt.Sprintf("%s-%s.log", prefix, time.Now().Format("20060102-150405")))
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		log.Printf("warning: could not open log file (%v); console only", err)
		return
	}
	logFile = f
	log.SetOutput(io.MultiWriter(os.Stderr, f))
	fmt.Printf("📝 Logging to: %s\n", path)
}

// CloseLogging closes the run log, if one is open. Safe to call even
// when logging was disabled. os.Exit skips deferred closes; os.File
// writes are unbuffered, so no output is lost either way.
func CloseLogging() {
	if logFile != nil {
		logFile.Close()
		logFile = nil
	}
}

// Say writes to console AND the run log, so the dry-run plan is
// recoverable from the log file afterwards. Use it for report output;
// use log.Printf for events that want a timestamp.
func Say(format string, a ...any) {
	msg := fmt.Sprintf(format, a...)
	fmt.Print(msg)
	if logFile != nil {
		fmt.Fprint(logFile, msg)
	}
}

// BuildClient wires a direct-R2 storage client plus the two published
// index stores. No onMissing hook on either store: the CLI cannot start
// a crawl, so a missing artefact surfaces as an error the operator acts
// on (start the server to rebuild it).
func BuildClient() (*storage.Client, *catalog.Store, *abstracts.Store) {
	cfg, err := awsconfig.LoadDefaultConfig(context.Background(),
		awsconfig.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(
			os.Getenv("R2_ACCESS_KEY_ID"), os.Getenv("R2_SECRET_ACCESS_KEY"), "")),
		awsconfig.WithRegion("auto"))
	if err != nil {
		log.Fatalf("aws config: %v", err)
	}
	s3c := s3.NewFromConfig(cfg, func(o *s3.Options) {
		o.BaseEndpoint = aws.String("https://" + os.Getenv("R2_ACCOUNT_ID") + ".r2.cloudflarestorage.com")
	})
	client := storage.NewClient(s3c, os.Getenv("R2_BUCKET_NAME"))
	return client,
		catalog.NewStore(client, cache.NewCatalogCache()),
		abstracts.NewStore(client, cache.NewCatalogCache())
}

// LoadCatalogIndex reads catalog.json.gz from R2 and returns it keyed
// by filename, with every value flattened to a string via
// catalog.NormaliseValue (null/absent collapse to "" so callers can
// compare with ==).
func LoadCatalogIndex(ctx context.Context, store *catalog.Store) (map[string]map[string]string, error) {
	data, _, err := store.Load(ctx)
	if err != nil {
		return nil, err
	}
	tracks, ok := data["tracks"].([]interface{})
	if !ok {
		return nil, errors.New("catalog has no tracks array")
	}
	index := make(map[string]map[string]string, len(tracks))
	for _, t := range tracks {
		m, ok := t.(map[string]interface{})
		if !ok {
			continue
		}
		row := make(map[string]string, len(m))
		for k, v := range m {
			row[k] = catalog.NormaliseValue(v)
		}
		index[row["filename"]] = row
	}
	return index, nil
}

// CheckServerSchema compares this binary's schema checksum against the
// server's. A mismatch means one side is stale — and a bulk run writing
// fields the running server would purge is worth catching first.
func CheckServerSchema(apiBase string) {
	resp, err := http.Get(strings.TrimRight(apiBase, "/") + "/api/schema/catalog")
	if err != nil {
		log.Fatalf("schema check: %v (use -skip-schema-check to bypass)", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		log.Fatalf("schema check: server returned %d", resp.StatusCode)
	}
	var got struct {
		Checksum string `json:"checksum"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		log.Fatalf("schema check: bad response: %v", err)
	}
	if want := schema.Checksum(); got.Checksum != want {
		log.Fatalf("schema drift: server %s, this binary %s — rebuild one of them "+
			"(use -skip-schema-check to bypass)", got.Checksum[:12], want[:12])
	}
}

// UploadCompanionObjects PUTs the two R2 objects for one companion.
// Idempotent at fixed keys: re-running after a partial failure simply
// overwrites the object with identical bytes. Both use PutObjectBytes
// which sets application/gzip, matching catalog.json.gz and
// abstracts.json.gz exactly.
func UploadCompanionObjects(ctx context.Context, client *storage.Client, pc *stt.PreparedCompanion) error {
	if err := client.PutObjectBytes(ctx, pc.STTKey, pc.STTGz); err != nil {
		return fmt.Errorf("PUT %s: %w", pc.STTKey, err)
	}
	if err := client.PutObjectBytes(ctx, pc.SlimKey, pc.SlimGz); err != nil {
		return fmt.Errorf("PUT %s: %w", pc.SlimKey, err)
	}
	return nil
}

// EnvOr returns the environment value for key, or def when it is unset
// or empty. Used as the default argument of flag.String so an env var
// supplies the value without the operator typing the flag.
func EnvOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// FirstN returns s truncated to at most n bytes. Used to show hash
// prefixes in the plan (a full hash is unreadable in a table).
func FirstN(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// HashOrDash renders a hash prefix, or "(none)" for an empty hash — an
// empty abstract-hash means the pack has no abstract, not the hash of
// empty bytes.
func HashOrDash(s string) string {
	if s == "" {
		return "(none)"
	}
	return FirstN(s, 8)
}
