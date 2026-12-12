package main

// The coverage gate for the generated layer. gen/ derives the `fj api`
// command tree and its integration tests from the same swagger spec, so
// "every command has exactly one test, every test targets a command" should
// hold by construction — this pins it. The two artifacts are RENDERED
// in-process (never read from disk, so a stale committed file cannot pass)
// and compared as sets:
//
//   - every operationId in the spec has exactly one command and one test,
//     and every command/test names an operation the spec still has;
//   - no two operations collapse onto the same (service, command) — a
//         collision would make one of them unreachable;
//   - the declared exception tables (expected statuses, reach-only ops)
//         name real operations, so they cannot go stale after an upstream
//     sync removes or renames one;
//   - rendering is deterministic, so the committed outputs the CI drift
//     check compares against are stable.
//
// This is the test that makes a merged upstream endpoint without a test, or
// a generator change that silently drops cases, fail before merge.

import (
	"encoding/json"
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"
)

func loadSpec(t *testing.T) *SwaggerSpec {
	t.Helper()
	raw, err := os.ReadFile("../spec/swagger.json")
	if err != nil {
		t.Fatalf("read spec: %v", err)
	}
	var spec SwaggerSpec
	if err := json.Unmarshal(raw, &spec); err != nil {
		t.Fatalf("parse spec: %v", err)
	}
	if spec.Defs == nil {
		spec.Defs = map[string]Schema{}
	}
	// The same normalization main() applies: a test that renders a layer must load the
	// spec the way the generator does, or it fails for a reason unrelated to what
	// it asserts.
	hoistInlineObjects(&spec)
	dereferenceAliasDefs(&spec)
	return &spec
}

// specOperations lists every operationId with its service.
func specOperations(spec *SwaggerSpec) map[string]string {
	ops := map[string]string{}
	for svc, methods := range groupByService(spec) {
		for _, m := range methods {
			ops[m.OpID] = svc
		}
	}
	return ops
}

var (
	svcRe  = regexp.MustCompile(`\{ // service: (\w+)`)
	cmdRe  = regexp.MustCompile(`mc := &cobra.Command\{Use: "([^"]+)"`)
	caseRe = regexp.MustCompile(`OpID: "(\w+)", Method: "\w+", Path: "[^"]*", Cmd: \[\]string\{"(\w+)", "([\w-]+)"`)
)

// renderedCommands extracts (service, command) pairs from the rendered CLI
// command tree, the way cobra will register them.
func renderedCommands(src string) map[string]string {
	out := map[string]string{}
	svc := ""
	for _, line := range strings.Split(src, "\n") {
		if m := svcRe.FindStringSubmatch(line); m != nil {
			svc = m[1]
			continue
		}
		if m := cmdRe.FindStringSubmatch(line); m != nil {
			out[svc+"/"+m[1]] = svc + "/" + m[1]
		}
	}
	return out
}

// renderedCases extracts opId → (service/command) from the rendered tests.
func renderedCases(src string) map[string]string {
	out := map[string]string{}
	for _, m := range caseRe.FindAllStringSubmatch(src, -1) {
		out[m[1]] = m[2] + "/" + m[3]
	}
	return out
}

func setDiff(have, want map[string]string) []string {
	var missing []string
	for k := range want {
		if _, ok := have[k]; !ok {
			missing = append(missing, k)
		}
	}
	sort.Strings(missing)
	return missing
}

