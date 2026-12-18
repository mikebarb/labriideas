package main

import (
	"strings"
	"testing"
)

func TestDeriveTrackName(t *testing.T) {
	tests := []struct {
		pack string
		want string
		ok   bool
	}{
		{"A Biblical World___27.stt.json", "A Biblical World___27.mp3", true},
		{"x.stt.json", "x.mp3", true},
		{".stt.json", "", false},      // empty stem
		{"x.json", "", false},         // not a pack name
		{"x.stt.json.bak", "", false}, // suffix must be terminal
	}
	for _, tc := range tests {
		got, err := deriveTrackName(tc.pack)
		if (err == nil) != tc.ok {
			t.Errorf("deriveTrackName(%q) err = %v, want ok=%v", tc.pack, err, tc.ok)
			continue
		}
		if got != tc.want {
			t.Errorf("deriveTrackName(%q) = %q, want %q", tc.pack, got, tc.want)
		}
	}
}

func TestDecideOutcome(t *testing.T) {
	tests := []struct {
		name     string
		existing string
		newHash  string
		reviewed string
		force    bool
		want     string
	}{
		{"empty existing is NEW", "", "aaa", "", false, outcomeNew},
		{"empty existing is NEW even if reviewed flag set", "", "aaa", "true", false, outcomeNew},
		{"equal is SKIP", "aaa", "aaa", "", false, outcomeSkip},
		{"equal is SKIP even when reviewed", "aaa", "aaa", "true", false, outcomeSkip},
		{"differing is UPDATE", "aaa", "bbb", "", false, outcomeUpdate},
		{"differing and reviewed is REVIEWED", "aaa", "bbb", "true", false, outcomeReviewed},
		{"differing and reviewed with force is UPDATE", "aaa", "bbb", "true", true, outcomeUpdate},
	}
	for _, tc := range tests {
		if got := decideOutcome(tc.existing, tc.newHash, tc.reviewed, tc.force); got != tc.want {
			t.Errorf("%s: decideOutcome(%q,%q,%q,%v) = %q, want %q",
				tc.name, tc.existing, tc.newHash, tc.reviewed, tc.force, got, tc.want)
		}
	}
}

func TestNearMissCatalogueName(t *testing.T) {
	index := map[string]map[string]string{
		"Talk___1.mp3":  {},
		"Other___2.mp3": {},
	}
	if got := nearMissCatalogueName(index, "talk___1.mp3"); got != "Talk___1.mp3" {
		t.Errorf("near miss = %q, want Talk___1.mp3", got)
	}
	if got := nearMissCatalogueName(index, "missing___9.mp3"); got != "" {
		t.Errorf("expected no near miss, got %q", got)
	}
}

// classifyPack reports NOT IN CATALOGUE before any validation, so an
// empty object is enough to exercise it.
func TestClassifyPackNotInCatalogue(t *testing.T) {
	index := map[string]map[string]string{"Talk___1.mp3": {}}
	c := classifyPack("Missing___2.stt.json", []byte(`{}`), index, false)
	if c.Outcome != outcomeNotInCatalogue {
		t.Fatalf("outcome = %q, want %q (reason: %s)", c.Outcome, outcomeNotInCatalogue, c.Reason)
	}
	if c.TrackFile != "Missing___2.mp3" {
		t.Errorf("TrackFile = %q, want Missing___2.mp3", c.TrackFile)
	}
}

func TestClassifyPackCaseMismatch(t *testing.T) {
	index := map[string]map[string]string{"Talk___1.mp3": {}}
	c := classifyPack("talk___1.stt.json", []byte(`{}`), index, false)
	if c.Outcome != outcomeNotInCatalogue {
		t.Fatalf("outcome = %q, want %q", c.Outcome, outcomeNotInCatalogue)
	}
	if !strings.Contains(c.Reason, "case mismatch") {
		t.Errorf("reason = %q, want a case-mismatch hint", c.Reason)
	}
}

func TestClassifyPackBadName(t *testing.T) {
	c := classifyPack("weird.json", []byte(`{}`), map[string]map[string]string{}, false)
	if c.Outcome != outcomeRejected {
		t.Fatalf("outcome = %q, want %q", c.Outcome, outcomeRejected)
	}
}

func TestExitCode(t *testing.T) {
	tests := []struct{ problems, failures, want int }{
		{0, 0, 0},
		{1, 0, 1},
		{0, 1, 2},
		{2, 3, 3},
	}
	for _, tc := range tests {
		if got := exitCode(tc.problems, tc.failures); got != tc.want {
			t.Errorf("exitCode(%d,%d) = %d, want %d",
				tc.problems, tc.failures, got, tc.want)
		}
	}
}
