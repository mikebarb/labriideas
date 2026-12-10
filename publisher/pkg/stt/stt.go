// Package stt owns the publisher's side of the stt-pack/1 → stt-slim/1
// interchange contract: key derivation, pack validation, deterministic
// slim projection, gzip compression, slim verification, and companion
// metadata construction.
//
// Both the HTTP server (/api/upload-stt, ReconcileAbstracts) and the
// bulk-upload CLI call this package so there is ONE authoritative
// projector and validator inside the publisher repository.
//
// ─── HASH CONTRACT (Invariant 14) ───
//
// All three SHA-256 digests are computed over UNCOMPRESSED UTF-8 bytes
// (never over gzip streams, so hashes remain independent of compression
// level and gzip headers):
//
//   - stt-hash:      SHA-256 hex of raw <stem>.stt.json bytes as stored
//   - slim-hash:     SHA-256 hex of json.Marshal(Slim) output
//   - abstract-hash: SHA-256 hex of UTF-8 Slim.Abstract bytes, or ""
//     when no abstract is present (NEVER the SHA-256 of
//     empty bytes).
package stt

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

	"github.com/mikebarb/labriideas-publisher/pkg/schema"
)

const (
	// PackSchema is the only canonical pack schema accepted by the publisher.
	PackSchema = "stt-pack/1"

	// SlimSchema is the schema identifier written into every generated slim file.
	SlimSchema = "stt-slim/1"
)

// ─── Key Derivation ──────────────────────────────────────────────────────────

// Stem strips the ".mp3" suffix from an MP3 filename, preserving the exact
// case of the stem (Invariant 5 & 11: filenames compare byte-for-byte).
// Returns an error if filename does not end in ".mp3" (case-insensitive
// extension check) or has an empty stem.
func Stem(mp3Filename string) (string, error) {
	if len(mp3Filename) <= 4 || !strings.EqualFold(mp3Filename[len(mp3Filename)-4:], ".mp3") {
		return "", fmt.Errorf("filename %q is not an .mp3 file", mp3Filename)
	}
	stem := mp3Filename[:len(mp3Filename)-4]
	if strings.TrimSpace(stem) == "" {
		return "", fmt.Errorf("filename %q has an empty stem", mp3Filename)
	}
	return stem, nil
}

// LocalSTTFilename returns the expected uncompressed local filename
// (<stem>.stt.json) corresponding to an MP3 filename.
func LocalSTTFilename(mp3Filename string) (string, error) {
	stem, err := Stem(mp3Filename)
	if err != nil {
		return "", err
	}
	return stem + ".stt.json", nil
}

// STTKey returns the R2 object key (<stem>.stt.json.gz) for the canonical
// pack belonging to mp3Filename.
func STTKey(mp3Filename string) (string, error) {
	stem, err := Stem(mp3Filename)
	if err != nil {
		return "", err
	}
	return stem + ".stt.json.gz", nil
}

// SlimKey returns the R2 object key (<stem>.slim.json.gz) for the derived
// browser working file belonging to mp3Filename.
func SlimKey(mp3Filename string) (string, error) {
	stem, err := Stem(mp3Filename)
	if err != nil {
		return "", err
	}
	return stem + ".slim.json.gz", nil
}

// ─── Canonical Pack Subset (stt-pack/1) ──────────────────────────────────────

// Pack models the subset of stt-pack/1 required by the publisher for
// validation, quality checks, and slim projection. Unknown fields in the
// canonical pack (tool, model, run, audit, tokens, etc.) are intentionally
// ignored during unmarshalling while the raw input bytes are preserved
// verbatim for hashing and R2 archival.
type Pack struct {
	Schema     string         `json:"schema"`
	CreatedUTC string         `json:"created_utc"`
	UpdatedUTC string         `json:"updated_utc"`
	Source     PackSource     `json:"source"`
	Loop       *PackLoop      `json:"loop,omitempty"`
	Transcript PackTranscript `json:"transcript"`
	Summary    *PackSummary   `json:"summary,omitempty"`
}

type PackSource struct {
	File            string  `json:"file"`
	AudioHash       string  `json:"audio_hash"`
	SizeBytes       int64   `json:"size_bytes"`
	DurationSeconds float64 `json:"duration_seconds"`
}