func TestGeneratedTestsCoverAPICommands(t *testing.T) {
	spec := loadSpec(t)
	ops := specOperations(spec)
	if len(ops) == 0 {
		t.Fatal("spec has no operations")
	}

	// 1. plan ↔ spec: every operation planned exactly once, nothing invented
	var cases []apiCase = planIntegrationTests(spec)
	seen := map[string]bool{}
	for _, c := range cases {
		if seen[c.OpID] {
			t.Errorf("operation %s planned twice", c.OpID)
		}
		seen[c.OpID] = true
		svc, ok := ops[c.OpID]
		if !ok {
			t.Errorf("planned case %s is not an operation of the spec", c.OpID)
			continue
		}
		if svc != c.Svc {
			t.Errorf("%s planned under service %q, the spec classifies it %q", c.OpID, c.Svc, svc)
		}
	}
	for opID := range ops {
		if !seen[opID] {
			t.Errorf("operation %s has no generated test — the plan dropped it", opID)
		}
	}

	// 2. the two rendered artifacts agree, both directions
	cmds := renderedCommands(genCLICommands(spec))
	tests := renderedCases(genIntegrationTests(spec))
	if n := len(cmds); n != len(ops) {
		t.Errorf("rendered %d commands for %d operations", n, len(ops))
	}
	if n := len(tests); n != len(ops) {
		t.Errorf("rendered %d test cases for %d operations", n, len(ops))
	}
	testTargets := map[string]string{}
	for opID, target := range tests {
		testTargets[target] = opID
	}
	if missing := setDiff(cmds, testTargets); len(missing) > 0 {
		t.Errorf("%d rendered commands have no generated test: %s", len(missing), strings.Join(missing, ", "))
	}
	if missing := setDiff(testTargets, cmds); len(missing) > 0 {
		t.Errorf("%d generated tests target a command the tree does not register: %s", len(missing), strings.Join(missing, ", "))
	}

	// 3. no (service, command) collision — cmdNameFor strips the service
	//    prefix, which could fold two operations onto one name
	byTarget := map[string]string{}
	for _, c := range cases {
		target := c.Svc + "/" + c.Cmd
		if other, dup := byTarget[target]; dup {
			t.Errorf("%s and %s both render as `fj api %s`", other, c.OpID, target)
		}
		byTarget[target] = c.OpID
	}

	// 4. declared exceptions name real operations
	for opID := range apiExpectStatus {
		if _, ok := ops[opID]; !ok {
			t.Errorf("apiExpectStatus names %s, which the spec no longer has", opID)
		}
	}
	for opID := range apiReachOnly {
		if _, ok := ops[opID]; !ok {
			t.Errorf("apiReachOnly names %s, which the spec no longer has", opID)
		}
	}

	// 5. every synthesized body is valid JSON for a definition the spec has
	for _, c := range cases {
		if c.Body == "" {
			continue
		}
		if !json.Valid([]byte(c.Body)) {
			t.Errorf("%s: synthesized body is not JSON: %s", c.OpID, c.Body)
		}
		if c.BodyType != "" {
			if _, ok := spec.Defs[c.BodyType]; !ok {
				t.Errorf("%s: body type %s is not a spec definition", c.OpID, c.BodyType)
			}
		}
	}

	// 6. deterministic render — the CI drift check diffs committed output
	//    against a fresh render
	if a, b := genIntegrationTests(spec), genIntegrationTests(spec); a != b {
		t.Error("genIntegrationTests is not deterministic")
	}
	if a, b := genCLICommands(spec), genCLICommands(spec); a != b {
		t.Error("genCLICommands is not deterministic")
	}
	t.Logf("%d operations ↔ %d commands ↔ %d tests (%d with bodies)", len(ops), len(cmds), len(tests), countBodies(cases))
}

func countBodies(cases []apiCase) int {
	n := 0
	for _, c := range cases {
		if c.Body != "" {
			n++
		}
	}
	return n
}

// TestRuleTableResolvesEveryFieldItNames guards the one seam the compiler
// cannot: a rule whose fixture field is never referenced by any case would
// escape the generated file's compile-time field check.
func TestRuleTableResolvesEveryFieldItNames(t *testing.T) {
	spec := loadSpec(t)
	used := map[string]bool{}
	for _, c := range planIntegrationTests(spec) {
		for _, a := range c.PathArgs {
			if a[2] != "" {
				used[a[2]] = true
			}
		}
	}
	for _, r := range fxRules {
		if r.field != "" && !used[r.field] {
			t.Errorf("rule {%q, %q} names fixture field %s that no planned case resolves — the path it describes left the spec, or the rule key is wrong", r.parent, r.param, r.field)
		}
	}
}

// TestPathParent pins the rule-key derivation the fixture table is keyed on.
func TestPathParent(t *testing.T) {
	for _, tc := range []struct{ path, param, want string }{
		{"/repos/{owner}/{repo}/issues/{index}", "index", "issues"},
		{"/repos/{owner}/{repo}", "repo", "{}"}, // the segment before {repo} is {owner}
		{"/repos/{owner}/{repo}/issues/{index}/times/{id}", "id", "times"},
		{"/repos/{owner}/{repo}/git/commits/{sha}.{diffType}", "sha", "commits"},
		{"/repos/{owner}/{repo}/git/commits/{sha}.{diffType}", "diffType", "commits"},
		{"/repos/{owner}/{repo}/pulls/{base}/{head}", "head", "{}"},
	} {
		if got := pathParent(tc.path, tc.param); got != tc.want {
			t.Errorf("pathParent(%q, %q) = %q, want %q", tc.path, tc.param, got, tc.want)
		}
	}
}
