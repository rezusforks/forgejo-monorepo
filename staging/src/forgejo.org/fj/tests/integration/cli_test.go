// Building and running the fj binary — the process-wide helpers every
// suite in this package shares.
package integration

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
)

// buildFjBinary builds the fj CLI from the repo root once per process and
// returns its path (TestMain removes it).
func buildFjBinary(t *testing.T) string {
	t.Helper()
	buildOnce.Do(func() { fjBinaryPath = buildFj(t) })
	return fjBinaryPath
}

var (
	buildOnce    sync.Once
	fjBinaryPath string
)

// TestMain runs the suites and removes the shared binary afterwards.
func TestMain(m *testing.M) {
	code := m.Run()
	if fjBinaryPath != "" {
		os.RemoveAll(filepath.Dir(fjBinaryPath))
	}
	os.Exit(code)
}

func buildFj(t *testing.T) string {
	t.Helper()
	// Find the repo root (4 levels up from staging/src/forgejo.org/fj/tests/integration)
	repoRoot := os.Getenv("FORGEJO_REPO_ROOT")
	if repoRoot == "" {
		// Try to find it relative to the test file
		dir, _ := os.Getwd()
		for i := 0; i < 10; i++ {
			if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
				if _, err := os.Stat(filepath.Join(dir, "cmd", "fj")); err == nil {
					repoRoot = dir
					break
				}
			}
			dir = filepath.Dir(dir)
		}
	}
	if repoRoot == "" {
		t.Fatal("FORGEJO_REPO_ROOT not set and repo root not found")
	}

	dir, err := os.MkdirTemp("", "fj-bin-")
	if err != nil {
		t.Fatal(err)
	}
	binaryPath := filepath.Join(dir, "fj-test")
	cmd := exec.Command("go", "build", "-mod=mod", "-o", binaryPath, "./cmd/fj")
	cmd.Dir = repoRoot
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("build fj: %v", err)
	}
	return binaryPath
}

// runFj executes the fj binary with the given args and returns stdout.
func runFj(t *testing.T, binaryPath string, args ...string) (string, error) {
	t.Helper()
	out, _, err := runFjFull(t, binaryPath, args...)
	return out, err
}

// runFjFull is runFj plus stderr — for tests that assert on the error
// surface (fj prints handler errors to stderr, not stdout).
func runFjFull(t *testing.T, binaryPath string, args ...string) (string, string, error) {
	t.Helper()
	fullArgs := append([]string{"--host", testURL()}, args...)
	cmd := exec.Command(binaryPath, fullArgs...)
	cmd.Env = append(os.Environ(), "FORGEJO_TOKEN="+testToken())
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err != nil {
		t.Logf("fj %v\nstdout: %s\nstderr: %s", args, stdout.String(), stderr.String())
	}
	return stdout.String(), stderr.String(), err
}
