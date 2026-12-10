package abstracts

import "testing"

func TestMergeIndexUpsertAndRemove(t *testing.T) {
	base := &Index{
		Release: "r1",
		Abstracts: []Entry{
			{Filename: "a.mp3", Abstract: "old A", AbstractHash: "hA-old"},
			{Filename: "b.mp3", Abstract: "B", AbstractHash: "hB"},
		},
	}
	next, upserted, removed := mergeIndex(base,
		[]Entry{
			{Filename: "a.mp3", Abstract: "new A", AbstractHash: "hA-new"}, // update
			{Filename: "c.mp3", Abstract: "C", AbstractHash: "hC"},         // insert
			{Filename: "b.mp3", Abstract: "B", AbstractHash: "hB"},         // no-op
			{Filename: "", Abstract: "ignored", AbstractHash: "x"},         // empty name skipped
		},
		[]string{"does-not-exist"},
	)
	if upserted != 2 {
		t.Errorf("upserted = %d, want 2 (a update + c insert; no-op b skipped)", upserted)
	}
	if removed != 0 {
		t.Errorf("removed = %d, want 0", removed)
	}
	if next.Count != 3 {
		t.Errorf("count = %d, want 3", next.Count)
	}
	if next.Release != "r1" {
		t.Errorf("release = %q, want \"r1\" preserved", next.Release)
	}
	// Deterministically sorted by filename.
	if next.Abstracts[0].Filename != "a.mp3" || next.Abstracts[0].Abstract != "new A" {
		t.Errorf("first = %+v, want a.mp3 with new A", next.Abstracts[0])
	}
	if next.Abstracts[1].Filename != "b.mp3" {
		t.Errorf("second = %s, want b.mp3", next.Abstracts[1].Filename)
	}
	if next.Abstracts[2].Filename != "c.mp3" {
		t.Errorf("third = %s, want c.mp3", next.Abstracts[2].Filename)
	}
}

func TestMergeIndexRemoveOnly(t *testing.T) {
	base := &Index{
		Abstracts: []Entry{
			{Filename: "a.mp3", Abstract: "A", AbstractHash: "hA"},
			{Filename: "b.mp3", Abstract: "B", AbstractHash: "hB"},
		},
	}
	next, upserted, removed := mergeIndex(base, nil, []string{"a.mp3"})
	if upserted != 0 {
		t.Errorf("upserted = %d, want 0", upserted)
	}
	if removed != 1 {
		t.Errorf("removed = %d, want 1", removed)
	}
	if next.Count != 1 || next.Abstracts[0].Filename != "b.mp3" {
		t.Errorf("remaining = %+v, want only b.mp3", next.Abstracts)
	}
}

func TestMergeIndexNoChanges(t *testing.T) {
	base := &Index{
		Abstracts: []Entry{
			{Filename: "a.mp3", Abstract: "A", AbstractHash: "hA"},
		},
	}
	next, upserted, removed := mergeIndex(base,
		[]Entry{{Filename: "a.mp3", Abstract: "A", AbstractHash: "hA"}},
		nil,
	)
	if upserted != 0 || removed != 0 {
		t.Errorf("expected no changes, got upserted=%d removed=%d", upserted, removed)
	}
	if next.Count != 1 {
		t.Errorf("count = %d, want 1", next.Count)
	}
}

func TestMergeIndexRebuildFromEmpty(t *testing.T) {
	next, upserted, _ := mergeIndex(&Index{},
		[]Entry{{Filename: "a.mp3", Abstract: "A", AbstractHash: "hA"}},
		nil,
	)
	if upserted != 1 {
		t.Errorf("upserted = %d, want 1", upserted)
	}
	if next.Count != 1 || next.Abstracts[0].Filename != "a.mp3" {
		t.Errorf("rebuild from empty failed: %+v", next)
	}
}

func TestDecodeIndexRejectsEmptyFilename(t *testing.T) {
	// Gzip a fixture containing an empty filename, then decode.
	raw := []byte(`{"release":"r","count":1,"abstracts":[{"filename":"","abstract":"x","abstract-hash":"h"}]}`)
	gz, err := compressForTest(raw)
	if err != nil {
		t.Fatalf("compress: %v", err)
	}
	if _, err := decodeIndex(gz); err == nil {
		t.Errorf("expected error for empty filename entry")
	}
}

func TestDecodeIndexNormalizesNilToEmpty(t *testing.T) {
	raw := []byte(`{"release":"r","count":0,"abstracts":null}`)
	gz, err := compressForTest(raw)
	if err != nil {
		t.Fatalf("compress: %v", err)
	}
	idx, err := decodeIndex(gz)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if idx.Abstracts == nil {
		t.Errorf("nil abstracts should normalize to empty slice")
	}
	if idx.Count != 0 {
		t.Errorf("count = %d, want 0", idx.Count)
	}
}
