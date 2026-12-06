package cmd

// Hermetic tests for the fj error and usage surface (issue #178).
//
// The two failures the CLI must never confuse — OUR git/flag broke, THE
// SERVER'S git broke — are both exercised here with no server beyond a local
// httptest handler: a flag mistake (one-line usage, no server accusation) and a
// server-side git failure (status first, origin named, body exactly once, no
// usage block).

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"

	forgejo "forgejo.org/client-go"
	"github.com/spf13/cobra"
)

// runRoot runs argv through the real surface and captures both process streams.
// ExecuteRoot writes the diagnostic to os.Stderr; the generated commands print
// payloads with fmt.Println and help text goes to cobra's default stdout, so
// both are captured as the real process would write them.
func runRoot(t *testing.T, root *cobra.Command, argv ...string) (code int, stdout, stderr string) {
	t.Helper()
	root.SetArgs(argv)

	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	oldOut, oldErr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = outW, errW
	outCh := make(chan string, 1)
	errCh := make(chan string, 1)
	go func() {
		var b bytes.Buffer
		_, _ = io.Copy(&b, outR)
		outCh <- b.String()
	}()
	go func() {
		var b bytes.Buffer
		_, _ = io.Copy(&b, errR)
		errCh <- b.String()
	}()

	code = ExecuteRoot(root)

	_ = outW.Close()
	_ = errW.Close()
	os.Stdout, os.Stderr = oldOut, oldErr
	return code, <-outCh, <-errCh
}

func newSurfaceRoot() *cobra.Command {
	return &cobra.Command{Use: "fj"}
}

// TestFlagErrorShape: a flag mistake gets THAT command's one-line usage — not
// the full command-tree dump, and never the message twice.
func TestFlagErrorShape(t *testing.T) {
	tests := []struct {
		name  string
		argv  []string
		build func() *cobra.Command
		want  []string
		deny  []string
	}{
		{
			name: "unknown flag",
			build: func() *cobra.Command {
				root := newSurfaceRoot()
				sub := &cobra.Command{Use: "do", RunE: func(*cobra.Command, []string) error { return nil }}
				sub.Flags().String("known", "", "known")
				root.AddCommand(sub)
				return root
			},
			argv: []string{"do", "--nope"},
			want: []string{"error: unknown flag: --nope", "usage: fj do [flags]"},
			deny: []string{"Error:", "Available Commands", "Global Flags", "Usage:"},
		},
		{
			name: "missing required flag",
			build: func() *cobra.Command {
				root := newSurfaceRoot()
				sub := &cobra.Command{Use: "compare", RunE: func(*cobra.Command, []string) error { return nil }}
				sub.Flags().String("basehead", "", "basehead")
				sub.Flags().Bool("files", false, "files")
				_ = sub.MarkFlagRequired("basehead")
				root.AddCommand(sub)
				return root
			},
			argv: []string{"compare"},
			want: []string{
				`error: required flag(s) "basehead" not set`,
				"usage: fj compare --basehead <string> [flags]",
			},
			deny: []string{"Available Commands", "Usage:"},
		},
		{
			// Cobra's arg validators return plain errors, so this one used to print
			// its message with no usage — every other usage error had one.
			name: "too few positional arguments",
			build: func() *cobra.Command {
				root := newSurfaceRoot()
				sub := &cobra.Command{
					Use:  "submit <PR> <REVIEW>",
					Args: cobra.ExactArgs(2),
					RunE: func(*cobra.Command, []string) error { return nil },
				}
				sub.Flags().String("event", "", "event")
				_ = sub.MarkFlagRequired("event")
				root.AddCommand(sub)
				return root
			},
			argv: []string{"submit"},
			want: []string{
				"error: accepts 2 arg(s), received 0",
				"usage: fj submit <PR> <REVIEW> --event <string> [flags]",
			},
			deny: []string{"Error:", "Available Commands", "Usage:"},
		},
		{
			name: "too many positional arguments",
			build: func() *cobra.Command {
				root := newSurfaceRoot()
				sub := &cobra.Command{
					Use:  "whoami",
					Args: cobra.NoArgs,
					RunE: func(*cobra.Command, []string) error { return nil },
				}
				root.AddCommand(sub)
				return root
			},
			argv: []string{"whoami", "extra"},
			want: []string{
				`error: unknown command "extra" for "fj whoami"`,
				"usage: fj whoami [flags]",
			},
			deny: []string{"Error:", "Available Commands", "Usage:"},
		},
		{
			name: "unknown subcommand",
			build: func() *cobra.Command {
				root := newSurfaceRoot()
				sub := &cobra.Command{Use: "pull"}
				sub.AddCommand(&cobra.Command{Use: "list", RunE: func(*cobra.Command, []string) error { return nil }})
				root.AddCommand(sub)
				return root
			},
			argv: []string{"pull", "merge"},
			want: []string{`unknown command "merge"`, "usage: fj pull [command]"},
			deny: []string{"Available Commands"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			code, stdout, stderr := runRoot(t, tc.build(), tc.argv...)
			if code != 1 {
				t.Errorf("exit code = %d, want 1 (stderr=%q)", code, stderr)
			}
			if stdout != "" {
				t.Errorf("stdout = %q, want empty (diagnostics belong on stderr)", stdout)
			}
			for _, w := range tc.want {
				if !strings.Contains(stderr, w) {
					t.Errorf("stderr missing %q:\n%s", w, stderr)
				}
			}
			for _, d := range tc.deny {
				if strings.Contains(stderr, d) {
					t.Errorf("stderr contains %q:\n%s", d, stderr)
				}
			}
			if n := strings.Count(stderr, "not set"); n > 1 {
				t.Errorf("message printed %d times, want once:\n%s", n, stderr)
			}
		})
	}
}

