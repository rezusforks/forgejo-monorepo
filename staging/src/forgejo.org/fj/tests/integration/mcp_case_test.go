package integration

// The MCP harness: executes the generated mcpCases table (zz_generated_
// mcp_test.go) through the in-memory transport against a live Forgejo. One
// fixture namespace is owned by this suite — the CLI suite mutates its
// shared graph and this table runs after it — seeded once with the union of
// the cases' needs, so mutating methods stay inside the suite's own
// entities. Assertions mirror the CLI harness: refusal tokens instead of
// exit codes, JSON-token containment instead of rendered lines, the same
// raw-API post-conditions.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"

	"forgejo.org/fj/internal/client"
	mcp "forgejo.org/fj/pkg/mcp"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// mcpAfter is a raw-GET post-condition — the same shape as the CLI table's.
type mcpAfter struct {
	Path     string      // api/v1 path with {Field}/{ID}/{Unique} placeholders
	Query    [][2]string // literal query parameters, sorted by name
	Status   int         // required status (0 = 200)
	Contains string      // the body must contain this ("" = any)
	RowCount bool        // the tool's array response must number the entries
}

// mcpCase is one planned MCP call.
type mcpCase struct {
	Name      string            // "<group>/<command>[:<scenario>]"
	Args      map[string]string // property → value with {Field}/{Unique} placeholders
	Needs     fxNeeds           // what the suite's namespace must seed
	Mutating  bool
	EmptyKind string // "" | "array" | "entries:<Field>" — how emptiness asserts
	ArrayRet  bool
	Expect    []string // resolved {Field}/{Unique} tokens must appear in the JSON
	After     *mcpAfter
	FailToken string // a refusal must be an IsError result naming this argument
}

var (
	mcpFxOnce sync.Once
	mcpFxSet  *fixtureSet
	mcpFxErr  string

	mcpSessOnce sync.Once
	mcpSess     *mcpsdk.ClientSession
	mcpSessErr  string
)

// The extra seam, MCP edition: per-case field redirections the descriptor
// cannot state in a single-namespace lifecycle. Written by mcpGraph once
// the suite's own branch exists; read by expand.
var (
	mcpBranchNoPR string
	mcpOverrides  map[string]map[string]string
)

// mcpGraph seeds the suite's namespace once: every need any case names.
func mcpGraph(t *testing.T) *fixtureSet {
	t.Helper()
	mcpFxOnce.Do(func() {
		defer func() {
			if r := recover(); r != nil {
				mcpFxErr = "mcp fixture graph: " + fmt.Sprint(r)
			}
		}()
		var want fxNeeds
		for _, c := range mcpCases {
			want |= c.Needs
		}
		s := newFixtureSet(t)
		s.ensure(t, want)
		// the suite grows its own PR-less head branch: the union namespace's
		// {PRBranch} is occupied by the seeded PR the review group reads, and
		// pr/create must open a pull request of its own
		mcpBranchNoPR = uniqueRepoName("pr-mcp")
		createFileOnBranch(t, s.Repo, "mcp-pr-seed.md", "main", mcpBranchNoPR, "mcp seed")
		mcpOverrides = map[string]map[string]string{
			"pr/create": {"PRBranch": mcpBranchNoPR},
		}
		mcpFxSet = s
	})
	if mcpFxErr != "" {
		t.Fatalf("%s", mcpFxErr)
	}
	return mcpFxSet
}

// mcpClient connects the in-memory client↔server pair once per process.
func mcpClient(t *testing.T) *mcpsdk.ClientSession {
	t.Helper()
	mcpSessOnce.Do(func() {
		defer func() {
			if r := recover(); r != nil {
				mcpSessErr = "mcp session: " + fmt.Sprint(r)
			}
		}()
		cli, err := client.FromTokenURL(testURL(), testToken())
		if err != nil {
			mcpSessErr = err.Error()
			return
		}
		srv := mcp.NewServer(&mcp.Handlers{Client: cli}, "test")
		ct, st := mcpsdk.NewInMemoryTransports()
		if _, err := srv.Connect(context.Background(), st, nil); err != nil {
			mcpSessErr = "server connect: " + err.Error()
			return
		}
		cs, err := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "fj-mcp-test", Version: "0"}, nil).
			Connect(context.Background(), ct, nil)
		if err != nil {
			mcpSessErr = "client connect: " + err.Error()
			return
		}
		mcpSess = cs
	})
	if mcpSessErr != "" {
		t.Fatalf("%s", mcpSessErr)
	}
	return mcpSess
}

