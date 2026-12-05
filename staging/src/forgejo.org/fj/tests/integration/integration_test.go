// Package integration provides end-to-end tests for the fj CLI and the
// generated SDK against a live Forgejo instance. Mirrors the upstream
// forgejo-api Rust integration test pattern (forgejo container as CI service,
// admin token, create repos/issues/PRs and verify the API works).
//
// Run with: FORGEJO_TEST_URL=http://localhost:3000 FORGEJO_TEST_TOKEN=xxx go test ./tests/integration/...
// (without a reachable instance every test skips).
//
// Three suites live here:
//   - zz_generated_integration_test.go + api_case_test.go: one parity case
//     per generated `fj api` command, planned by client-go/gen from the same
//     swagger spec that generates the command (issue #176);
//   - cli_commands_test.go: the hand-written UX lifecycles and rendered output;
//   - fixtures_test.go: the fixture graph both resolve their entities against.
package integration

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"testing"
	"time"
)

// testURL returns the Forgejo instance URL for integration tests.
func testURL() string {
	if u := os.Getenv("FORGEJO_TEST_URL"); u != "" {
		return u
	}
	return "http://localhost:3000"
}

// testToken returns the admin API token for the test instance.
func testToken() string {
	return os.Getenv("FORGEJO_TEST_TOKEN")
}

// skipIfNoInstance skips tests when no live Forgejo is available.
func skipIfNoInstance(t *testing.T) {
	t.Helper()
	resp, err := http.Get(testURL() + "/api/v1/version")
	if err != nil || resp.StatusCode != 200 {
		t.Skipf("no Forgejo instance at %s — skipping integration test", testURL())
	}
}

// uniqueRepoName generates a name unique within this process AND across
// processes: the counter separates entities within a run, the nonce
// separates runs against a kept instance (local re-runs of a suite whose CI
// home is a throwaway container).
var (
	repoCounter int
	repoNonce   = time.Now().UnixNano() % 1e7
)

func uniqueRepoName(prefix string) string {
	repoCounter++
	return fmt.Sprintf("%s-test-%d-%d", prefix, repoNonce, repoCounter)
}

// createTestRepo creates a repo via the API and returns owner/name.
func createTestRepo(t *testing.T, name string) string {
	t.Helper()
	body := map[string]interface{}{
		"name":        name,
		"description": "integration test repo",
		"private":     true,
		"auto_init":   true,
	}
	bodyBytes, _ := json.Marshal(body)
	req, _ := http.NewRequest("POST", testURL()+"/api/v1/user/repos", bytes.NewReader(bodyBytes))
	req.Header.Set("Authorization", "token "+testToken())
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode >= 300 {
		t.Fatalf("create repo %s: %v (status %d)", name, err, resp.StatusCode)
	}
	return name
}

// testUser returns the admin username used for tests.
func testUser() string {
	if u := os.Getenv("FORGEJO_TEST_USER"); u != "" {
		return u
	}
	return "root"
}