// TestAPIErrorShape is the #178 symptom reproduced locally: a 500 whose body is
// a git message read as fj's own git failure, because the status was buried
// mid-sentence and the bytes were printed twice.
func TestAPIErrorShape(t *testing.T) {
	const gitBody = `{"errors":["exit status 128 - error: Could not read da7c4ca3f4d1b6f0d5a4","exit status 128"]}`
	const notFoundBody = `{"errors":["The requested resource does not exist"]}`

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/boom500") {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(gitBody))
			return
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(notFoundBody))
	}))
	defer srv.Close()

	for _, tc := range []struct {
		name   string
		path   string
		status int
		origin string
		body   string
	}{
		{name: "500 server git failure", path: "boom500", status: 500, origin: "server error", body: "Could not read da7c4ca3f4d1b6f0d5a4"},
		{name: "404 request rejected", path: "missing404", status: 404, origin: "request rejected", body: "does not exist"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, stdout, stderr := runRoot(t, serverErrorRoot(tc.path, srv.URL, tc.status), "api", tc.path)
			if code != 1 {
				t.Errorf("exit = %d, want 1", code)
			}
			if stdout != "" {
				t.Errorf("stdout = %q, want empty", stdout)
			}
			head, rest, found := strings.Cut(stderr, "\n")
			if !found {
				t.Fatalf("stderr has no status line: %q", stderr)
			}
			if !strings.HasPrefix(head, "GET /api/v1") {
				t.Errorf("first line = %q, want the request line leading", head)
			}
			if !strings.Contains(head, "-> HTTP "+strconv.Itoa(tc.status)) {
				t.Errorf("first line = %q, want the status leading the diagnostic", head)
			}
			if !strings.Contains(head, tc.origin) {
				t.Errorf("first line = %q, want the origin named (%s)", head, tc.origin)
			}
			if strings.Contains(rest, "Available Commands") || strings.Contains(rest, "Usage:") {
				t.Errorf("usage block printed over a server error:\n%s", stderr)
			}
			if n := strings.Count(stderr, tc.body); n != 1 {
				t.Errorf("server body printed %d times, want exactly once:\n%s", n, stderr)
			}
			if strings.Contains(stderr, "\n\n") {
				t.Errorf("blank line in output (a body that looks printed twice):\n%s", stderr)
			}
		})
	}
}