type PackLoop struct {
	Flagged bool    `json:"flagged"`
	Density float64 `json:"density"`
	Count   int     `json:"count"`
}

type PackTranscript struct {
	Text         string        `json:"text"`
	TextSHA256   string        `json:"text_sha256"`
	SegmentCount int           `json:"segment_count"`
	Segments     []PackSegment `json:"segments"`
}

type PackSegment struct {
	I     int     `json:"i"`
	Start float64 `json:"start"`
	End   float64 `json:"end"`
	Text  string  `json:"text"`
}

type PackSummary struct {
	Abstract         string `json:"abstract"`
	Model            string `json:"model"`
	PromptVersion    string `json:"prompt_version"`
	GeneratedUTC     string `json:"generated_utc"`
	SourceTextSHA256 string `json:"source_text_sha256"`
	Reviewed         bool   `json:"reviewed"`
}

// ─── Slim Browser Format (stt-slim/1) ────────────────────────────────────────

// Block is one minute of prose plus the seek time of its first segment.
//
// IMPORTANT: T is a seek target (the exact start time in seconds of the
// first non-empty segment placed in this minute bucket), NOT a bucket
// identity. Consumers should format T directly for display (e.g. hh:mm)
// and pass T directly to the audio player on click.
type Block struct {
	T    float64 `json:"t"`
	Text string  `json:"text"`
}

// Slim is the derived browser working format (stt-slim/1).
//
// Field order and JSON tags are pinned to match github.com/mikebarb/stt's
// internal/slim.Slim verbatim. Because slim-hash is SHA-256 over
// json.Marshal(Slim) (no indentation, no trailing newline, Go default HTML
// escaping), reordering fields or changing tags invalidates published
// hashes. Do not reorder.
//
// AbstractSHA256 may be empty: "" means no abstract exists, NEVER the
// SHA-256 of empty bytes.
type Slim struct {
	Schema          string  `json:"schema"`
	SourceFile      string  `json:"source_file"`
	STTSHA256       string  `json:"stt_sha256"`
	TextSHA256      string  `json:"text_sha256"`
	Abstract        string  `json:"abstract"`
	AbstractSHA256  string  `json:"abstract_sha256"`
	Reviewed        bool    `json:"reviewed"`
	DurationSeconds float64 `json:"duration_seconds"`
	Blocks          []Block `json:"blocks"`
}

// ─── Projection & Validation ─────────────────────────────────────────────────

// SHA256Hex computes the lowercase 64-char hex SHA-256 digest of b.
func SHA256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// Bucket groups transcript segments into minute blocks.
//
// Rule: minute := int(start) / 60, with each block's T taken from the first
// non-empty segment's exact Start time (landing click-to-seek on a spoken
// word boundary rather than minute*60). Segments are never split across
// boundaries, whitespace-only segments are skipped, and silent minutes emit
// no empty block.
func Bucket(segs []PackSegment) ([]Block, error) {
	out := make([]Block, 0, len(segs)/8+1)
	cur := -1

	for _, seg := range segs {
		text := strings.TrimSpace(seg.Text)
		if text == "" {
			continue
		}
		start := seg.Start
		if start < 0 {
			start = 0
		}
		minute := int(start) / 60
		if minute < 0 {
			minute = 0
		}

		if minute != cur {
			out = append(out, Block{T: start})
			cur = minute
		}
		b := &out[len(out)-1]
		if b.Text == "" {
			b.Text = text
		} else {
			b.Text += " " + text
		}
	}
	return out, nil
}

// BuildSlim validates raw (the exact uncompressed UTF-8 bytes of
// <stem>.stt.json) and projects it into stt-slim/1.
//
// Returns the Slim struct, its deterministic json.Marshal bytes, any
// non-blocking quality warnings, and an error on hard-reject violations.
//
// raw must be the original file bytes as stored — never an unmarshal +
// re-marshal round-trip, which would alter stt_sha256.
func BuildSlim(raw []byte) (*Slim, []byte, []string, error) {
	p, warnings, err := parseAndValidatePack(raw)
	if err != nil {
		return nil, nil, nil, err
	}

	blocks, err := Bucket(p.Transcript.Segments)
	if err != nil {
		return nil, nil, nil, err
	}
	if len(blocks) == 0 {
		return nil, nil, nil, errors.New("projection produced no non-empty blocks")
	}

	s := &Slim{
		Schema:          SlimSchema,
		SourceFile:      p.Source.File,
		STTSHA256:       SHA256Hex(raw),
		TextSHA256:      p.Transcript.TextSHA256,
		Reviewed:        p.Summary != nil && p.Summary.Reviewed,
		DurationSeconds: p.Source.DurationSeconds,
		Blocks:          blocks,
	}

	if p.Summary != nil {
		s.Abstract = strings.TrimSpace(p.Summary.Abstract)
	}
	if s.Abstract != "" {
		s.AbstractSHA256 = SHA256Hex([]byte(s.Abstract))
	}

	out, err := json.Marshal(s)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("marshal slim: %w", err)
	}
	return s, out, warnings, nil
}

