package integration

// runPolishCase executes one generated polished-command test
// (zz_generated_command_test.go): `fj <group> <name> <args> [flags] [-r
// owner/repo]` against the fixture graph — a fresh clone for a mutating
// command, the shared graph for a read — asserting the declared output and
// then the declared post-condition through the raw API. A `fail` block
// asserts the refusal instead: a non-zero exit whose stderr says why.

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// polishCase and polishAfter mirror the generator's plan
// (client-go/gen/polish_tests.go). Needs is a fxNeeds expression in the
// generated table, so every need name is compile-checked.

type polishCase struct {
	Name     string // "<group>/<name>[:<scenario>]" — the test name; before ':' the command path
	OpID     string
	Args     []string    // positional args as {Field}/{Unique} placeholders
	Flags    [][2]string // ("--flag", value), after the positionals
	Needs    fxNeeds     // what a mutating command's clone must seed
	Mutating bool        // runs on a fresh fixture clone
	// RepoScoped: the command takes -r owner/repo; a host-scoped one does not.
	RepoScoped bool
	Expect     []string // stdout must contain each ({Field}/{ID}/{Unique} placeholders)
	After      *polishAfter
	Fail       string // stderr must contain this and the exit must be non-zero
}

type polishAfter struct {
	Path     string      // api/v1 path with {Field}/{ID}/{Unique} placeholders
	Query    [][2]string // literal query parameters, sorted by name
	Status   int         // required status
	Contains string      // the body must contain this ("" = any)
	RowCount bool        // stdout lines == len(array body)
}

var placeholderRe = regexp.MustCompile(`\{[A-Za-z]+\}`)

func runPolishCase(t *testing.T, binary string, c polishCase) {
	t.Helper()
	f := fxShared(t)
	if c.Mutating {
		f = fxClone(t, c.Needs)
	}
	unique := uniqueRepoName("fx-u") // one token per case: every {Unique} in it resolves alike
	group, name, _ := strings.Cut(c.Name, "/")
	name, _, _ = strings.Cut(name, ":") // a scenario suffix names the test, not the command
	args := []string{group, name}
	for _, a := range c.Args {
		args = append(args, f.expand(t, a, -1, unique))
	}
	for _, fl := range c.Flags {
		args = append(args, fl[0], f.expand(t, fl[1], -1, unique))
	}
	if c.RepoScoped {
		args = append(args, "-r", f.Owner+"/"+f.Repo)
	}
	if c.Fail != "" {
		out, errOut, err := runFjFull(t, binary, args...)
		if err == nil {
			t.Fatalf("fj %s: expected a non-zero exit, got success\n%s", strings.Join(args, " "), out)
		}
		contains(t, errOut, f.expand(t, c.Fail, -1, unique))
		return
	}
	out, err := runFj(t, binary, args...)
	if err != nil {
		t.Fatalf("fj %s: %v\nstdout:\n%s", strings.Join(args[2:], " "), err, out)
	}
	id := int64(-1)
	if c.usesID() {
		id = extractID(t, out)
	}
	for _, e := range c.Expect {
		contains(t, out, f.expand(t, e, id, unique))
	}
	if a := c.After; a != nil {
		path := f.expand(t, a.Path, id, unique)
		query := url.Values{}
		for _, kv := range a.Query {
			query.Set(f.expand(t, kv[0], id, unique), f.expand(t, kv[1], id, unique))
		}
		shown := path
		if len(query) > 0 {
			shown += "?" + query.Encode()
		}
		status, body := rawGet(t, path, query)
		if status != a.Status {
			t.Fatalf("fj %s: after GET /api/v1%s: status %d, want %d\n%s", c.Name, shown, status, a.Status, body)
		}
		if a.Contains != "" {
			want := f.expand(t, a.Contains, id, unique)
			if !strings.Contains(body, want) {
				t.Fatalf("fj %s: after GET /api/v1%s: body lacks %q\n%s", c.Name, shown, want, body)
			}
		}
		if a.RowCount {
			var entries []json.RawMessage
			if err := json.Unmarshal([]byte(body), &entries); err != nil {
				t.Fatalf("fj %s: after GET /api/v1%s: rowCount needs an array body, got %v\n%s", c.Name, shown, err, body)
			}
			rows := len(strings.Split(strings.TrimRight(out, "\n"), "\n"))
			if rows != len(entries) {
				t.Errorf("fj %s printed %d rows, the API's page holds %d:\n%s", c.Name, rows, len(entries), out)
			}
		}
	}
}

// usesID reports whether any placeholder reads the command's own #ID.
func (c polishCase) usesID() bool {
	for _, e := range c.Expect {
		if strings.Contains(e, "{ID}") {
			return true
		}
	}
	if c.After == nil {
		return false
	}
	a := c.After
	if strings.Contains(a.Path, "{ID}") || strings.Contains(a.Contains, "{ID}") {
		return true
	}
	for _, kv := range a.Query {
		if strings.Contains(kv[0], "{ID}") || strings.Contains(kv[1], "{ID}") {
			return true
		}
	}
	return false
}

// expand resolves {Field} placeholders from the fixture set, {ID} from the
// command's output and {Unique} from the case's own token.
func (f *fixtureSet) expand(t *testing.T, s string, id int64, unique string) string {
	t.Helper()
	return placeholderRe.ReplaceAllStringFunc(s, func(m string) string {
		switch m {
		case "{ID}":
			if id < 0 {
				t.Fatalf("{ID} used but the command printed no #ID in %q", s)
			}
			return strconv.FormatInt(id, 10)
		case "{Unique}":
			return unique
		}
		return f.value(t, m[1:len(m)-1])
	})
}

// rawGet performs an authenticated GET against /api/v1 and returns the
// status and body — the post-condition's independent view of the state.
func rawGet(t *testing.T, path string, query url.Values) (int, string) {
	t.Helper()
	u := apiBase(t).JoinPath(path)
	u.RawQuery = query.Encode()
	req, err := http.NewRequest("GET", u.String(), nil)
	if err != nil {
		t.Fatalf("rawGet %s: %v", path, err)
	}
	req.Header.Set("Authorization", "token "+testToken())
	resp, err := probeClient.Do(req)
	if err != nil {
		t.Fatalf("rawGet %s: %v", path, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}
