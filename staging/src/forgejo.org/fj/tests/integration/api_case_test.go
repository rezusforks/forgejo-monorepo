package integration

// The parity runner for the generated API cases (zz_generated_integration_test.go).
//
// Every `fj api <service> <cmd>` is executed against the live instance next to
// a raw HTTP request built from the SAME case literal — method, path values,
// query and body — and the two must agree:
//
//   - the CLI never fails before reaching the server (a flag that does not
//     parse, a body that does not encode, a URL that does not build is a
//     client-side error and a hard failure, never a skip);
//   - both sides answer the same status class (2xx) or the same exact code;
//   - on a JSON 2xx the CLI output is valid JSON of the same top-level kind
//     as the server's (the SDK re-serializes through typed structs, so
//     equality ends at the shape);
//   - a seeded operation reaches its success path: a seeded GET answers 200
//     (or its declared Expect) and nothing seeded answers 5xx — fixture rot
//     and API changes fail loudly instead of degrading to "404 == 404".
//
// Mutating cases run each side against its own fresh fixture clone, so a
// merge, a delete or a create answers the same twice; synthesized string
// placeholders are made unique per side so a create never meets its twin.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// apiCase is one operation's plan — the literal the generator emits. It is
// the single source both sides of the parity check are built from.
type apiCase struct {
	OpID, Method, Path string
	Cmd                []string    // argv after `fj api`: service, command
	PathArgs           [][4]string // (path param, flag, fixture field | "", literal | "") in spec order
	Query              [][2]string // (flag, value) — required query params only
	Body, BodyFlag     string      // synthesized JSON and the flag carrying it
	BodyType           string      // SDK option type the wire body is marshaled through
	Needs              fxNeeds
	Mutating, Seeded   bool
	ReachOnly          bool // no path params; success depends on instance config
	Expect             int  // declared status for a seeded op (overrides the defaults)
}

// runAPICase is what every generated subtest calls.
func runAPICase(t *testing.T, binary string, c apiCase) {
	t.Helper()
	// Each side gets its own view of the fixture graph: a fresh clone per
	// side for mutations (identical starting state), the shared graph for reads.
	rawF, cliF := fxShared(t), fxShared(t)
	if c.Mutating && c.Needs != 0 {
		rawF, cliF = fxClone(t, c.Needs), fxClone(t, c.Needs)
	}
	raw := c.probeRaw(t, rawF, "raw")
	cli := c.runCLI(t, binary, cliF, "cli")
	if cli.clientErr != "" {
		t.Fatalf("fj %s failed before reaching the server (client-side error):\n%s", strings.Join(c.Cmd, " "), cli.clientErr)
	}
	if raw.err != "" {
		t.Fatalf("raw probe %s %s: %s", c.Method, raw.url, raw.err)
	}
	if raw.is2xx != cli.is2xx || (!raw.is2xx && raw.status != cli.status) {
		t.Fatalf("CLI and raw HTTP disagree: cli=%s raw=%d\n  url: %s\n  stderr: %s",
			describe(cli), raw.status, raw.url, indent(cli.stderr))
	}
	// The shape check applies when the CLI printed something: an empty output
	// is the SDK's documented behavior for a null result or an operation the
	// spec declares without a return (a server body beyond the spec is not
	// the CLI's to print).
	if raw.is2xx && raw.json && len(bytes.TrimSpace(cli.out)) > 0 {
		var v any
		if err := json.Unmarshal(cli.out, &v); err != nil {
			t.Fatalf("fj %s: 2xx output is not JSON: %v\n%s", strings.Join(c.Cmd, " "), err, indent(string(cli.out)))
		}
		if jsonKind(v) != jsonKind(raw.decoded) {
			t.Fatalf("fj %s: output is JSON %s but the server answered JSON %s", strings.Join(c.Cmd, " "), jsonKind(v), jsonKind(raw.decoded))
		}
	}
	if c.Seeded && !c.ReachOnly {
		switch {
		case c.Expect != 0:
			if raw.status != c.Expect {
				t.Fatalf("seeded %s %s answered %d, want the declared %d", c.Method, raw.url, raw.status, c.Expect)
			}
		case c.Method == "GET":
			if raw.status != 200 {
				t.Fatalf("seeded GET %s answered %d, want 200 — the fixture no longer reaches the success path (fixture rot or an API change)", raw.url, raw.status)
			}
		case raw.status >= 500:
			t.Fatalf("seeded %s %s answered a server error: %d %s", c.Method, raw.url, raw.status, raw.message)
		}
	}
	t.Logf("%-6s %-62s → %d (seeded=%v)", c.Method, raw.url, raw.status, c.Seeded)
}

// side is one side's outcome.
type side struct {
	status    int // exact code (raw) or the code parsed from the CLI's error
	is2xx     bool
	err       string // transport-level failure (raw only)
	clientErr string // non-HTTP failure (CLI only)
	out       []byte // response body / CLI stdout
	stderr    string
	json      bool // the server answered application/json
	decoded   any
	message   string
	url       string
}

func describe(s side) string {
	if s.is2xx {
		return "2xx"
	}
	return strconv.Itoa(s.status)
}

var (
	httpStatusRe = regexp.MustCompile(`(?m)^[A-Z]+ \S+ -> HTTP (\d{3}) `)
	probeClient  = &http.Client{Timeout: 60 * time.Second}
)

