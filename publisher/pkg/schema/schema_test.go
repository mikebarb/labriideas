package schema

import "testing"

// TestSchemaPartition verifies that CatalogSchema is the exact, disjoint
// union of Derived, Writable, and Companion — no field is unclassified,
// no field appears in two tiers, and no tier contains a field absent
// from CatalogSchema.
func TestSchemaPartition(t *testing.T) {
	seen := make(map[string]string, len(CatalogSchema))

	register := func(tier string, fields []string) {
		for _, f := range fields {
			if !IsSchemaField(f) {
				t.Errorf("tier %s field %q is missing from CatalogSchema", tier, f)
			}
			if prev, dup := seen[f]; dup {
				t.Errorf("field %q classified in both %s and %s", f, prev, tier)
			}
			seen[f] = tier
		}
	}

	register("derived", CatalogSchemaDerived)
	register("writable", CatalogSchemaWritable)
	register("companion", CatalogSchemaCompanion)

	for _, f := range CatalogSchema {
		if _, ok := seen[f]; !ok {
			t.Errorf("CatalogSchema field %q is not classified in any tier", f)
		}
	}

	if len(seen) != len(CatalogSchema) {
		t.Errorf("classified %d unique fields, CatalogSchema has %d (possible duplicate)", len(seen), len(CatalogSchema))
	}
}

// TestCompanionClassification confirms the four STT fields are recognised
// as Companion and NOT as Writable or Derived.
func TestCompanionClassification(t *testing.T) {
	want := []string{"stt-hash", "slim-hash", "abstract-hash", "stt-reviewed"}
	for _, f := range want {
		if !IsCompanion(f) {
			t.Errorf("IsCompanion(%q) = false, want true", f)
		}
		if IsWritable(f) {
			t.Errorf("IsWritable(%q) = true, want false (must not be human-authored)", f)
		}
		if IsDerived(f) {
			t.Errorf("IsDerived(%q) = true, want false (distinct from creation-only derived fields)", f)
		}
	}
}

// TestChecksumChangedFromBaseline confirms adding the companion tier
// altered the schema checksum from the v2.1 11-field baseline so stale
// CLI binaries are caught at startup.
func TestChecksumChangedFromBaseline(t *testing.T) {
	const v21Baseline = "d590340e0da9cf4f6c9cc53c2cb673b7bf7968b521212073477b7b23115f78e8"
	got := Checksum()
	if got == "" || len(got) != 64 {
		t.Fatalf("unexpected checksum format: %q", got)
	}
	if got == v21Baseline {
		t.Fatalf("schema checksum did not change after adding companion tier")
	}
	t.Logf("new 3-tier schema checksum: %s", got)
}
