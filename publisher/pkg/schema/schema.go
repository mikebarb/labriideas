package schema

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strings"
)

// CatalogSchema is the canonical field list for a catalog track entry.
// Order is document order; the checksum is computed over a sorted copy,
// so reordering here does NOT change the checksum — only adding,
// removing, or reclassifying a field does.
var CatalogSchema = []string{
	"filename",
	"hash",
	"audio-hash",
	"title",
	"artist",
	"speaker",
	"category",
	"genre",
	"keywords",
	"year",
	"topten",
	// Companion (STT) fields — machine-managed pointers to the lecture's
	// canonical .stt.json pack, derived .slim.json.gz working file, and
	// entry in abstracts.json.gz. Sparse in R2 metadata (absent when no
	// transcript exists), dense "" in catalog.json.gz.
	"stt-hash",
	"slim-hash",
	"abstract-hash",
	"stt-reviewed",
}

// CatalogSchemaDerived lists fields computed by the system.
// Derived fields are NEVER authored:
//   - never written by the CSV importer,
//   - never accepted by PatchTrack (values or deletes),
//   - never written to R2 metadata by an update request.
//
// AppendTrack is the one legitimate supply point: creation is where the
// derived values are first observed and recorded.
var CatalogSchemaDerived = []string{
	"filename",   // R2 object key — the primary key
	"hash",       // object ETag, observed at crawl time
	"audio-hash", // MD5 of audio frames, computed at upload
}

// CatalogSchemaWritable lists fields that can be authored.
var CatalogSchemaWritable = []string{
	"title",
	"artist",
	"speaker",
	"category",
	"genre",
	"keywords",
	"year",
	"topten",
}

// CatalogSchemaCompanion lists machine-managed fields owned exclusively by
// the STT companion pipeline.
//
// Like Derived fields, Companion fields are NEVER human-authored:
//   - never written by the CSV importer (pkg/diff only diffs Writable),
//   - never accepted by updateMetadataHandler or ordinary PatchTrack,
//   - displayed read-only in the browser MetadataEditor.
//
// Unlike Derived fields, Companion fields ARE mutable after MP3 creation,
// solely through the dedicated STT upload, STT delete, and self-healing
// reconciliation paths:
//   - stt-hash:      SHA-256 hex of the canonical <stem>.stt.json bytes
//                    (enables zero-HTTP skip checks in bulk-upload).
//   - slim-hash:     SHA-256 hex of the uncompressed <stem>.slim.json bytes
//                    (transcript presence indicator and browser cache key).
//   - abstract-hash: SHA-256 hex of the exact UTF-8 summary.abstract text
//                    (abstract presence indicator and consistency check
//                    against abstracts.json.gz; "" when no abstract exists).
//   - stt-reviewed:  "true" or "false" when STT is published; "" when no
//                    STT exists (distinguishes unreviewed text from absent).
var CatalogSchemaCompanion = []string{
	"stt-hash",
	"slim-hash",
	"abstract-hash",
	"stt-reviewed",
}

// IsDerived reports whether a field is computed by the system and must
// never appear in authoring input.
func IsDerived(field string) bool {
	for _, f := range CatalogSchemaDerived {
		if f == field {
			return true
		}
	}
	return false
}

// IsSchemaField reports whether a field belongs to the catalog schema.
func IsSchemaField(field string) bool {
	for _, f := range CatalogSchema {
		if f == field {
			return true
		}
	}
	return false
}

// IsWritable reports whether a field can be authored.
func IsWritable(field string) bool {
	for _, f := range CatalogSchemaWritable {
		if f == field {
			return true
		}
	}
	return false
}

// IsCompanion reports whether a field is owned by the STT companion
// pipeline. Ordinary metadata edit paths must reject these fields just
// like derived fields; only dedicated companion write paths may set or
// clear them.
func IsCompanion(field string) bool {
	for _, f := range CatalogSchemaCompanion {
		if f == field {
			return true
		}
	}
	return false
}

// Checksum computes the schema checksum over the canonical field list
// AND its classification.
//
// Canonical form: each field on its own line, prefixed by its class
// ("w:" writable, "d:" derived, or "c:" companion), sorted
// lexicographically, joined with "\n", then SHA-256 as hex.
//
// Moving a field between tiers changes the checksum — not just adding
// or removing a field. Reordering CatalogSchema does not.
//
// Record the value after any schema change; consumers compare it against
// the server's /api/schema/catalog response.
func Checksum() string {
	lines := make([]string, 0, len(CatalogSchema))
	for _, f := range CatalogSchema {
		class := "d"
		switch {
		case IsWritable(f):
			class = "w"
		case IsCompanion(f):
			class = "c"
		}
		lines = append(lines, class+":"+f)
	}
	sort.Strings(lines)
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return hex.EncodeToString(sum[:])
}
