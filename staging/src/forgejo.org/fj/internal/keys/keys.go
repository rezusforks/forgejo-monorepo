// Package keys manages the persistent authentication store for fj.
// It mirrors the Rust CLI's keys.json format (ADR-0004: token-only SDK,
// CLI owns auth).
package keys

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// KeyInfo is the top-level auth store, persisted as keys.json.
type KeyInfo struct {
	Hosts   map[string]*LoginInfo `json:"hosts"`
	Aliases map[string]string     `json:"aliases,omitempty"`
}

// LoginInfo holds credentials for one host.
// Application = a personal access token.
// OAuth = an OAuth2 token with refresh (from fj auth login browser flow).
type LoginInfo struct {
	Type         string `json:"type"` // "Application" or "OAuth"
	Token        string `json:"token"`
	RefreshToken string `json:"refresh_token,omitempty"` // OAuth only
	// ExpiresAt is the OAuth token expiry. The Rust CLI writes this as a unix
	// timestamp integer OR the sentinel string "never" (for Application tokens
	// that do not expire). We accept either to stay compatible with the Rust
	// keys.json format.
	ExpiresAt ExpiresAt `json:"expires_at,omitempty"` // OAuth only
}

// ExpiresAt tolerates either an integer unix timestamp or the Rust CLI's
// "never" sentinel string (written for non-expiring Application tokens).
type ExpiresAt int64

// UnmarshalJSON accepts numbers and strings. "never" (case-insensitive) maps
// to 0 (no expiry). Numeric strings are parsed as a unix timestamp.
func (e *ExpiresAt) UnmarshalJSON(data []byte) error {
	s := strings.TrimSpace(string(data))
	if s == "" || s == "null" {
		return nil
	}
	if strings.EqualFold(s, `"never"`) || s == `"never"` {
		*e = 0
		return nil
	}
	// try a plain integer
	var i int64
	if err := json.Unmarshal(data, &i); err == nil {
		*e = ExpiresAt(i)
		return nil
	}
	// fall back to a numeric string
	var str string
	if err := json.Unmarshal(data, &str); err == nil {
		if n, err := strconv.ParseInt(str, 10, 64); err == nil {
			*e = ExpiresAt(n)
			return nil
		}
		if strings.EqualFold(str, "never") {
			*e = 0
			return nil
		}
	}
	// unknown shape — treat as no expiry rather than failing the whole file
	*e = 0
	return nil
}

// keysPath returns the path to keys.json, mirroring the Rust CLI:
// ~/.local/share/forgejo-cli/keys.json (Linux XDG)
func keysPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	// XDG_DATA_HOME override
	if xdg := os.Getenv("XDG_DATA_HOME"); xdg != "" {
		return filepath.Join(xdg, "forgejo-cli", "keys.json"), nil
	}
	return filepath.Join(home, ".local", "share", "forgejo-cli", "keys.json"), nil
}

// Load reads keys.json, returning an empty KeyInfo if it doesn't exist.
func Load() (*KeyInfo, error) {
	path, err := keysPath()
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return &KeyInfo{Hosts: map[string]*LoginInfo{}}, nil
		}
		return nil, fmt.Errorf("reading keys.json: %w", err)
	}
	var ki KeyInfo
	if err := json.Unmarshal(data, &ki); err != nil {
		return nil, fmt.Errorf("parsing keys.json: %w", err)
	}
	if ki.Hosts == nil {
		ki.Hosts = map[string]*LoginInfo{}
	}
	return &ki, nil
}

// Save writes keys.json atomically.
func (ki *KeyInfo) Save() error {
	path, err := keysPath()
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return fmt.Errorf("creating keys dir: %w", err)
	}
	data, err := json.MarshalIndent(ki, "", "  ")
	if err != nil {
		return fmt.Errorf("marshaling keys.json: %w", err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		return fmt.Errorf("writing keys.json: %w", err)
	}
	return nil
}

// GetLogin returns the LoginInfo for a host, or nil if not found.
//
// The lookup tolerates spelling: the caller's host and the store's key are
// compared under LoginKey (scheme and default port stripped), so a login
// stored as "http://localhost:3000" is found by "-H localhost:3000" and
// vice versa — issue #140. An exact key still wins without scanning, and
// every resolver in pkg/cmd funnels through here, so the store owns the
// keying in one place.
func (ki *KeyInfo) GetLogin(host string) *LoginInfo {
	if ki == nil || ki.Hosts == nil {
		return nil
	}
	if li, ok := ki.Hosts[host]; ok {
		return li
	}
	want := LoginKey(host)
	for key, li := range ki.Hosts {
		if LoginKey(key) == want {
			return li
		}
	}
	return nil
}

// LoginKey normalizes a host spelling to the login-lookup key: scheme,
// default port and trailing slashes stripped — "http://localhost:3000",
// "https://git.rezus.cloud/" and "git.rezus.cloud" are all the same host
// (a browser-copied URL with a trailing slash must find the same entry as
// the bare form, issue #215). A non-default port survives (it changes the
// host), and a bare host is returned as-is.
func LoginKey(host string) string {
	h := strings.TrimRight(host, "/")
	if i := strings.Index(h, "://"); i >= 0 {
		h = h[i+3:]
	}
	h = strings.TrimRight(h, "/")
	if hp, port, err := net.SplitHostPort(h); err == nil && (port == "80" || port == "443") {
		h = hp
	}
	return h
}

// SetLogin sets the LoginInfo for a host. The store key is canonical
// (LoginKey): whatever spelling the user logged in with, later lookups
// hit the exact-key fast path.
func (ki *KeyInfo) SetLogin(host string, li *LoginInfo) {
	ki.Hosts[LoginKey(host)] = li
}

// RemoveLogin deletes a host from the store.
func (ki *KeyInfo) RemoveLogin(host string) bool {
	if _, ok := ki.Hosts[host]; ok {
		delete(ki.Hosts, host)
		return true
	}
	return false
}

// ListHosts returns the sorted list of authenticated hosts.
func (ki *KeyInfo) ListHosts() []string {
	hosts := make([]string, 0, len(ki.Hosts))
	for h := range ki.Hosts {
		hosts = append(hosts, h)
	}
	return hosts
}
