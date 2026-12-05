package main

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"
)

// loadPolishDescriptorForTest reads gen/polish.json as the generator does.
func loadPolishDescriptorForTest(t *testing.T) PolishDescriptor {
	t.Helper()
	raw, err := os.ReadFile("polish.json")
	if err != nil {
		t.Fatalf("read polish.json: %v", err)
	}
	var pd PolishDescriptor
	if err := json.Unmarshal(raw, &pd); err != nil {
		t.Fatalf("parse polish.json: %v", err)
	}
	return pd
}

// with returns a deep copy of pd where the named command ("<group>/<name>")
// is edited by f — probes are the real descriptor with one mistake.
func (pd PolishDescriptor) with(t *testing.T, cmd string, f func(*PolishCommand)) PolishDescriptor {
	t.Helper()
	raw, _ := json.Marshal(pd)
	var copy PolishDescriptor
	if err := json.Unmarshal(raw, &copy); err != nil {
		t.Fatal(err)
	}
	group, name, _ := strings.Cut(cmd, "/")
	for _, g := range copy.Groups {
		if g.Name != group {
			continue
		}
		for i := range g.Commands {
			if g.Commands[i].Name == name {
				f(&g.Commands[i])
				return copy
			}
		}
	}
	t.Fatalf("no polished command %s", cmd)
	return copy
}

var polishCaseRe = regexp.MustCompile(`\{Name: "([^"]+)", OpID: "(\w+)"`)

// TestGeneratedTestsCoverPolishedCommands: every descriptor-driven polished
// command is proven by exactly one generated test (or explicitly skipped
// with a reason), the rendered artifact matches the plan in both
// directions, and rendering is deterministic.
func TestGeneratedTestsCoverPolishedCommands(t *testing.T) {
	spec := loadSpec(t)
	pd := loadPolishDescriptorForTest(t)
	ops := specOperations(spec)
	cases := planPolishTests(spec, pd)

	// 1. plan ↔ descriptor
	proven := map[string]string{} // command → operation it is proven against
	for _, c := range cases {
		if _, ok := ops[c.OpID]; !ok {
			t.Errorf("case %s targets %q, which is not an operation", c.Name, c.OpID)
		}
		cmd, _, _ := strings.Cut(c.Name, ":")
		if prev, ok := proven[cmd]; ok && prev != c.OpID {
			t.Errorf("command %s proven against two operations (%s, %s)", cmd, prev, c.OpID)
		}
		proven[cmd] = c.OpID
	}
	declared := map[string]string{}
	for _, g := range pd.Groups {
		for _, c := range g.Commands {
			declared[g.Name+"/"+c.Name] = c.Op
		}
	}
	for cmd, op := range declared {
		against, ok := proven[cmd]
		switch {
		case !ok && pd.TestSkips[cmd] == "":
			t.Errorf("polished command %s has neither a test nor a testSkips reason", cmd)
		case ok && against != op:
			t.Errorf("command %s is bound to %s but proven against %s", cmd, op, against)
		case ok && pd.TestSkips[cmd] != "":
			t.Errorf("command %s is both proven and listed in testSkips — the skip is stale", cmd)
		}
	}
	for cmd := range proven {
		if _, ok := declared[cmd]; !ok {
			t.Errorf("a case proves %s, which is not a polished command", cmd)
		}
	}

	// 2. the rendered artifact agrees with the plan, both directions
	src := genPolishTests(cases)
	rendered := map[string]string{}
	for _, m := range polishCaseRe.FindAllStringSubmatch(src, -1) {
		rendered[m[1]] = m[2]
	}
	planned := map[string]string{}
	for _, c := range cases {
		planned[c.Name] = c.OpID
	}
	if missing := setDiff(planned, rendered); len(missing) > 0 {
		t.Errorf("%d planned cases are not rendered: %s", len(missing), strings.Join(missing, ", "))
	}
	if extra := setDiff(rendered, planned); len(extra) > 0 {
		t.Errorf("%d rendered cases were never planned: %s", len(extra), strings.Join(extra, ", "))
	}
	if !strings.Contains(src, "func TestGenerated_Commands(t *testing.T)") {
		t.Error("the rendered file does not define TestGenerated_Commands")
	}

	// 3. deterministic
	if a, b := genPolishTests(planPolishTests(spec, pd)), genPolishTests(planPolishTests(spec, pd)); a != b {
		t.Error("genPolishTests is not deterministic")
	}
}

// TestPolishPlannerRefuses pins every refusal as a regression: each probe is
// the real descriptor with one mistake introduced, and the planner must
// refuse it with the named reason instead of rendering a test that cannot
// run or that asserts nothing.
func TestPolishPlannerRefuses(t *testing.T) {
	spec := loadSpec(t)
	base := loadPolishDescriptorForTest(t)
	staleSkip := base
	staleSkip.TestSkips = map[string]string{"status/nope": "typo"}
	probes := []struct {
		name, want string
		pd         PolishDescriptor
	}{
		{"no test, no skip", "no test block and no testSkips entry",
			base.with(t, "issue/view", func(c *PolishCommand) { c.Test = nil })},
		{"non-GET post-condition", "a post-condition reads state",
			base.with(t, "milestone/close", func(c *PolishCommand) { c.Test.After.Op = "issueEditMilestone" })},
		{"post-condition on a created entity", "does not carry",
			base.with(t, "milestone/create", func(c *PolishCommand) { c.Test.After.Params = nil })},
		{"flag unknown to the descriptor", "neither a body field nor a param",
			base.with(t, "issue/close", func(c *PolishCommand) { c.Test.Flags = map[string]string{"nope": "x"} })},
		{"placeholder naming no field", "names no fixture field",
			base.with(t, "issue/view", func(c *PolishCommand) { c.Test.Expect = []string{"{NopeTitle}"} })},
		{"{ID} as a positional arg", "cannot use {ID}",
			base.with(t, "status/view", func(c *PolishCommand) { c.Test.Args = map[string]string{"ref": "{ID}"} })},
		{"skip naming no command", "names no polished command", staleSkip},
		{"empty expect", "at least one expect",
			base.with(t, "issue/close", func(c *PolishCommand) { c.Test.Expect = nil })},
	}
	for _, p := range probes {
		msg := refusal(t, func() { planPolishTests(spec, p.pd) })
		if !strings.Contains(msg, p.want) {
			t.Errorf("%s: refusal %q does not say %q", p.name, msg, p.want)
		}
	}
}

// TestFxTextFieldsArePinned: every seeded-text field the expectations may
// read by name is pinned into _fxFields by the integration emitter, so a
// rename fails the build.
func TestFxTextFieldsArePinned(t *testing.T) {
	src := genIntegrationTests(loadSpec(t))
	for _, f := range fxTextFields {
		// the emitter canonicalizes the file, so the key's padding varies
		if !regexp.MustCompile(fmt.Sprintf(`"%s":\s+fixtureSet\{}\.%s,`, f, f)).MatchString(src) {
			t.Errorf("fxTextFields.%s is not pinned into _fxFields", f)
		}
	}
}

// refusal runs f, which must panic with a polishError, and returns its message.
func refusal(t *testing.T, f func()) (msg string) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			e, ok := r.(polishError)
			if !ok {
				panic(r)
			}
			msg = e.msg
		}
	}()
	f()
	t.Fatal("expected the planner to refuse the descriptor")
	return ""
}