// parseAndValidatePack enforces the pack-level hard rejects and collects
// non-blocking quality warnings.
func parseAndValidatePack(raw []byte) (*Pack, []string, error) {
	if len(raw) == 0 {
		return nil, nil, errors.New("pack is empty")
	}
	// Packs are written UTF-8 without BOM; a BOM would both fail JSON
	// parsing and corrupt stt-hash identity.
	if bytes.HasPrefix(raw, []byte{0xEF, 0xBB, 0xBF}) {
		return nil, nil, errors.New("pack contains a UTF-8 BOM (packs must be UTF-8 without BOM)")
	}
	// Go's encoding/json silently substitutes U+FFFD for invalid UTF-8
	// sequences inside strings; validate UTF-8 explicitly before parsing.
	if !utf8.Valid(raw) {
		return nil, nil, errors.New("pack is not valid UTF-8")
	}

	var p Pack
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, nil, fmt.Errorf("parse pack JSON: %w", err)
	}
	if p.Schema != PackSchema {
		return nil, nil, fmt.Errorf("unsupported pack schema %q, want %q", p.Schema, PackSchema)
	}
	if strings.TrimSpace(p.Source.File) == "" {
		return nil, nil, errors.New("source.file is empty")
	}
	if strings.TrimSpace(p.Transcript.Text) == "" || len(p.Transcript.Segments) == 0 {
		return nil, nil, errors.New("transcript is empty")
	}

	var warnings []string
	if p.Loop != nil && p.Loop.Flagged {
		warnings = append(warnings, fmt.Sprintf(
			"loop flagged: density %.4f, %d repetition(s); abstract may describe a damaged transcript",
			p.Loop.Density, p.Loop.Count))
	}
	if p.Summary != nil && strings.TrimSpace(p.Summary.Abstract) != "" {
		if p.Summary.SourceTextSHA256 != p.Transcript.TextSHA256 {
			warnings = append(warnings,
				"abstract is stale: summary.source_text_sha256 does not match transcript.text_sha256")
		}
	}
	prev := -1.0
	for _, seg := range p.Transcript.Segments {
		if seg.Start < prev {
			warnings = append(warnings, fmt.Sprintf(
				"segments are not in ascending start order (%.3f after %.3f); blocks may read out of order",
				seg.Start, prev))
			break
		}
		prev = seg.Start
	}

	return &p, warnings, nil
}

// ─── Publisher Upload Preparation ────────────────────────────────────────────

// PreparedCompanion holds every validated, hashed, and compressed artefact
// required to publish a lecture's companion material to R2, MP3 metadata,
// catalog.json.gz, and abstracts.json.gz.
type PreparedCompanion struct {
	TargetMP3    string   // exact MP3 R2 key (<stem>.mp3)
	STTKey       string   // <stem>.stt.json.gz
	SlimKey      string   // <stem>.slim.json.gz
	STTGz        []byte   // gzipped canonical pack bytes
	SlimGz       []byte   // gzipped stt-slim/1 JSON bytes
	Slim         *Slim    // projected slim struct
	SlimJSON     []byte   // uncompressed deterministic slim JSON bytes
	STTHash      string   // SHA-256 hex of raw uncompressed .stt.json
	SlimHash     string   // SHA-256 hex of SlimJSON
	AbstractHash string   // SHA-256 hex of Slim.Abstract, or "" if absent
	Reviewed     bool     // copy of Slim.Reviewed
	Warnings     []string // non-blocking quality warnings
}

