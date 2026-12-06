package main

// The required-flag rule for descriptor-driven commands (#178).
//
// A `required` body field must arrive as BOTH halves of one mechanism in the
// rendered command: cobra's required-flagging (which the CLI's error surface
// reads for the listing, --help and the one-line usage on a mistake) and the
// empty-value check (which cobra does not perform, and which cannot be expressed
// as a default). Before this, the polished surface emitted only the empty-value
// check as an inline sentence: enforcement existed but nothing could see it, so
// `fj pr create --help` listed no Required Flags and its refusal printed no
// usage, while `fj api …` showed both.
//
// These render the polished layer in-process, so a committed generated file can
// never make them pass.

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
)

var (
	// The polished generator emits `_ = cmd.MarkFlagRequired("x")`, the raw api
	// generator `_ = mc.MarkFlagRequired("x")` — one pattern, both receivers.
	markRequiredRe = regexp.MustCompile(`_ = \w+\.MarkFlagRequired\("([-\w]+)"\)`)
	requiredTextRe = regexp.MustCompile(`requiredText\(cmd, "([-\w]+)", [[:lower:]]+\)`)
)

// TestRequiredFieldsRenderBothHalves: for every `required` body field in the
// descriptor, the rendered command marks the flag required AND checks the empty
// value. One without the other is half a rule: marking alone lets `--title ""`
// through, the text check alone is invisible to the listing and --help.
func TestRequiredFieldsRenderBothHalves(t *testing.T) {
	spec := loadSpec(t)
	pd := loadPolishDescriptorForTest(t)
	src := genPolished(spec, pd.Groups)

	marked := setOf(markRequiredRe, src)
	texted := setOf(requiredTextRe, src)

	want := map[string]int{}
	for _, g := range pd.Groups {
		for _, c := range g.Commands {
			for _, f := range c.Body {
				if f.Required {
					want[f.Flag]++
				}
			}
		}
	}
	if len(want) == 0 {
		t.Fatal("the descriptor declares no required body fields — this test proves nothing")
	}

	for flag, n := range want {
		if marked[flag] != n {
			t.Errorf("--%s: required on %d descriptor field(s), rendered %d MarkFlagRequired call(s) — a requirement the listing and --help cannot show", flag, n, marked[flag])
		}
		if texted[flag] != n {
			t.Errorf("--%s: required on %d descriptor field(s), rendered %d empty-value check(s) — `--%s \"\"` would reach the server", flag, n, texted[flag], flag)
		}
	}

	// Nothing marks a flag required that the descriptor never asked for: a hidden
	// requirement would bite a caller who reads --help and sees no Required Flags.
	extra := []string{}
	for flag, n := range marked {
		if want[flag] < n {
			extra = append(extra, fmt.Sprintf("--%s (%d marked, %d declared)", flag, n, want[flag]))
		}
	}
	if len(extra) > 0 {
		t.Errorf("required-flagging the descriptor never declared: %s", strings.Join(extra, ", "))
	}
}

// TestRequiredOnNonTextFlagIsRefused: `required` is a statement about a text
// flag. An int flag always carries a value (cobra sees 0 as "set"), so a
// requirement on one could never be reported as missing — the generator refuses
// the descriptor rather than emitting a check that cannot fail.
//
// CreatePullRequestOption carries `milestone` (integer) alongside `head`
// (string): the refusal probe and its control are real fields of the same body
// struct, so the refusal is about the kind, not about a typo in the probe.
func TestRequiredOnNonTextFlagIsRefused(t *testing.T) {
	spec := loadSpec(t)
	base := loadPolishDescriptorForTest(t)

	probes := []struct {
		name    string
		field   string
		control bool
	}{
		{"int field", "milestone", false},
		{"string field (control)", "head", true},
	}

	for _, p := range probes {
		t.Run(p.name, func(t *testing.T) {
			pd := base.with(t, "pr/create", func(c *PolishCommand) {
				if c.Body == nil {
					c.Body = map[string]PolishBodyField{}
				}
				c.Body[p.field] = PolishBodyField{Flag: p.field, Required: true}
			})
			msg, refused := descriptorRefusal(func() { _ = genPolished(spec, pd.Groups) })
			if p.control {
				if refused {
					t.Fatalf("the control probe was refused: %s", msg)
				}
				return
			}
			if !refused {
				t.Fatalf("a required %s field was accepted: the generator would emit a requirement nothing can ever report missing", p.name)
			}
			if !strings.Contains(msg, "text flag") {
				t.Errorf("refusal = %q, want it to name the reason (required applies to a text flag)", msg)
			}
		})
	}
}