// serverErrorRoot builds `fj api <path>` whose RunE returns exactly what
// client-go's handleError returns for a >=400 response: the SDK's own
// ErrorResponse, with the real *http.Response and body bytes behind it.
func serverErrorRoot(path, srvURL string, status int) *cobra.Command {
	root := newSurfaceRoot()
	api := &cobra.Command{Use: "api"}
	api.AddCommand(&cobra.Command{Use: path, RunE: func(*cobra.Command, []string) error {
		resp, err := http.Get(srvURL + "/api/v1/repos/o/r/" + path)
		if err != nil {
			return err
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		return &forgejo.ErrorResponse{
			Response: resp,
			Message:  strings.TrimSpace(string(body)),
			RawBody:  body,
		}
	}})
	root.AddCommand(api)
	return root
}

// TestVerboseRawDump: -v/--verbose is the only way to see status, headers and
// the body byte-for-byte; until now that required an external recording proxy.
func TestVerboseRawDump(t *testing.T) {
	const raw = "exit status 128 - error: Could not read da7c4ca3f4d1b6f0d5a4"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.Header().Set("X-Test-Marker", "raw-visible")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(raw))
	}))
	defer srv.Close()

	root := newSurfaceRoot()
	root.PersistentFlags().String("host", "", "host")
	api := &cobra.Command{Use: "api"}
	api.AddCommand(&cobra.Command{Use: "boom", RunE: func(*cobra.Command, []string) error {
		resp, err := http.Get(srv.URL + "/api/v1/boom")
		if err != nil {
			return err
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		return &forgejo.ErrorResponse{Response: resp, RawBody: body}
	}})
	root.AddCommand(api)

	code, _, stderr := runRoot(t, root, "-v", "api", "boom")
	if code != 1 {
		t.Errorf("exit = %d, want 1", code)
	}
	for _, want := range []string{"-> HTTP 500", "X-Test-Marker: raw-visible", raw} {
		if !strings.Contains(stderr, want) {
			t.Errorf("-v output missing %q:\n%s", want, stderr)
		}
	}
	if strings.Contains(stderr, "server said:") {
		t.Errorf("-v must dump raw bytes, not the shaped body:\n%s", stderr)
	}
}

// TestHelpShowsRequiredFlags is the discoverability half of #178: a required
// path param was indistinguishable from an optional query flag in one flat
// list, so the first guess cost a live round-trip to a running instance.
func TestHelpShowsRequiredFlags(t *testing.T) {
	code, stdout, stderr := runRoot(t, NewRootCmd(), "api", "repo", "get", "--help")
	if code != 0 {
		t.Fatalf("exit = %d (stderr=%s)", code, stderr)
	}
	if !strings.Contains(stdout, "Required Flags:") {
		t.Fatalf("--help has no Required Flags section:\n%s", stdout)
	}
	req := stdout[strings.Index(stdout, "Required Flags:"):strings.Index(stdout, "\nFlags:")]
	for _, want := range []string{"--owner", "--repo"} {
		if !strings.Contains(req, want) {
			t.Errorf("Required Flags section missing %s:\n%s", want, req)
		}
	}
	if strings.Contains(req, "--verbose") {
		t.Errorf("an optional flag leaked into Required Flags:\n%s", req)
	}

	// The parent listing names each subcommand's required flags inline.
	code, stdout, stderr = runRoot(t, NewRootCmd(), "api", "repo", "--help")
	if code != 0 {
		t.Fatalf("exit = %d (stderr=%s)", code, stderr)
	}
	line := commandListingLine(stdout, "get")
	if line == "" {
		t.Fatalf("`get` not in the `fj api repo` listing:\n%s", stdout)
	}
	if !strings.Contains(line, "[--owner <string> --repo <string>]") {
		t.Errorf("listing line missing the required flags: %q", line)
	}
}

func commandListingLine(help, name string) string {
	for _, l := range strings.Split(help, "\n") {
		if t := strings.TrimSpace(l); t == name || strings.HasPrefix(t, name+" ") {
			return t
		}
	}
	return ""
}

// TestRepoShorthandOnAnotherService: the same proof on a command outside
// `api repo`, so -r is a generator rule and not a lucky fit for one service.
// `api misc org-list-team-repo` is the awkward case: GET /teams/{id}/repos/
// {org}/{repo} — the repo param is last, --org is a separate required flag,
// and a mistake here would put the whole "tibrez/rhesadox" into the repo slot.
func TestRepoShorthandOnAnotherService(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":1,"name":"rhesadox"}`))
	}))
	defer srv.Close()
	t.Setenv("FORGEJO_TOKEN", "test-token")

	code, _, stderr := runRoot(t, NewRootCmd(), "--host", srv.URL,
		"api", "misc", "org-list-team-repo", "--id", "7", "--org", "acme", "-r", "tibrez/rhesadox")
	if code != 0 {
		t.Fatalf("exit = %d\nstderr: %s", code, stderr)
	}
	if want := "/api/v1/teams/7/repos/acme/rhesadox"; got != want {
		t.Errorf("server saw %q, want %q (owner/name must split into org + repo, repo last)", got, want)
	}
}

