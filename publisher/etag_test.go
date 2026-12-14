package main

import "testing"

func TestETagNormalizationAndMatch(t *testing.T) {
	const r2 = `"e2f2db9c9383ce96510cc7b26d440a78"`

	cases := []struct {
		name   string
		client string
		want   bool
	}{
		{"exact quoted match", `"e2f2db9c9383ce96510cc7b26d440a78"`, true},
		{"unquoted match", `e2f2db9c9383ce96510cc7b26d440a78`, true},
		{"weak etag match", `W/"e2f2db9c9383ce96510cc7b26d440a78"`, true},
		{"surrounding whitespace", `  "e2f2db9c9383ce96510cc7b26d440a78"  `, true},
		{"different hash", `e2d8118bda63b5d20e65040343a3c6d0`, false},
		{"empty client", ``, false},
		{"empty quoted client", `""`, false},
		{"weak empty client", `W/""`, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := etagsMatch(tc.client, r2); got != tc.want {
				t.Errorf("etagsMatch(%q, %q) = %v, want %v", tc.client, r2, got, tc.want)
			}
		})
	}

	// Empty R2 ETag must never match anything, even an empty client token.
	if etagsMatch("", "") || etagsMatch(`""`, `""`) {
		t.Error("etagsMatch must return false when both ETags normalize to empty")
	}
}