// probeRaw sends the request the SDK would send: the same path (values
// substituted, joined and cleaned exactly like the SDK's JoinPath), the same
// query encoding, the same wire body.
// apiBase is the instance's /api/v1 URL — the one place both raw views
// (the API parity probe and the polished-command post-conditions) start from.
func apiBase(t *testing.T) *url.URL {
	t.Helper()
	base, err := url.Parse(testURL())
	if err != nil {
		t.Fatalf("FORGEJO_TEST_URL: %v", err)
	}
	return base.JoinPath("api", "v1")
}

func (c apiCase) probeRaw(t *testing.T, f *fixtureSet, tag string) side {
	t.Helper()
	u := apiBase(t).JoinPath(c.path(t, f))
	q := url.Values{}
	for _, kv := range c.Query {
		q.Set(strings.TrimPrefix(kv[0], "--"), kv[1])
	}
	u.RawQuery = q.Encode()
	var body io.Reader
	if c.Body != "" {
		body = strings.NewReader(c.wireBody(t, tag))
	}
	req, err := http.NewRequest(c.Method, u.String(), body)
	if err != nil {
		t.Fatalf("%s: build request: %v", c.OpID, err)
	}
	req.Header.Set("Authorization", "token "+testToken())
	if c.Body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := probeClient.Do(req)
	s := side{url: u.String()}
	if err != nil {
		s.err = err.Error()
		return s
	}
	defer resp.Body.Close()
	s.out, _ = io.ReadAll(resp.Body)
	s.status, s.is2xx = resp.StatusCode, resp.StatusCode/100 == 2
	s.json = strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json")
	if s.json && len(bytes.TrimSpace(s.out)) > 0 {
		_ = json.Unmarshal(s.out, &s.decoded)
		var e struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(s.out, &e) == nil {
			s.message = e.Message
		}
	}
	return s
}

// runCLI executes `fj api <Cmd> --flag value …` and parses the outcome. The
// CLI's error surface (pkg/cmd/errors.go) leads every API failure with its
// request line — `METHOD path -> HTTP NNN (origin)` — and nothing else is
// printed before it, so the status is read from exactly that line and a "404"
// inside rendered content can never be mistaken for one. Anything that does not
// match is a failure that never reached the server (a flag error), which is a
// different verdict: see runAPICase.
//
// This is the container half of a contract the hermetic tier guards too
// (pkg/cmd/errors_test.go TestHarnessErrorContract mirrors this regex), so a
// change to the error shape fails a fast unit test before 515 tests here.
func (c apiCase) runCLI(t *testing.T, binary string, f *fixtureSet, tag string) side {
	t.Helper()
	args := append([]string{"--host", testURL(), "api"}, c.Cmd...)
	for _, a := range c.PathArgs {
		args = append(args, a[1], c.argValue(t, f, a))
	}
	for _, kv := range c.Query {
		args = append(args, kv[0], kv[1])
	}
	if c.Body != "" {
		args = append(args, c.BodyFlag, c.uniqueBody(tag))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Env = append(os.Environ(), "FORGEJO_TOKEN="+testToken())
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	s := side{out: stdout.Bytes(), stderr: stderr.String()}
	if err == nil {
		s.status, s.is2xx = 200, true
		return s
	}
	if m := httpStatusRe.FindStringSubmatch(s.stderr); m != nil {
		s.status, _ = strconv.Atoi(m[1])
		return s
	}
	s.clientErr = s.stderr
	return s
}

func (c apiCase) path(t *testing.T, f *fixtureSet) string {
	p := c.Path
	for _, a := range c.PathArgs {
		p = strings.ReplaceAll(p, "{"+a[0]+"}", c.argValue(t, f, a))
	}
	return p
}

func (c apiCase) argValue(t *testing.T, f *fixtureSet, a [4]string) string {
	if a[2] == "" {
		return a[3]
	}
	return f.value(t, a[2])
}

// uniqueBody makes the synthesized placeholders unique per side so a create
// never collides with its twin on the other side.
func (c apiCase) uniqueBody(tag string) string {
	return strings.ReplaceAll(c.Body, "fj-test", "fj-test-"+tag)
}

// wireBody is the exact bytes the SDK sends for the synthesized body: the
// literal decoded into the SDK option type and re-marshaled (omitempty,
// field order and all), so both sides post identical payloads.
func (c apiCase) wireBody(t *testing.T, tag string) string {
	t.Helper()
	body := c.uniqueBody(tag)
	proto, ok := apiBodyTypes[c.BodyType]
	if !ok {
		return body
	}
	v := reflect.New(reflect.TypeOf(proto))
	if err := json.Unmarshal([]byte(body), v.Interface()); err != nil {
		t.Fatalf("%s: synthesized body is not valid for %s: %v", c.OpID, c.BodyType, err)
	}
	b, err := json.Marshal(v.Interface())
	if err != nil {
		t.Fatalf("%s: marshal %s: %v", c.OpID, c.BodyType, err)
	}
	return string(b)
}

// jsonKind names a decoded value's top-level shape.
func jsonKind(v any) string {
	switch v.(type) {
	case nil:
		return "null"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	case string:
		return "string"
	case float64, bool:
		return "scalar"
	}
	return fmt.Sprintf("%T", v)
}

func indent(s string) string {
	return strings.TrimSpace("  " + strings.ReplaceAll(strings.TrimSpace(s), "\n", "\n  "))
}