// TestRepoShorthandLeavesOwnerAlone: an explicit --owner is the caller's
// decision and adoption must not overwrite it.
func TestRepoShorthandLeavesOwnerAlone(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":1,"name":"rhesadox"}`))
	}))
	defer srv.Close()
	t.Setenv("FORGEJO_TOKEN", "test-token")

	code, _, stderr := runRoot(t, NewRootCmd(), "--host", srv.URL,
		"api", "repo", "get", "--owner", "explicit", "-r", "tibrez/rhesadox")
	if code != 0 {
		t.Fatalf("exit = %d\nstderr: %s", code, stderr)
	}
	if want := "/api/v1/repos/explicit/rhesadox"; got != want {
		t.Errorf("server saw %q, want %q (an explicit --owner wins)", got, want)
	}
}

// TestRepoShorthandWorksOnGeneratedTree: `fj api repo get -r owner/name` died
// at parsing ("unknown shorthand flag: 'r'") because the generated local --repo
// shadowed the persistent -r. The assertion is the path the server actually
// receives — the only proof the owner/name split happened.
func TestRepoShorthandWorksOnGeneratedTree(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":1,"name":"rhesadox","full_name":"tibrez/rhesadox"}`))
	}))
	defer srv.Close()
	t.Setenv("FORGEJO_TOKEN", "test-token")

	code, stdout, stderr := runRoot(t, NewRootCmd(), "--host", srv.URL, "api", "repo", "get", "-r", "tibrez/rhesadox")
	if code != 0 {
		t.Fatalf("exit = %d\nstderr: %s\nstdout: %s", code, stderr, stdout)
	}
	if want := "/api/v1/repos/tibrez/rhesadox"; got != want {
		t.Errorf("server saw %q, want %q (-r owner/name must fill the path params)", got, want)
	}
	if !strings.Contains(stdout, "rhesadox") {
		t.Errorf("stdout missing the payload: %s", stdout)
	}
}

// TestAdoptKeepsOwnerRepoWhole: the polished surface reads the persistent -r
// value itself (resolveClient splits it there). A command with NO local --repo
// must not be rewritten, or `-r tibrez/rhesadox` would reach those commands as
// `rhesadox`.
func TestAdoptKeepsOwnerRepoWhole(t *testing.T) {
	var observed string
	root := NewRootCmd()
	root.AddCommand(&cobra.Command{Use: "probe", RunE: func(c *cobra.Command, _ []string) error {
		observed = c.Flag("repo").Value.String()
		return nil
	}})

	code, _, stderr := runRoot(t, root, "probe", "-r", "tibrez/rhesadox")
	if code != 0 {
		t.Fatalf("exit = %d\n%s", code, stderr)
	}
	if observed != "tibrez/rhesadox" {
		t.Errorf("persistent -r became %q, want the untouched owner/name", observed)
	}
}

// TestGeneratedRepoFlagsCarryShorthand pins the generator output that makes the
// above possible, so a regen cannot silently drop it.
func TestGeneratedRepoFlagsCarryShorthand(t *testing.T) {
	api := findSubCmd(NewRootCmd(), "api")
	if api == nil {
		t.Fatal("`api` group not registered")
	}
	// The whole generated tree, not one service: every command that owns a repo
	// path param must take -r, or -r owner/name is dead there.
	var total, missing int
	walkCommands(api, func(c *cobra.Command) {
		f := c.LocalFlags().Lookup("repo")
		if f == nil {
			return
		}
		total++
		if f.Shorthand != "r" {
			missing++
			t.Errorf("%s: local --repo lacks -r", c.CommandPath())
		}
	})
	if total == 0 {
		t.Fatal("the generated tree has no --repo flags — the walk proves nothing")
	}
	if missing > 0 {
		t.Errorf("%d of %d generated --repo flags lack -r", missing, total)
	}
	// The count is pinned against the spec: 277 operations carry a {repo} path
	// param. A generator change that stopped emitting them (or started skipping
	// the shorthand for a service) shows up here as a number, not as 515 red
	// container tests.
	if total < 250 {
		t.Errorf("only %d generated --repo flags; the spec has 277 {repo} path params", total)
	}
}