// PrepareUpload performs all publisher-level validation and builds the
// compressed R2 payloads for a single lecture.
//
// targetMP3 is the exact R2 key of the target lecture (e.g. "Lecture.mp3").
// expectedAudioHash is the target MP3's audio-hash from R2/catalog (or from
// local hashing on a new upload); pass "" only if the target has no recorded
// audio-hash. When both expectedAudioHash and pack.source.audio_hash are
// non-empty and disagree, PrepareUpload returns a hard error.
func PrepareUpload(rawPack []byte, targetMP3 string, expectedAudioHash string) (*PreparedCompanion, error) {
	targetStem, err := Stem(targetMP3)
	if err != nil {
		return nil, fmt.Errorf("invalid target MP3: %w", err)
	}

	p, _, err := parseAndValidatePack(rawPack)
	if err != nil {
		return nil, err
	}

	// Hard gate: source.file stem must match the target MP3 stem
	// byte-for-byte. Allowing mismatches would weaken the 1:1 pairing
	// on which discovery, replacement, and deletion depend.
	packStem, err := Stem(p.Source.File)
	if err != nil {
		return nil, fmt.Errorf("invalid source.file %q in pack: %w", p.Source.File, err)
	}
	if packStem != targetStem {
		return nil, fmt.Errorf("source.file stem mismatch: pack has %q, target MP3 is %q",
			p.Source.File, targetMP3)
	}

	// Hard gate: audio-hash conflict prevents pairing a transcript with a
	// different recording that happens to share a filename.
	wantHash := strings.TrimSpace(expectedAudioHash)
	gotHash := strings.TrimSpace(p.Source.AudioHash)
	if wantHash != "" && gotHash != "" && !strings.EqualFold(wantHash, gotHash) {
		return nil, fmt.Errorf("audio_hash mismatch for %s: pack has %q, MP3 has %q",
			targetMP3, gotHash, wantHash)
	}

	slim, slimJSON, warnings, err := BuildSlim(rawPack)
	if err != nil {
		return nil, err
	}

	sttGz, err := CompressJSON(targetStem+".stt.json", rawPack)
	if err != nil {
		return nil, fmt.Errorf("compress canonical pack: %w", err)
	}
	slimGz, err := CompressJSON(targetStem+".slim.json", slimJSON)
	if err != nil {
		return nil, fmt.Errorf("compress slim file: %w", err)
	}

	return &PreparedCompanion{
		TargetMP3:    targetMP3,
		STTKey:       targetStem + ".stt.json.gz",
		SlimKey:      targetStem + ".slim.json.gz",
		STTGz:        sttGz,
		SlimGz:       slimGz,
		Slim:         slim,
		SlimJSON:     slimJSON,
		STTHash:      slim.STTSHA256,
		SlimHash:     SHA256Hex(slimJSON),
		AbstractHash: slim.AbstractSHA256,
		Reviewed:     slim.Reviewed,
		Warnings:     warnings,
	}, nil
}

// ReviewedString formats the boolean reviewed flag for R2 metadata and
// catalog storage ("true" or "false"). Always non-empty when STT exists,
// distinguishing unreviewed STT ("false") from absent STT ("").
func (pc *PreparedCompanion) ReviewedString() string {
	if pc.Reviewed {
		return "true"
	}
	return "false"
}

// UpdateMetadataChanges returns the map to pass to storage.Client.UpdateMetadata
// for an existing MP3. All four companion keys are present: when AbstractHash
// is "", UpdateMetadata's empty-means-delete contract removes any stale
// abstract-hash from R2 rather than leaving it behind.
func (pc *PreparedCompanion) UpdateMetadataChanges() map[string]string {
	return map[string]string{
		"stt-hash":      pc.STTHash,
		"slim-hash":     pc.SlimHash,
		"abstract-hash": pc.AbstractHash,
		"stt-reviewed":  pc.ReviewedString(),
	}
}

// CreateMetadataValues returns the SPARSE companion metadata map for a
// brand-new MP3 upload (UploadFile / PutObjectWithMetadata), omitting
// abstract-hash when empty so R2 never receives an empty-string header.
func (pc *PreparedCompanion) CreateMetadataValues() map[string]string {
	m := map[string]string{
		"stt-hash":     pc.STTHash,
		"slim-hash":    pc.SlimHash,
		"stt-reviewed": pc.ReviewedString(),
	}
	if pc.AbstractHash != "" {
		m["abstract-hash"] = pc.AbstractHash
	}
	return m
}

