// Copyright 2026 The Forgejo Authors.
// SPDX-License-Identifier: MIT

package keys

import "testing"

func testStore(hosts map[string]*LoginInfo) *KeyInfo {
	return &KeyInfo{Hosts: hosts, Aliases: map[string]string{}}
}

// TestGetLoginTolerantSpelling pins the one-place host keying (issue #140):
// resolvers used to look logins up under different spellings (the raw --host
// value vs a scheme-stripped one), so a login stored under one spelling was
// invisible to half the CLI. GetLogin compares caller host and store key
// under LoginKey, so any spelling of the same host finds the login — the
// issue's repro pairs included.
func TestGetLoginTolerantSpelling(t *testing.T) {
	login := &LoginInfo{Type: "Application", Token: "t"}

	t.Run("exact key wins fast", func(t *testing.T) {
		ki := testStore(map[string]*LoginInfo{"git.rezus.cloud": login})
		if got := ki.GetLogin("git.rezus.cloud"); got != login {
			t.Fatalf("exact key: got %v, want the stored login", got)
		}
	})

	t.Run("stored with scheme, asked bare (the #140 org-list miss)", func(t *testing.T) {
		ki := testStore(map[string]*LoginInfo{"http://localhost:3000": login})
		if got := ki.GetLogin("localhost:3000"); got != login {
			t.Fatalf("scheme-stripped lookup: got %v, want the stored login", got)
		}
	})

	t.Run("stored bare, asked with scheme (the #140 issue-list key)", func(t *testing.T) {
		ki := testStore(map[string]*LoginInfo{"localhost:3000": login})
		if got := ki.GetLogin("http://localhost:3000"); got != login {
			t.Fatalf("scheme-carrying lookup: got %v, want the stored login", got)
		}
	})

	t.Run("default ports fold away", func(t *testing.T) {
		ki := testStore(map[string]*LoginInfo{"example.com": login})
		if got := ki.GetLogin("https://example.com:443"); got != login {
			t.Fatalf(":443 lookup: got %v, want the stored login", got)
		}
		ki = testStore(map[string]*LoginInfo{"http://example.com:80": login})
		if got := ki.GetLogin("example.com"); got != login {
			t.Fatalf(":80 store, bare lookup: got %v, want the stored login", got)
		}
	})

	t.Run("a real port is part of the host", func(t *testing.T) {
		ki := testStore(map[string]*LoginInfo{"example.com:8443": login})
		if got := ki.GetLogin("example.com"); got != nil {
			t.Fatalf("different host answered %v, want nil", got)
		}
		if got := ki.GetLogin("https://example.com:8443"); got != login {
			t.Fatalf("port-carrying lookup: got %v, want the stored login", got)
		}
	})

	t.Run("different hosts never cross", func(t *testing.T) {
		ki := testStore(map[string]*LoginInfo{"a.example.com": login})
		if got := ki.GetLogin("b.example.com"); got != nil {
			t.Fatalf("other host answered %v, want nil", got)
		}
	})

	t.Run("empty store and nil receiver stay nil", func(t *testing.T) {
		if got := testStore(nil).GetLogin("git.rezus.cloud"); got != nil {
			t.Fatalf("empty store answered %v, want nil", got)
		}
		var ki *KeyInfo
		if got := ki.GetLogin("git.rezus.cloud"); got != nil {
			t.Fatalf("nil receiver answered %v, want nil", got)
		}
	})
}

// TestLoginKey pins the normalizer: scheme, default port and trailing
// slashes stripped,
// everything else survives verbatim.
func TestLoginKey(t *testing.T) {
	tests := []struct{ in, want string }{
		{"git.rezus.cloud", "git.rezus.cloud"},
		{"https://git.rezus.cloud", "git.rezus.cloud"},
		{"http://localhost:3000", "localhost:3000"},
		{"localhost:3000", "localhost:3000"},
		{"http://example.com:80", "example.com"},
		{"https://example.com:443", "example.com"},
		{"https://example.com:8443", "example.com:8443"},
		// trailing slashes: a browser-copied URL must find the same entry
		// as the bare form (#215)
		{"https://git.rezus.cloud/", "git.rezus.cloud"},
		{"https://git.rezus.cloud//", "git.rezus.cloud"},
		{"git.rezus.cloud/", "git.rezus.cloud"},
		{"http://localhost:3000/", "localhost:3000"},
	}
	for _, tc := range tests {
		if got := LoginKey(tc.in); got != tc.want {
			t.Errorf("LoginKey(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// TestSetLoginCanonicalizes: whatever spelling a login was written under,
// the store key is the LoginKey form — later lookups hit the exact-key fast
// path instead of the scan.
func TestSetLoginCanonicalizes(t *testing.T) {
	ki := testStore(map[string]*LoginInfo{}) // Load() never hands out a nil Hosts
	li := &LoginInfo{Token: "t"}
	ki.SetLogin("http://localhost:3000", li)
	if _, ok := ki.Hosts["localhost:3000"]; !ok {
		t.Fatalf("store key is %v, want the canonical localhost:3000", ki.Hosts)
	}
	if got := ki.GetLogin("http://localhost:3000"); got != li {
		t.Fatalf("round-trip: got %v, want the stored login", got)
	}
}