// TestNoUsageBlockOnRuntimeError: a runtime failure that is not a flag problem
// (the polished inline guards, an auth failure) must not print a usage block —
// usage implies a usage problem, which over a server failure is a false
// accusation.
func TestNoUsageBlockOnRuntimeError(t *testing.T) {
	root := newSurfaceRoot()
	root.AddCommand(&cobra.Command{Use: "review", RunE: func(*cobra.Command, []string) error {
		return &loginError{host: "git.rezus.cloud"}
	}})
	code, _, stderr := runRoot(t, root, "review")
	if code != 1 {
		t.Errorf("exit = %d, want 1", code)
	}
	if !strings.Contains(stderr, "error: not logged in to git.rezus.cloud") {
		t.Errorf("stderr lost the cause:\n%s", stderr)
	}
	if strings.Contains(stderr, "Usage:") || strings.Contains(stderr, "Available Commands") {
		t.Errorf("usage block printed for a runtime error:\n%s", stderr)
	}
}

type loginError struct{ host string }

func (l *loginError) Error() string { return "not logged in to " + l.host }

// TestHarnessErrorContract: the container integration harness reads the status
// out of the CLI's stderr. This is the hermetic guard for that contract — if the
// shape changes, this test fails before the 515 container tests do.
func TestHarnessErrorContract(t *testing.T) {
	// The harness regex (api_case_test.go), mirrored here.
	statusRe := regexp.MustCompile(`(?m)^([A-Z]+) (\S+) -> HTTP (\d{3}) `)

	u, _ := url.Parse("http://instance/api/v1/repos/o/r/issues/1")
	root := newSurfaceRoot()
	api := &cobra.Command{Use: "api"}
	api.AddCommand(&cobra.Command{Use: "gone", RunE: func(*cobra.Command, []string) error {
		return &forgejo.ErrorResponse{
			Response: &http.Response{
				StatusCode: http.StatusForbidden,
				Request:    &http.Request{Method: "DELETE", URL: u},
			},
			RawBody: []byte(`{"errors":["issue is closed"]}`),
			Message: "issue is closed",
		}
	}})
	root.AddCommand(api)

	_, _, stderr := runRoot(t, root, "api", "gone")
	m := statusRe.FindStringSubmatch(stderr)
	if m == nil {
		t.Fatalf("harness regex does not match the surface:\n%s", stderr)
	}
	if m[1] != "DELETE" || m[2] != "/api/v1/repos/o/r/issues/1" || m[3] != "403" {
		t.Errorf("parsed %q %q %q, want DELETE /api/v1/repos/o/r/issues/1 403", m[1], m[2], m[3])
	}
}

// TestHarnessBusyWindowMarker: the parity runner keys the server's transient
// busy-window (issue #196) on two halves of the CLI's rendered stderr — the
// request line's 405 and the body's "Please try again later". Hermetic guard
// for that detection, same idea as TestHarnessErrorContract: if the surface
// stops carrying either half, a real busy window is classified as a hard
// parity break again (the flake this pins cost a 12-minute CI run).
func TestHarnessBusyWindowMarker(t *testing.T) {
	u, _ := url.Parse("http://instance/api/v1/repos/o/r/pulls/1/merge")
	root := newSurfaceRoot()
	api := &cobra.Command{Use: "api"}
	api.AddCommand(&cobra.Command{Use: "merge", RunE: func(*cobra.Command, []string) error {
		return &forgejo.ErrorResponse{
			Response: &http.Response{
				StatusCode: http.StatusMethodNotAllowed,
				Request:    &http.Request{Method: "POST", URL: u},
			},
			RawBody: []byte(`{"message":"Please try again later"}`),
			Message: "Please try again later",
		}
	}})
	root.AddCommand(api)

	_, _, stderr := runRoot(t, root, "api", "merge")
	if !strings.Contains(stderr, "HTTP 405 ") {
		t.Errorf("the surface does not carry the 405 status the runner keys on:\n%s", stderr)
	}
	if !strings.Contains(stderr, "Please try again later") {
		t.Errorf("the surface does not carry the busy marker the runner keys on:\n%s", stderr)
	}
}

