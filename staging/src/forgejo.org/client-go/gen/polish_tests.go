package main

// Polished-command tests: the `test` blocks of gen/polish.json, planned and
// rendered into zz_generated_command_test.go. The plan derives everything
// the descriptor already states — positional args and fixture needs from
// `args` through the same rule table as the API parity cases, flag names from
// `body`/`params`, mutation from the operation's method — so a test block
// states only what is specific to the test: the values it passes, the output
// it requires, and the effect it checks through the raw API afterwards.

import (
	"fmt"
	"go/format"
	"os"
	"regexp"
	"sort"
	"strings"
)

// PolishDescriptor is gen/polish.json.
type PolishDescriptor struct {
	Groups []PolishGroup `json:"groups"`
	// TestSkips names commands ("<group>/<name>") that have no test block,
	// each with the reason — the only gap the coverage test allows.
	TestSkips map[string]string `json:"testSkips,omitempty"`
}

// PolishTest declares what proves one polished command against a live
// instance.
type PolishTest struct {
	// Args overrides a positional arg by param name with a {Field}
	// placeholder or a value containing placeholders (default: the rule
	// table's field for a path param; a query param always needs this).
	Args map[string]string `json:"args,omitempty"`
	// Flags values body/param fields by descriptor name; the flag name comes
	// from the descriptor.
	Flags map[string]string `json:"flags,omitempty"`
	// Expect: stdout must contain each entry. {Field} resolves from the
	// fixture set, {ID} from the first #ID the command prints.
	Expect []string `json:"expect"`
	// After: a raw GET post-condition on the operation `op`.
	After *PolishAfter `json:"after,omitempty"`
	// Fail: the command must exit non-zero with this text on stderr (a
	// required flag missing, a refused combination). No expect/after: the
	// failure is the assertion. Placeholders resolve like expect's.
	Fail string `json:"fail,omitempty"`
}

// PolishAfter is a raw-HTTP post-condition: a GET whose path params resolve
// through the rule table (owner and repo included) unless `params` names them.
type PolishAfter struct {
	Op     string            `json:"op"`
	Params map[string]string `json:"params,omitempty"` // path param → a value with {Field}/{ID}/{Unique} placeholders
	// Query: literal query parameters of the GET (a page size that must match
	// the command's consts for rowCount parity).
	Query map[string]string `json:"query,omitempty"`
	// Status required of the GET (default 200; 404 after a delete).
	Status int `json:"status,omitempty"`
	// Contains: the body must contain this ("" = any).
	Contains string `json:"contains,omitempty"`
	// RowCount: the command's stdout lines must number exactly the entries
	// of the GET's array — the parity proof for a list of page 1 of a global
	// collection, where membership of a just-seeded entity is not guaranteed.
	RowCount bool `json:"rowCount,omitempty"`
}

// PolishScenario is a named additional test block for a command (an empty
// state, a filter binding) — rendered as "<group>/<name>:<scenario>".
type PolishScenario struct {
	Name string `json:"name"`
	PolishTest
}