// mcpTokenRe matches a {Field}/{Unique}/{ID} placeholder.
var mcpTokenRe = regexp.MustCompile(`\{[A-Za-z]+\}`)

// mcpSplitName splits "<group>/<command>[:<scenario>]".
func mcpSplitName(t *testing.T, name string) (string, string) {
	t.Helper()
	base := strings.SplitN(name, ":", 2)[0]
	parts := strings.SplitN(base, "/", 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		t.Fatalf("case name %q is not <group>/<command>", name)
	}
	return parts[0], parts[1]
}

// mcpResultText joins the result's text content.
func mcpResultText(t *testing.T, res *mcpsdk.CallToolResult) string {
	t.Helper()
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcpsdk.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String()
}

// mcpResponseID resolves {ID} from a mutating call's JSON response: the
// entity's number first (issues and PRs are addressed by index), else its
// id (milestones, comments, reviews).
func mcpResponseID(t *testing.T, text string) string {
	t.Helper()
	var obj map[string]any
	if err := json.Unmarshal([]byte(text), &obj); err != nil {
		t.Fatalf("post-condition needs {ID} but the response is not an object: %.200s", text)
	}
	for _, key := range []string{"number", "id"} {
		if v, ok := obj[key].(float64); ok {
			return strconv.FormatInt(int64(v), 10)
		}
	}
	t.Fatalf("post-condition needs {ID} but the response carries neither number nor id: %.200s", text)
	return ""
}

// mcpNumeric reports whether a resolved token is a number — asserting its
// presence in JSON proves nothing.
func mcpNumeric(s string) bool {
	_, err := strconv.ParseFloat(s, 64)
	return err == nil
}