// TestHelpAndStrayArgumentExits pins the behavior the rest of the surface must
// not disturb: asking for help is not an error (exit 0, on stdout), and an
// argument that matches no subcommand IS one (exit 1, on stderr), at the root and
// below it. installErrorSurface wraps each command's own argument validator and
// intercepts the help renderer; both touch exactly these paths. Cobra reaches for
// its legacyArgs/ArbitraryArgs fallback only when a command declares no validator,
// so a wrapper that overwrote the nil would silently change these four answers.
func TestHelpAndStrayArgumentExits(t *testing.T) {
	tests := []struct {
		name     string
		argv     []string
		wantCode int
		want     []string
		onStdout bool
		deny     []string
	}{
		{
			name:     "a bare group is help",
			argv:     []string{"review"},
			wantCode: 0,
			want:     []string{"Available Commands:", "fj review [command]"},
			onStdout: true,
		},
		{
			name:     "--help is help",
			argv:     []string{"wiki", "--help"},
			wantCode: 0,
			want:     []string{"Available Commands:", "fj wiki [command]"},
			onStdout: true,
		},
		{
			name:     "a stray argument at the root",
			argv:     []string{"nosuchthing"},
			wantCode: 1,
			want:     []string{`unknown command "nosuchthing" for "fj"`},
		},
		{
			// Below the root cobra does not reject a stray argument at all; the help
			// hook is what turns it into an error instead of a helpful exit 0. The hint
			// is cobra's own fuzzy matcher, reused so a near-miss names the command the
			// caller meant instead of nothing they could type next.
			name:     "a mistyped subcommand below the root",
			argv:     []string{"api", "repo", "compar"},
			wantCode: 1,
			want: []string{
				`unknown command "compar" for "fj api repo"`,
				"usage: fj api repo [command]",
				"Did you mean this?",
				"compare-diff",
			},
			deny: []string{"Available Commands:"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			code, stdout, stderr := runRoot(t, NewRootCmd(), tc.argv...)
			if code != tc.wantCode {
				t.Errorf("exit = %d, want %d (stdout=%q stderr=%q)", code, tc.wantCode, stdout, stderr)
			}
			stream := stderr
			if tc.onStdout {
				stream = stdout
				if stderr != "" {
					t.Errorf("stderr = %q, want empty (help is not an error)", stderr)
				}
			} else if stdout != "" {
				t.Errorf("stdout = %q, want empty (an error belongs on stderr)", stdout)
			}
			for _, w := range tc.want {
				if !strings.Contains(stream, w) {
					t.Errorf("output missing %q:\n%s", w, stream)
				}
			}
			for _, d := range tc.deny {
				if strings.Contains(stream, d) {
					t.Errorf("output contains %q:\n%s", d, stream)
				}
			}
		})
	}
}

// TestEnforcedRequiredFlagsAreShown is (b)'s pin, and #178's contract stated as
// one assertion: for every command in the tree, a flag it ENFORCES as required
// must appear in everything the command SHOWS — its --help Required Flags
// section, its usage line, and the parent listing that names each subcommand.
//
// Before this, the polished half enforced `required` with an inline sentence that
// nothing read: `fj pr create --help` listed no Required Flags and its refusal
// printed no usage, while `fj api …` showed both — the same input, two surfaces.
//
// No command's required set is hand-copied here. Which flags are required is the
// generator's and the descriptor's business (pinned against the spec and the
// descriptor in client-go/gen); what this test owns is that the CLI never shows a
// different answer than it enforces.
func TestEnforcedRequiredFlagsAreShown(t *testing.T) {
	root := NewRootCmd()
	installErrorSurface(root) // the same wiring the binary installs

	checked := 0
	walkCommands(root, func(c *cobra.Command) {
		marked := requiredFlags(c) // cobra's own required-flagging, as the surface reads it
		if len(marked) == 0 {
			return
		}
		checked++

		var help bytes.Buffer
		c.SetOut(&help)
		c.SetErr(&help)
		c.HelpFunc()(c, nil)
		h := help.String()

		// 1. --help: a Required Flags section exists and names each of them.
		if !strings.Contains(h, "Required Flags:") {
			t.Errorf("%s: enforces %v but --help has no Required Flags section", c.CommandPath(), marked)
		} else {
			section := h[strings.Index(h, "Required Flags:"):]
			if i := strings.Index(section, "\nFlags:"); i > 0 {
				section = section[:i]
			}
			for _, rendered := range marked {
				name := strings.Fields(rendered)[0]
				if !strings.Contains(section, name+" ") && !strings.Contains(section, name+"\n") && !strings.Contains(section, name+"  ") {
					t.Errorf("%s: --%s is enforced but absent from the Required Flags section", c.CommandPath(), name)
				}
				// It must not ALSO sit in the optional list: two answers for one flag.
				if opt := optionalFlagUsages(c); strings.Contains(opt, name+" ") {
					t.Errorf("%s: --%s appears as both required and optional", c.CommandPath(), name)
				}
			}
		}

		// 2. the usage line names them (this is what a refusal prints).
		if c.Runnable() {
			line := useLine(c)
			for _, rendered := range marked {
				if !strings.Contains(line, strings.Fields(rendered)[0]) {
					t.Errorf("%s: usage line %q omits enforced %s", c.CommandPath(), line, rendered)
				}
			}
		}

		// 3. the parent listing names them inline, so a caller choosing a
		//    subcommand sees the requirement before running it.
		if p := c.Parent(); p != nil {
			var ph bytes.Buffer
			p.SetOut(&ph)
			p.SetErr(&ph)
			p.HelpFunc()(p, nil)
			line := commandListingLine(ph.String(), c.Name())
			for _, rendered := range marked {
				if !strings.Contains(line, strings.Fields(rendered)[0]) {
					t.Errorf("%s: the listing line %q omits enforced %s", c.CommandPath(), line, rendered)
				}
			}
		}
	})

	if checked == 0 {
		t.Fatal("no command in the tree enforces a required flag — this test proves nothing")
	}
	// A floor, so a generator change that silently dropped required-flagging
	// cannot pass by checking zero commands. The exact counts live in
	// client-go/gen (against the spec and the descriptor).
	if checked < 20 {
		t.Errorf("only %d commands enforce a required flag; the CLI has far more required params", checked)
	}
}