// TestDescriptorFailTextsMatchEnforcement: a `fail` scenario declares the exact
// text a refusal prints, so the live suite asserts a real message rather than a
// guess. Pin each declared refusal to the mechanism that produces it:
//   - cobra's wording (`required flag(s) "x" not set`) requires the descriptor to
//     declare x required AND the rendered command to mark it;
//   - the value wording (`--x is required`) is only reachable when the scenario
//     actually passes `--x ""` for a declared-required flag — it proves the empty
//     half, not the absent half.
//
// A scenario whose wording no mechanism produces is a test that can never pass.
func TestDescriptorFailTextsMatchEnforcement(t *testing.T) {
	spec := loadSpec(t)
	pd := loadPolishDescriptorForTest(t)
	marked := setOf(markRequiredRe, genPolished(spec, pd.Groups))

	cobraWording := regexp.MustCompile(`^required flag\(s\) "([-\w]+)" not set$`)
	valueWording := regexp.MustCompile(`^--([-\w]+) is required$`)
	checked := 0

	for _, g := range pd.Groups {
		for _, c := range g.Commands {
			declared := map[string]bool{}
			for _, f := range c.Body {
				if f.Required {
					declared[f.Flag] = true
				}
			}
			for _, s := range c.Also {
				where := fmt.Sprintf("%s/%s:%s", g.Name, c.Name, s.Name)
				if s.Fail == "" {
					continue
				}
				// A fail text that names a flag is a required-flag claim, so it must
				// match the wording of the mechanism that produces it. A text naming no
				// flag at all (a refusal the command itself raises) is out of this
				// test's scope and only noted.
				namesFlag := strings.Contains(s.Fail, "--") || strings.Contains(s.Fail, "required flag")
				if !namesFlag {
					t.Logf("%s: fail text %q names no flag (left to the command's own tests)", where, s.Fail)
					continue
				}
				if m := cobraWording.FindStringSubmatch(s.Fail); m != nil {
					flag := m[1]
					checked++
					if !declared[flag] {
						t.Errorf("%s: fail asserts --%s is required, but the descriptor does not declare it required", where, flag)
					}
					if marked[flag] == 0 {
						t.Errorf("%s: fail asserts --%s is required, but no rendered command marks it required", where, flag)
					}
					continue
				}
				if m := valueWording.FindStringSubmatch(s.Fail); m != nil {
					flag := m[1]
					checked++
					if v, given := s.Flags[flag]; !given || v != "" {
						t.Errorf("%s: fail text %q is the empty-value refusal, but the scenario never passes --%s with an empty value — an absent flag is reported as %q, so this case cannot pass", where, s.Fail, flag, `required flag(s) `+flag+` not set`)
					}
					if !declared[flag] {
						t.Errorf("%s: fail asserts an empty --%s is refused, but the descriptor does not declare it required", where, flag)
					}
					continue
				}
				t.Errorf("%s: fail text %q names a flag but matches no refusal the command can produce: cobra reports a missing required flag as %q and an empty one as %q",
					where, s.Fail, `required flag(s) "x" not set`, `--x is required`)
			}
		}
	}

	if checked == 0 {
		t.Fatal("no descriptor scenario asserts a required-flag refusal — this test proves nothing")
	}
}

func setOf(re *regexp.Regexp, src string) map[string]int {
	out := map[string]int{}
	for _, m := range re.FindAllStringSubmatch(src, -1) {
		out[m[1]]++
	}
	return out
}

// TestAPICommandsMarkExactlyPathParamsRequired: the raw `fj api` tree marks a
// flag required when and only when the spec has it as a path param — the
// generator's rule. Pinned against the spec, in both directions: a required mark
// on a flag the spec does not require hides a requirement from the caller, and a
// path param left unmarked lets a call ship a request with an empty URL segment.
//
// This is why the fj-side test can skip `fj api …` when checking for requirements
// no command declares: the spec is what pins that tree.
func TestAPICommandsMarkExactlyPathParamsRequired(t *testing.T) {
	spec := loadSpec(t)
	src := genCLICommands(spec)
	marked := setOf(markRequiredRe, src)

	want := map[string]int{}
	for _, methods := range groupByService(spec) {
		for _, m := range methods {
			for _, p := range m.Params {
				if p.In == "path" {
					want[dashCase(p.Name)]++
				}
			}
		}
	}

	for flag, n := range want {
		if marked[flag] != n {
			t.Errorf("--%s: the spec has %d path params of this name, the tree marks it required %d time(s)", flag, n, marked[flag])
		}
	}
	for flag, n := range marked {
		if want[flag] < n {
			t.Errorf("--%s marked required %d time(s), the spec has only %d path param(s) of that name", flag, n, want[flag])
		}
	}
	if len(want) == 0 {
		t.Fatal("the spec has no path params — this test proves nothing")
	}
}