// mcpCommaSplit splits a CLI-form comma-separated list value.
func mcpCommaSplit(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// runMCPCase executes one generated case end to end.
func runMCPCase(t *testing.T, c mcpCase) {
	f := mcpGraph(t)
	sess := mcpClient(t)
	uniq := uniqueRepoName("mcpfx")
	group, cmd := mcpSplitName(t, c.Name)
	tool, props, repoScope, ok := mcp.MethodProps(group, cmd)
	if !ok {
		t.Fatalf("case %s: the generated surface carries no %s.%s — parity is broken", c.Name, group, cmd)
	}

	expand := func(s, id string) string {
		return mcpTokenRe.ReplaceAllStringFunc(s, func(tok string) string {
			field := tok[1 : len(tok)-1]
			if o := mcpOverrides[c.Name]; o != nil {
				if v, ok := o[field]; ok {
					return v
				}
			}
			switch field {
			case "Unique":
				return uniq
			case "ID":
				return id
			default:
				return f.value(t, field)
			}
		})
	}

	// kind-converted arguments, the tool, owner/repo
	kinds := map[string]string{}
	for _, p := range props {
		kinds[p.Name] = p.Kind
	}
	if repoScope {
		kinds["owner"], kinds["repo"] = "string", "string"
	}
	args := map[string]any{}
	for name, raw := range c.Args {
		kind, known := kinds[name]
		if !known {
			t.Fatalf("case %s: argument %q is not a property of %s.%s", c.Name, name, group, cmd)
		}
		val := expand(raw, "")
		switch kind {
		case "int64", "int":
			n, err := strconv.ParseInt(val, 10, 64)
			if err != nil {
				t.Fatalf("case %s: argument %s=%q is not a number", c.Name, name, val)
			}
			args[name] = n
		case "bool":
			b, err := strconv.ParseBool(val)
			if err != nil {
				t.Fatalf("case %s: argument %s=%q is not a bool", c.Name, name, val)
			}
			args[name] = b
		case "strslice":
			args[name] = mcpCommaSplit(val)
		default:
			args[name] = val
		}
	}
	if repoScope {
		args["owner"] = f.Owner
		args["repo"] = f.Repo
	}
	args["method"] = cmd // the consolidated tool's operation selector
	if c.FailToken == "" {
		// a non-fail case must satisfy the surface's requiredness — the
		// server would refuse, and a refusal here is a table bug
		for _, p := range props {
			if p.Required {
				if _, present := args[p.Name]; !present {
					t.Fatalf("case %s: missing required property %q — the call would refuse before the API", c.Name, p.Name)
				}
			}
		}
	}

	// the extra seam, lifecycle half: settle-waits the single namespace
	// needs that the CLI's per-case clones get from fresh seeding
	switch c.Name {
	case "pr/merge":
		// a sibling create's push can flip the seeded PR's check back to
		// Checking; wait for it to settle like the fixture seeder does
		f.waitForMergeable(t, f.repoPath(t), f.PullIndex)
	}

	res, err := sess.CallTool(context.Background(), &mcpsdk.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		t.Fatalf("call %s: %v", tool, err)
	}
	text := mcpResultText(t, res)

	if c.FailToken != "" {
		if !res.IsError {
			t.Fatalf("expected a refusal naming %q, got success: %.200s", c.FailToken, text)
		}
		if !strings.Contains(text, "\""+c.FailToken+"\"") {
			t.Fatalf("refusal %.200s does not name the argument %q", text, c.FailToken)
		}
		return
	}
	if res.IsError {
		t.Fatalf("unexpected refusal: %s", text)
	}
	if !json.Valid([]byte(text)) {
		t.Fatalf("response is not JSON: %.200s", text)
	}

	// emptiness: a bare array, or a named entries field of an object
	switch {
	case c.EmptyKind == "array":
		if text != "[]" {
			t.Fatalf("expected an empty array, got: %.200s", text)
		}
	case strings.HasPrefix(c.EmptyKind, "entries:"):
		var obj map[string]json.RawMessage
		if err := json.Unmarshal([]byte(text), &obj); err != nil {
			t.Fatalf("entries emptiness needs an object response: %.200s", text)
		}
		raw, ok := obj[strings.TrimPrefix(c.EmptyKind, "entries:")]
		// the server omits an empty array field (omitempty) — absent IS empty
		if ok {
			var arr []json.RawMessage
			if err := json.Unmarshal(raw, &arr); err != nil {
				t.Fatalf("entries field is not an array: %.200s", text)
			}
			if len(arr) != 0 {
				t.Fatalf("expected an empty %s, got %d entries", c.EmptyKind, len(arr))
			}
		}
	}

	// resolved tokens must appear in the JSON — the MCP analog of the CLI's
	// stdout-contains assertions
	for _, e := range c.Expect {
		for _, tok := range mcpTokenRe.FindAllString(e, -1) {
			field := tok[1 : len(tok)-1]
			if field == "ID" {
				continue
			}
			val := uniq
			if field != "Unique" {
				val = f.value(t, field)
			}
			if mcpNumeric(val) || len(val) < 3 {
				continue
			}
			if !strings.Contains(text, val) {
				t.Fatalf("response does not contain seeded %s=%q: %.200s", field, val, text)
			}
		}
	}

	// the post-condition, {ID} resolved from this call's response
	if c.After != nil {
		id := ""
		if strings.Contains(c.After.Path, "{ID}") ||
			strings.Contains(c.After.Contains, "{ID}") {
			id = mcpResponseID(t, text)
		}
		path := expand(c.After.Path, id)
		query := url.Values{}
		for _, kv := range c.After.Query {
			query.Set(kv[0], expand(kv[1], id))
		}
		status, body := rawGet(t, path, query)
		want := c.After.Status
		if want == 0 {
			want = 200
		}
		if status != want {
			t.Fatalf("after %s: status %d, want %d: %.200s", path, status, want, body)
		}
		if want := expand(c.After.Contains, id); want != "" && !strings.Contains(body, want) {
			t.Fatalf("after %s: body does not contain %q: %.200s", path, want, body)
		}
		if c.After.RowCount {
			if !c.ArrayRet {
				t.Fatalf("after %s: rowCount needs the tool call to answer an array", path)
			}
			var got, wantArr []json.RawMessage
			_ = json.Unmarshal([]byte(body), &got)
			_ = json.Unmarshal([]byte(text), &wantArr)
			if len(wantArr) != len(got) {
				t.Fatalf("after %s: the call answered %d entries, the GET answers %d", path, len(wantArr), len(got))
			}
		}
	}
}