// TestRefusalPrintsUsage: a required-flag refusal is a usage error, so it prints
// the command's one-line usage. The polished half used to print a bare sentence
// with no usage at all (#178).
func TestRefusalPrintsUsage(t *testing.T) {
	tests := []struct {
		name  string
		argv  []string
		want  []string
		count int // how many times the message may appear
	}{
		{
			name: "present but empty (the value half)",
			argv: []string{"issue", "create", "-r", "o/r", "--title", ""},
			want: []string{"error: --title is required", "usage: fj issue create --title <string> [flags]"},
		},
		{
			name: "absent (cobra's half)",
			argv: []string{"pr", "create", "-r", "o/r"},
			want: []string{`error: required flag(s) "head", "title" not set`, "usage: fj pr create --head <string> --title <string> [flags]"},
		},
		{
			name: "the hand-written seam",
			argv: []string{"release", "create", "-r", "o/r"},
			want: []string{`error: required flag(s) "tag" not set`, "usage: fj release create --tag <string> [flags]"},
		},
		{
			name: "a positional command, value empty",
			argv: []string{"review", "comment", "1", "2", "--body", "", "--path", "f"},
			want: []string{"error: --body is required", "usage: fj review comment <PR> <REVIEW> --body <string> --path <string> [flags]"},
		},
		{
			// --host is the persistent flag, which cobra cannot mark required on a
			// subcommand (MarkFlagRequired reports "no such flag"), so the value check
			// is the mechanism here — and it must still read as a usage error.
			name: "the persistent-flag seam (auth)",
			argv: []string{"auth", "login"},
			want: []string{"error: --host is required", "usage: fj auth login [flags]"},
		},
		{
			name: "the persistent-flag seam, a positional after it",
			argv: []string{"auth", "add-key", "sometoken"},
			want: []string{"error: --host is required", "usage: fj auth add-key [TOKEN] [flags]"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// No host, no server: a required-flag refusal fires before any request,
			// which is also what the assertion proves.
			code, stdout, stderr := runRoot(t, NewRootCmd(), tc.argv...)
			if code != 1 {
				t.Errorf("exit = %d, want 1 (stderr=%q)", code, stderr)
			}
			if stdout != "" {
				t.Errorf("stdout = %q, want empty", stdout)
			}
			for _, w := range tc.want {
				if !strings.Contains(stderr, w) {
					t.Errorf("stderr missing %q:\n%s", w, stderr)
				}
			}
			if strings.Contains(stderr, "not logged in") || strings.Contains(stderr, "could not determine host") {
				t.Errorf("the refusal reached client resolution instead of refusing the flag:\n%s", stderr)
			}
		})
	}
}