// CatalogPatch returns the (values, deletes) split for catalog.Store
// companion patching: non-empty fields go into values; an empty
// abstract-hash goes into deletes (written as "" per the dense invariant).
func (pc *PreparedCompanion) CatalogPatch() (map[string]string, []string) {
	values := map[string]string{
		"stt-hash":     pc.STTHash,
		"slim-hash":    pc.SlimHash,
		"stt-reviewed": pc.ReviewedString(),
	}
	var deletes []string
	if pc.AbstractHash != "" {
		values["abstract-hash"] = pc.AbstractHash
	} else {
		deletes = append(deletes, "abstract-hash")
	}
	return values, deletes
}

// ClearCompanionMetadataChanges returns the map for storage.Client.UpdateMetadata
// that deletes all companion keys from an MP3's R2 metadata (used by
// companion-only deletion /api/delete-stt).
func ClearCompanionMetadataChanges() map[string]string {
	changes := make(map[string]string, len(schema.CatalogSchemaCompanion))
	for _, f := range schema.CatalogSchemaCompanion {
		changes[f] = ""
	}
	return changes
}

// ClearCompanionCatalogDeletes returns the list of companion fields to blank
// out in catalog.json.gz when STT material is removed from a track.
func ClearCompanionCatalogDeletes() []string {
	deletes := make([]string, len(schema.CatalogSchemaCompanion))
	copy(deletes, schema.CatalogSchemaCompanion)
	return deletes
}

// ─── Slim Verification (ReconcileAbstracts) ──────────────────────────────────

// DecodeAndVerifySlim decompresses a <stem>.slim.json.gz payload fetched
// from R2 and verifies that its content matches the companion hashes
// recorded in the catalog. Any failure (corrupt gzip, wrong schema, or
// hash mismatch) returns an error so the caller can trigger self-healing
// from <stem>.stt.json.gz.
func DecodeAndVerifySlim(gzBytes []byte, expectedSlimHash, expectedSTTHash, expectedAbstractHash string) (*Slim, error) {
	raw, err := DecompressJSON(gzBytes)
	if err != nil {
		return nil, fmt.Errorf("decompress slim: %w", err)
	}

	if expectedSlimHash != "" {
		if got := SHA256Hex(raw); got != expectedSlimHash {
			return nil, fmt.Errorf("slim-hash mismatch: got %s, catalog expects %s", got, expectedSlimHash)
		}
	}

	var s Slim
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, fmt.Errorf("unmarshal slim: %w", err)
	}
	if s.Schema != SlimSchema {
		return nil, fmt.Errorf("unexpected slim schema %q, want %q", s.Schema, SlimSchema)
	}
	if expectedSTTHash != "" && s.STTSHA256 != expectedSTTHash {
		return nil, fmt.Errorf("slim stt_sha256 mismatch: slim has %s, catalog expects %s",
			s.STTSHA256, expectedSTTHash)
	}
	if s.Abstract == "" {
		if s.AbstractSHA256 != "" {
			return nil, errors.New("slim has empty abstract but non-empty abstract_sha256")
		}
	} else {
		if got := SHA256Hex([]byte(s.Abstract)); got != s.AbstractSHA256 {
			return nil, fmt.Errorf("slim internal abstract_sha256 mismatch: computed %s, stored %s",
				got, s.AbstractSHA256)
		}
	}
	if expectedAbstractHash != "" && s.AbstractSHA256 != expectedAbstractHash {
		return nil, fmt.Errorf("slim abstract_sha256 mismatch: slim has %s, catalog expects %s",
			s.AbstractSHA256, expectedAbstractHash)
	}

	return &s, nil
}

// ─── Gzip Helpers ────────────────────────────────────────────────────────────

// CompressJSON gzips raw JSON bytes with memberName set in the gzip header,
// matching pkg/catalog's convention for catalog.json.gz.
func CompressJSON(memberName string, raw []byte) ([]byte, error) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	gz.Name = memberName
	if _, err := gz.Write(raw); err != nil {
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// DecompressJSON gunzips a gzipped JSON payload back into raw bytes.
func DecompressJSON(gzBytes []byte) ([]byte, error) {
	r, err := gzip.NewReader(bytes.NewReader(gzBytes))
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return io.ReadAll(r)
}
