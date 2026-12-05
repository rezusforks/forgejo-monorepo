package integration

// runPolishCase executes one generated polished-command test
// (zz_generated_command_test.go): `fj <group> <name> <args> [flags] -r
// owner/repo` against the fixture graph — a fresh clone for a mutating
// command, the shared graph for a read — asserting the declared output and
// then the declared post-condition through the raw API.

import (
	"io"
	"net/http"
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
	Args     []string    // positional args as fixtureSet field names
	Flags    [][2]string // ("--flag", value), after the positionals
	Needs    fxNeeds     // what a mutating command's clone must seed
	Mutating bool        // runs on a fresh fixture clone
	Expect   []string    // stdout must contain each ({Field}/{ID} placeholders)
	After    *polishAfter
}

type polishAfter struct {
	Path     string // api/v1 path with {Field}/{ID} placeholders
	Status   int    // required status
	Contains string // the body must contain this ("" = any)
}

var placeholderRe = regexp.MustCompile(`\{[A-Za-z]+\}`)

func runPolishCase(t *testing.T, binary string, c polishCase) {
	t.Helper()
	f := fxShared(t)
	if c.Mutating {
		f = fxClone(t, c.Needs)
	}
	group, name, _ := strings.Cut(c.Name, "/")
	name, _, _ = strings.Cut(name, ":") // a scenario suffix names the test, not the command
	args := []string{group, name}
	for _, a := range c.Args {
		args = append(args, f.value(t, a))
	}
	for _, fl := range c.Flags {
		args = append(args, fl[0], fl[1])
	}
	args = append(args, "-r", f.Owner+"/"+f.Repo)
	out, err := runFj(t, binary, args...)
	if err != nil {
		t.Fatalf("fj %s: %v\nstdout:\n%s", strings.Join(args[2:], " "), err, out)
	}
	id := int64(-1)
	if c.usesID() {
		id = extractID(t, out)
	}
	for _, e := range c.Expect {
		contains(t, out, f.expand(t, e, id))
	}
	if a := c.After; a != nil {
		path := f.expand(t, a.Path, id)
		status, body := rawGet(t, path)
		if status != a.Status {
			t.Fatalf("fj %s: after GET /api/v1%s: status %d, want %d\n%s", c.Name, path, status, a.Status, body)
		}
		if a.Contains != "" {
			want := f.expand(t, a.Contains, id)
			if !strings.Contains(body, want) {
				t.Fatalf("fj %s: after GET /api/v1%s: body lacks %q\n%s", c.Name, path, want, body)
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
	return c.After != nil && (strings.Contains(c.After.Path, "{ID}") || strings.Contains(c.After.Contains, "{ID}"))
}

// expand resolves {Field} placeholders from the fixture set and {ID} from the
// command's output.
func (f *fixtureSet) expand(t *testing.T, s string, id int64) string {
	t.Helper()
	return placeholderRe.ReplaceAllStringFunc(s, func(m string) string {
		if m == "{ID}" {
			if id < 0 {
				t.Fatalf("{ID} used but the command printed no #ID in %q", s)
			}
			return strconv.FormatInt(id, 10)
		}
		return f.value(t, m[1:len(m)-1])
	})
}

// rawGet performs an authenticated GET against /api/v1 and returns the
// status and body — the post-condition's independent view of the state.
func rawGet(t *testing.T, path string) (int, string) {
	t.Helper()
	req, err := http.NewRequest("GET", apiBase(t).JoinPath(path).String(), nil)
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
