package stt

import (
	"encoding/json"
	"strings"
	"testing"
)

func makePackJSON(t *testing.T, p Pack) []byte {
	t.Helper()
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatalf("marshal fixture pack: %v", err)
	}
	return b
}

func validFixturePack() Pack {
	return Pack{
		Schema:     PackSchema,
		CreatedUTC: "2026-11-27T16:53:49Z",
		UpdatedUTC: "20261201141809",
		Source: PackSource{
			File:            "A World Full of Beauty - Larry Snyder___62.mp3",
			AudioHash:       "b9fcbf6a1339b3800547357594871265",
			SizeBytes:       20012954,
			DurationSeconds: 5002.606,
		},
		Transcript: PackTranscript{
			Text:         "First sentence. Second sentence.",
			TextSHA256:   "eabad5fe397c76152ef01c4fd78cc1d532b1f3fb6bf5dd48470428872e9e79e0",
			SegmentCount: 3,
			Segments: []PackSegment{
				{I: 0, Start: 0.0, End: 9.0, Text: "First sentence."},
				{I: 1, Start: 59.5, End: 64.0, Text: "Still minute zero."},
				{I: 2, Start: 64.0, End: 70.0, Text: "Now minute one."},
			},
		},
		Summary: &PackSummary{
			Abstract:         "An abstract about beauty and creation.",
			Model:            "qwen2.5-3b-instruct",
			PromptVersion:    "abstract-v9@3500",
			GeneratedUTC:     "2026-12-01T14:18:09Z",
			SourceTextSHA256: "eabad5fe397c76152ef01c4fd78cc1d532b1f3fb6bf5dd48470428872e9e79e0",
			Reviewed:         false,
		},
	}
}

func TestKeyDerivation(t *testing.T) {
	mp3 := "Test_Lecture___1.mp3"
	stem, err := Stem(mp3)
	if err != nil || stem != "Test_Lecture___1" {
		t.Fatalf("Stem(%q) = (%q, %v)", mp3, stem, err)
	}
	if k, err := LocalSTTFilename(mp3); err != nil || k != "Test_Lecture___1.stt.json" {
		t.Errorf("LocalSTTFilename = (%q, %v)", k, err)
	}
	if k, err := STTKey(mp3); err != nil || k != "Test_Lecture___1.stt.json.gz" {
		t.Errorf("STTKey = (%q, %v)", k, err)
	}
	if k, err := SlimKey(mp3); err != nil || k != "Test_Lecture___1.slim.json.gz" {
		t.Errorf("SlimKey = (%q, %v)", k, err)
	}
	if _, err := Stem("not-audio.txt"); err == nil {
		t.Errorf("expected error for non-mp3 filename")
	}
	if _, err := Stem(".mp3"); err == nil {
		t.Errorf("expected error for empty stem")
	}
}