// polishCase is the plan for one polished-command test; the harness's
// runPolishCase executes it. Field names are validated at planning time and
// again by the compiler: the rendered table references fxNeeds constants.
type polishCase struct {
	Name     string // "<group>/<name>[:<scenario>]" — the test name; before ':' the command path
	OpID     string
	Args     []string    // positional args as {Field}/{Unique} placeholders
	Flags    [][2]string // ("--flag", value), after the positionals
	Needs    string      // fxNeeds expression ("" = none)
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

// fxNamedFields are fixtureSet members that no path param maps to but test
// blocks read by name: seeded text (titles, bodies, descriptions) and seeded
// state a body flag names (a branch to open a PR from, a user's one repo).
// The value is the need their use implies for the fixture graph — a test that
// names the field needs the entity that seeds it. Pinned into _fxFields with
// the rule-table fields, so a rename fails the build and the harness's
// dead-field audit covers them.
var fxNamedFields = map[string]string{
	"CommentBody":       "fxComment",
	"IssueTitle":        "fxIssue",
	"MilestoneTitle":    "fxMilestone",
	"ProjectTitle":      "fxProject",
	"StatusDescription": "fxStatus",
	"PRTitle":           "fxPull",
	"PRBranch":          "fxPRBranch",
	"UserRepo":          "fxUserRepo",
}

func sortedSet(list []string) []string {
	out := append([]string(nil), list...)
	sort.Strings(out)
	return out
}

// polishPlanner holds what every test block of one descriptor is planned
// against: the operations and the fixture fields the rule table knows.
type polishPlanner struct {
	ops    map[string]MD
	fields map[string]bool
	needs  map[string]bool // the needs of the block being planned
}

// planPolishTests returns one case per test block, in descriptor order.
// Fail-loudly: a command without a test block needs a testSkips entry; a
// block that names something the descriptor or the rule table does not know
// breaks generation instead of shipping a test that cannot run.
func planPolishTests(spec *SwaggerSpec, pd PolishDescriptor) []polishCase {
	// {ID} and {Unique} are the harness's: the command's own #ID, and a
	// per-case token no earlier run has used.
	p := &polishPlanner{ops: map[string]MD{}, fields: map[string]bool{"ID": true, "Unique": true}, needs: map[string]bool{}}
	for _, methods := range groupByService(spec) {
		for _, m := range methods {
			p.ops[m.OpID] = m
		}
	}
	for _, r := range fxRules {
		p.fields[r.field] = true
	}
	for f := range fxNamedFields {
		p.fields[f] = true
	}
	skipped := map[string]bool{}
	for name := range pd.TestSkips {
		skipped[name] = true
	}
	var cases []polishCase
	for _, g := range pd.Groups {
		for _, c := range g.Commands {
			cmdName := g.Name + "/" + c.Name
			delete(skipped, cmdName)
			if c.Test == nil {
				if pd.TestSkips[cmdName] == "" {
					polishFatal("%s: no test block and no testSkips entry — every polished command is proven or explicitly skipped", cmdName)
				}
				continue
			}
			cases = append(cases, p.plan(cmdName, *c.Test, c))
			for _, s := range c.Also {
				cases = append(cases, p.plan(cmdName+":"+s.Name, s.PolishTest, c))
			}
		}
	}
	if len(skipped) > 0 {
		names := make([]string, 0, len(skipped))
		for n := range skipped {
			names = append(names, n)
		}
		sort.Strings(names)
		polishFatal("testSkips names no polished command: %s", strings.Join(names, ", "))
	}
	return cases
}

func (p *polishPlanner) plan(name string, pt PolishTest, c PolishCommand) polishCase {
	m, ok := p.ops[c.Op]
	if !ok {
		polishFatal("%s: unknown operationId %q", name, c.Op)
	}
	if len(pt.Expect) == 0 && pt.Fail == "" && (pt.After == nil || !pt.After.RowCount) {
		polishFatal("%s: a test block needs an expect, a fail, or a row-count post-condition", name)
	}
	if pt.Fail != "" && (len(pt.Expect) > 0 || pt.After != nil) {
		polishFatal("%s: a fail block asserts the stderr and nothing else — no expect, no after", name)
	}
	p.needs = map[string]bool{}
	pc := polishCase{Name: name, OpID: c.Op, Mutating: mutating(m.Method), RepoScoped: repoScopedOp(m), Expect: pt.Expect, Fail: pt.Fail}
	// a mutating repo-scoped command runs on a clone: the clone needs the repo
	// to exist whatever the args and the after-check happen to name
	if pc.Mutating && pc.RepoScoped {
		p.needs["fxRepo"] = true
	}

	// positional args, in order: a test.args override first; else the rule
	// table's field for the path param
	for _, a := range c.Args {
		field := ""
		if o, ok := pt.Args[a.Name]; ok {
			// a bare {Field}, or a value with placeholders in it (a query
			// that must match nothing: "fx-no-such-user-{Unique}")
			p.checkPlaceholders(name, o)
			field = o
			if strings.Contains(o, "{ID}") {
				polishFatal("%s: an arg cannot use {ID} — the command has not run yet", name)
			}
		} else {
			field = p.fieldOf(name, m, a.Name)
		}
		pc.Args = append(pc.Args, field)
	}
	for k := range pt.Args {
		if _, ok := argNamed(c.Args, k); !ok {
			polishFatal("%s: test args %q is not an arg of the command", name, k)
		}
	}

	// flags: body/param fields by descriptor name, in a stable order
	flagNames := make([]string, 0, len(pt.Flags))
	for k := range pt.Flags {
		flagNames = append(flagNames, k)
	}
	sort.Strings(flagNames)
	for _, k := range flagNames {
		flag := ""
		if f, ok := c.Body[k]; ok {
			flag = f.Flag
		} else if f, ok := c.Params[k]; ok {
			flag = f.Flag
		} else {
			polishFatal("%s: test flags %q is neither a body field nor a param of the command", name, k)
		}
		pc.Flags = append(pc.Flags, [2]string{"--" + flag, pt.Flags[k]})
	}
	// flag values may name seeded state ({PRBranch}, {Branch}) or the
	// per-case token ({Unique}) — resolved by the harness like expect's
	for k, v := range pt.Flags {
		p.checkPlaceholders(name, v)
		if strings.Contains(v, "{ID}") {
			polishFatal("%s: flag %s cannot use {ID} — the command has not run yet", name, k)
		}
	}
	for _, e := range pt.Expect {
		p.checkPlaceholders(name, e)
	}
	p.checkPlaceholders(name, pt.Fail)
	if a := pt.After; a != nil {
		pc.After = p.planAfter(name, m, a)
	}
	pc.Needs = p.needsExpr()
	return pc
}

func (p *polishPlanner) planAfter(name string, m MD, a *PolishAfter) *polishAfter {
	am, ok := p.ops[a.Op]
	if !ok {
		polishFatal("%s: after.op %q is not an operation", name, a.Op)
	}
	if am.Method != "GET" {
		polishFatal("%s: after.op %s is %s — a post-condition reads state", name, a.Op, am.Method)
	}
	path := am.Path
	for _, param := range am.Params {
		if param.In != "path" {
			continue
		}
		v, given := a.Params[param.Name]
		_, inCommandPath := pathParam(m, param.Name)
		switch {
		case given:
			// a literal naming the entity the command created — a {Unique}
			// token, or a field chosen on purpose; the rule table stays out
			p.checkPlaceholders(name, v)
		case inCommandPath:
			v = p.fieldOf(name+": after "+a.Op, am, param.Name)
		default:
			// the command's own path does not carry this param: the GET reads an
			// entity the command created, and the rule table would silently
			// resolve it to the seeded one — a vacuous assertion.
			polishFatal("%s: after %s reads %q, which the command's path does not carry — name it in after.params (usually {ID})", name, a.Op, param.Name)
		}
		path = strings.ReplaceAll(path, "{"+param.Name+"}", v)
	}
	for k := range a.Params {
		if _, ok := pathParam(am, k); !ok {
			polishFatal("%s: after params %q is not a path param of %s", name, k, a.Op)
		}
	}
	query := make([][2]string, 0, len(a.Query))
	for k, v := range a.Query {
		if _, ok := queryParam(am, k); !ok {
			polishFatal("%s: after query %q is not a query param of %s", name, k, a.Op)
		}
		p.checkPlaceholders(name, v)
		query = append(query, [2]string{k, v})
	}
	sort.Slice(query, func(i, j int) bool { return query[i][0] < query[j][0] })
	if a.RowCount && !returnsArray(am) {
		polishFatal("%s: rowCount needs %s to return an array", name, a.Op)
	}
	p.checkPlaceholders(name, a.Contains)
	status := a.Status
	if status == 0 {
		status = 200
	}
	return &polishAfter{Path: path, Query: query, Status: status, Contains: a.Contains, RowCount: a.RowCount}
}

// fieldOf resolves a path param of `m` to its rule-table field as a
// placeholder, recording the need the seed must satisfy.
func (p *polishPlanner) fieldOf(where string, m MD, name string) string {
	if _, ok := pathParam(m, name); !ok {
		if _, ok := queryParam(m, name); ok {
			polishFatal("%s: query arg %q derives from no rule — set test.args for it", where, name)
		}
		polishFatal("%s: %q is not a path param of %s", where, name, m.OpID)
	}
	r, ok := fxRuleFor(m.Path, name)
	if !ok || r.field == "" {
		polishFatal("%s: path param %q has no fixture rule — add one to fxRules or a testSkips entry", where, name)
	}
	if r.need != "" {
		p.needs[r.need] = true
	}
	return p.placeholder(where, "{"+r.field+"}")
}

// placeholder validates a {Field} token and records the need a named field
// implies — a test that names seeded state in a flag or an expectation needs
// the entity that seeds it. A path param's need is its rule's (fieldOf), never
// the field name's: `Repo` is fxRepo in one rule and fxStarring in another.
func (p *polishPlanner) placeholder(where, s string) string {
	if !strings.HasPrefix(s, "{") || !strings.HasSuffix(s, "}") || placeholderRe.FindString(s) != s {
		polishFatal("%s: %q is not a {Field} placeholder", where, s)
	}
	field := s[1 : len(s)-1]
	if !p.fields[field] {
		polishFatal("%s: placeholder %q names no fixture field the rule table knows", where, s)
	}
	if n := fxNamedFields[field]; n != "" {
		p.needs[n] = true
	}
	return s
}

func (p *polishPlanner) checkPlaceholders(where, s string) {
	for _, m := range placeholderRe.FindAllString(s, -1) {
		p.placeholder(where, m)
	}
}

func (p *polishPlanner) needsExpr() string {
	names := make([]string, 0, len(p.needs))
	for n := range p.needs {
		names = append(names, n)
	}
	sort.Strings(names)
	return strings.Join(names, "|")
}

func pathParam(m MD, name string) (Param, bool) {
	for _, param := range m.Params {
		if param.In == "path" && param.Name == name {
			return param, true
		}
	}
	return Param{}, false
}

func queryParam(m MD, name string) (Param, bool) {
	for _, param := range m.Params {
		if param.In == "query" && param.Name == name {
			return param, true
		}
	}
	return Param{}, false
}

// returnsArray reports whether the operation returns an array (MD.RetTy is
// the resolved Go type) — what rowCount parity can be asserted against.
func returnsArray(m MD) bool {
	return strings.HasPrefix(m.RetTy, "[]")
}

func argNamed(args []PolishArg, name string) (PolishArg, bool) {
	for _, a := range args {
		if a.Name == name {
			return a, true
		}
	}
	return PolishArg{}, false
}

// genPolishTests renders the data table and the test loop; the harness owns
// the types and the runner.
func genPolishTests(cases []polishCase) string {
	var b strings.Builder
	b.WriteString("// Code generated by api/gen from gen/polish.json; DO NOT EDIT.\n\n")
	b.WriteString("package integration\n\n")
	b.WriteString("import \"testing\"\n\n")
	b.WriteString("// polishCases: one entry per `test` block, in descriptor order.\n")
	b.WriteString("var polishCases = []polishCase{\n")
	for _, c := range cases {
		needs := c.Needs
		if needs == "" {
			needs = "0"
		}
		fmt.Fprintf(&b, "\t{Name: %q, OpID: %q, Args: %s, Flags: %s, Needs: %s, Mutating: %t, RepoScoped: %t, Expect: %s, After: %s, Fail: %q},\n",
			c.Name, c.OpID, goStringSlice(c.Args), goPairs(c.Flags), needs, c.Mutating, c.RepoScoped, goStringSlice(c.Expect), goAfter(c.After), c.Fail)
	}
	b.WriteString("}\n\n")
	b.WriteString("// TestGenerated_Commands proves every descriptor-driven polished command\n")
	b.WriteString("// (gen/polish.json) against a live instance: its rendered output and, when\n")
	b.WriteString("// declared, its effect through the raw API.\n")
	b.WriteString("func TestGenerated_Commands(t *testing.T) {\n")
	b.WriteString("\tskipIfNoInstance(t)\n")
	b.WriteString("\tbinary := buildFjBinary(t)\n")
	b.WriteString("\tfor _, c := range polishCases {\n")
	b.WriteString("\t\tt.Run(c.Name, func(t *testing.T) { runPolishCase(t, binary, c) })\n")
	b.WriteString("\t}\n")
	b.WriteString("}\n")
	// Canonical formatting: gofmt-clean by construction, like the integration
	// tests file — the committed file never depends on who ran the generator.
	src, err := format.Source([]byte(b.String()))
	if err != nil {
		fmt.Fprintf(os.Stderr, "gen: generated command tests do not parse: %v\n", err)
		os.Exit(1)
	}
	return string(src)
}

func goStringSlice(s []string) string {
	if len(s) == 0 {
		return "nil"
	}
	parts := make([]string, len(s))
	for i, v := range s {
		parts[i] = fmt.Sprintf("%q", v)
	}
	return "[]string{" + strings.Join(parts, ", ") + "}"
}

func goPairs(p [][2]string) string {
	if len(p) == 0 {
		return "nil"
	}
	parts := make([]string, len(p))
	for i, kv := range p {
		parts[i] = fmt.Sprintf("{\"%s\", %q}", kv[0], kv[1])
	}
	return "[][2]string{" + strings.Join(parts, ", ") + "}"
}

func goAfter(a *polishAfter) string {
	if a == nil {
		return "nil"
	}
	return fmt.Sprintf("&polishAfter{Path: %q, Query: %s, Status: %d, Contains: %q, RowCount: %t}", a.Path, goPairs(a.Query), a.Status, a.Contains, a.RowCount)
}

// fxNamedFieldNames lists fxNamedFields in stable order for the pin.
func fxNamedFieldNames() []string {
	names := make([]string, 0, len(fxNamedFields))
	for n := range fxNamedFields {
		names = append(names, n)
	}
	return sortedSet(names)
}
