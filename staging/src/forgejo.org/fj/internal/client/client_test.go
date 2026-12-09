package client

import "testing"

// TestNormalizeURL pins the host canonicalization both request paths share
// (FromToken/FromKeysURL): scheme prepended when absent, trailing slashes
// stripped — a browser-copied "https://git.rezus.cloud/" must not become a
// double-slash request path nor miss the key-store entry (issue #215).
func TestNormalizeURL(t *testing.T) {
	tests := []struct{ in, want string }{
		{"git.rezus.cloud", "https://git.rezus.cloud"},
		{"https://git.rezus.cloud", "https://git.rezus.cloud"},
		{"https://git.rezus.cloud/", "https://git.rezus.cloud"},
		{"https://git.rezus.cloud//", "https://git.rezus.cloud"},
		{"http://localhost:3001/", "http://localhost:3001"},
		{"localhost:3000", "https://localhost:3000"},
	}
	for _, tc := range tests {
		if got := normalizeURL(tc.in); got != tc.want {
			t.Errorf("normalizeURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