func TestBucketMinuteBoundariesAndSilentMinutes(t *testing.T) {
	segs := []PackSegment{
		{I: 0, Start: 0.0, Text: "   "},          // skipped
		{I: 1, Start: 2.5, Text: "zero"},         // minute 0
		{I: 2, Start: 59.5, Text: "fiftynine"},   // minute 0
		{I: 3, Start: 61.4, Text: "sixtyone"},    // minute 1 — T must be 61.4, not 60
		{I: 4, Start: 185.2, Text: "three-five"}, // minute 3 — silent minute 2 omitted
	}
	got, err := Bucket(segs)
	if err != nil {
		t.Fatalf("Bucket error: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("len(blocks) = %d, want 3", len(got))
	}
	if got[0].T != 2.5 || got[0].Text != "zero fiftynine" {
		t.Errorf("block[0] = %+v", got[0])
	}
	if got[1].T != 61.4 || got[1].Text != "sixtyone" {
		t.Errorf("block[1] = %+v", got[1])
	}
	if got[2].T != 185.2 || got[2].Text != "three-five" {
		t.Errorf("block[2] = %+v", got[2])
	}
}

func TestBuildSlimDeterminismAndNonASCII(t *testing.T) {
	p := validFixturePack()
	p.Transcript.Segments = []PackSegment{
		{I: 0, Start: 0, Text: "Dorothee Sölle & Cézanne <tag>"},
		{I: 1, Start: 70, Text: "Café de la Paix"},
	}
	p.Summary.Abstract = "Sölle & Cézanne."
	p.Summary.Reviewed = true

	raw := makePackJSON(t, p)
	s1, b1, warnings, err := BuildSlim(raw)
	if err != nil {
		t.Fatalf("BuildSlim error: %v", err)
	}
	if len(warnings) != 0 {
		t.Errorf("unexpected warnings: %v", warnings)
	}
	if strings.HasSuffix(string(b1), "\n") {
		t.Errorf("json.Marshal output must not have trailing newline")
	}
	if !strings.Contains(s1.Blocks[0].Text, "Sölle") || !strings.Contains(s1.Abstract, "Sölle") {
		t.Errorf("non-ASCII lost: %+v", s1)
	}
	for i := 0; i < 5; i++ {
		_, b2, _, err := BuildSlim(raw)
		if err != nil {
			t.Fatalf("iteration %d error: %v", i, err)
		}
		if string(b1) != string(b2) {
			t.Fatalf("non-deterministic output on iteration %d", i)
		}
	}
}

func TestBuildSlimEmptyAbstractProducesEmptyHash(t *testing.T) {
	p := validFixturePack()
	p.Summary = nil
	raw := makePackJSON(t, p)

	s, _, _, err := BuildSlim(raw)
	if err != nil {
		t.Fatalf("BuildSlim error: %v", err)
	}
	if s.Abstract != "" || s.AbstractSHA256 != "" {
		t.Errorf("got abstract=%q hash=%q, want both empty", s.Abstract, s.AbstractSHA256)
	}
	if s.Reviewed {
		t.Errorf("reviewed = true with nil summary, want false")
	}
}

func TestBuildSlimWarnings(t *testing.T) {
	p := validFixturePack()
	p.Loop = &PackLoop{Flagged: true, Density: 0.194, Count: 294}
	p.Summary.SourceTextSHA256 = "different-hash"
	raw := makePackJSON(t, p)

	_, _, warnings, err := BuildSlim(raw)
	if err != nil {
		t.Fatalf("warnings should not cause hard reject: %v", err)
	}
	if len(warnings) != 2 {
		t.Fatalf("got %d warnings (%v), want 2 (loop + stale abstract)", len(warnings), warnings)
	}
}

func TestHardRejects(t *testing.T) {
	cases := map[string][]byte{
		"empty":            []byte(""),
		"invalid json":     []byte("{"),
		"utf8 bom":         append([]byte{0xEF, 0xBB, 0xBF}, makePackJSON(t, validFixturePack())...),
		"invalid utf8":     []byte{0xff, 0xfe, 0xfd},
		"wrong schema":     []byte(`{"schema":"stt-pack/2","source":{"file":"a.mp3"},"transcript":{"text":"x","segments":[{"start":0,"text":"x"}]}}`),
		"empty source":     []byte(`{"schema":"stt-pack/1","source":{"file":""},"transcript":{"text":"x","segments":[{"start":0,"text":"x"}]}}`),
		"empty transcript": []byte(`{"schema":"stt-pack/1","source":{"file":"a.mp3"},"transcript":{"text":"","segments":[]}}`),
	}
	for name, in := range cases {
		if _, _, _, err := BuildSlim(in); err == nil {
			t.Errorf("%s: expected hard reject, got nil error", name)
		}
	}
}

func TestPrepareUploadGatesAndMetadata(t *testing.T) {
	p := validFixturePack()
	raw := makePackJSON(t, p)
	target := p.Source.File

	// Wrong stem must hard reject (including case mismatch).
	if _, err := PrepareUpload(raw, "Other Lecture.mp3", p.Source.AudioHash); err == nil {
		t.Errorf("expected hard reject on stem mismatch")
	}
	if _, err := PrepareUpload(raw, strings.ToLower(target), p.Source.AudioHash); err == nil {
		t.Errorf("expected hard reject on case mismatch")
	}

	// Wrong audio_hash must hard reject.
	if _, err := PrepareUpload(raw, target, "00000000000000000000000000000000"); err == nil {
		t.Errorf("expected hard reject on audio_hash mismatch")
	}

	// Valid upload succeeds and round-trips through gzip + DecodeAndVerifySlim.
	pc, err := PrepareUpload(raw, target, p.Source.AudioHash)
	if err != nil {
		t.Fatalf("PrepareUpload error: %v", err)
	}
	if pc.STTKey != "A World Full of Beauty - Larry Snyder___62.stt.json.gz" {
		t.Errorf("unexpected STTKey: %q", pc.STTKey)
	}
	if pc.SlimKey != "A World Full of Beauty - Larry Snyder___62.slim.json.gz" {
		t.Errorf("unexpected SlimKey: %q", pc.SlimKey)
	}
	if pc.ReviewedString() != "false" {
		t.Errorf("ReviewedString = %q, want \"false\"", pc.ReviewedString())
	}

	// Decompressed canonical pack must be byte-identical to input.
	gotRaw, err := DecompressJSON(pc.STTGz)
	if err != nil || string(gotRaw) != string(raw) {
		t.Fatalf("canonical gzip round-trip failed: err=%v", err)
	}

	// DecodeAndVerifySlim must succeed with matching hashes and fail on any mismatch.
	verified, err := DecodeAndVerifySlim(pc.SlimGz, pc.SlimHash, pc.STTHash, pc.AbstractHash)
	if err != nil {
		t.Fatalf("DecodeAndVerifySlim failed: %v", err)
	}
	if verified.Abstract != p.Summary.Abstract {
		t.Errorf("verified abstract mismatch")
	}
	if _, err := DecodeAndVerifySlim(pc.SlimGz, "badhash", pc.STTHash, pc.AbstractHash); err == nil {
		t.Errorf("expected error on slim-hash mismatch")
	}
	if _, err := DecodeAndVerifySlim(pc.SlimGz, pc.SlimHash, "badhash", pc.AbstractHash); err == nil {
		t.Errorf("expected error on stt-hash mismatch")
	}
	if _, err := DecodeAndVerifySlim(pc.SlimGz, pc.SlimHash, pc.STTHash, "badhash"); err == nil {
		t.Errorf("expected error on abstract-hash mismatch")
	}

	// Sparse vs dense metadata when abstract is absent.
	p.Summary = nil
	rawNoAbs := makePackJSON(t, p)
	pcNoAbs, err := PrepareUpload(rawNoAbs, target, p.Source.AudioHash)
	if err != nil {
		t.Fatalf("PrepareUpload (no abstract) error: %v", err)
	}
	createMeta := pcNoAbs.CreateMetadataValues()
	if _, exists := createMeta["abstract-hash"]; exists {
		t.Errorf("CreateMetadataValues must omit empty abstract-hash (R2 sparse invariant)")
	}
	updateMeta := pcNoAbs.UpdateMetadataChanges()
	if v, exists := updateMeta["abstract-hash"]; !exists || v != "" {
		t.Errorf("UpdateMetadataChanges must include empty abstract-hash to delete prior value")
	}
	vals, dels := pcNoAbs.CatalogPatch()
	if _, exists := vals["abstract-hash"]; exists {
		t.Errorf("CatalogPatch values must not contain empty abstract-hash")
	}
	if len(dels) != 1 || dels[0] != "abstract-hash" {
		t.Errorf("CatalogPatch deletes = %v, want [abstract-hash]", dels)
	}
}
