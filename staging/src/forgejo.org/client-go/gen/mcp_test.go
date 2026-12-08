package main

// The MCP renderer's coverage gate, mirroring the CLI table's: the rendered
// surface and table are compared against the plan as sets, determinism is
// pinned (the committed outputs the drift check compares against must be
// stable), and every refusal is pinned as a regression probe — the real
// descriptor with one mistake introduced.

import (
	"regexp"
	"strings"
	"testing"
)

var (
	mcpHandleRe = regexp.MustCompile(`Handle: mcp\w+,`)
	mcpCaseRe   = regexp.MustCompile(`\{Name: "([\w/-]+(?:\:[\w-]+)?)", Args: map`)
)

func mcpOps(t *testing.T, spec *SwaggerSpec) map[string]polishOpRef {
	t.Helper()
	ops := map[string]polishOpRef{}
	for svc, methods := range groupByService(spec) {
		for _, m := range methods {
			ops[m.OpID] = polishOpRef{svc, m}
		}
	}
	return ops
}

func TestGeneratedMCPSurfaceCoversCommands(t *testing.T) {
	spec := loadSpec(t)
	pd := loadPolishDescriptorForTest(t)
	ops := mcpOps(t, spec)

	// 1. the server surface: one handler per descriptor command, named for it
	handles := map[string]bool{}
	for _, m := range mcpHandleRe.FindAllStringSubmatch(genMCPServer(spec, pd.Groups, ops), -1) {
		handles[m[0]] = true
	}
	want := 0
	for _, g := range pd.Groups {
		want += len(g.Commands)
	}
	if len(handles) != want {
		t.Errorf("%d distinct handlers for %d descriptor commands", len(handles), want)
	}
	for _, g := range pd.Groups {
		for _, c := range g.Commands {
			if _, ok := handles["Handle: mcp"+pc(g.Name)+pc(c.Name)+","]; !ok {
				t.Errorf("%s/%s has no handler", g.Name, c.Name)
			}
		}
	}

	// 2. the table: every planned case rendered once, none invented
	src := genMCPTests(spec, pd.Groups, ops, planPolishTests(spec, pd))
	rendered := map[string]bool{}
	for _, m := range mcpCaseRe.FindAllStringSubmatch(src, -1) {
		rendered[m[1]] = true
	}
	planned := map[string]bool{}
	for _, c := range planPolishTests(spec, pd) {
		planned[c.Name] = true
	}
	for name := range planned {
		if !rendered[name] {
			t.Errorf("planned case %s is not rendered", name)
		}
	}
	for name := range rendered {
		if !planned[name] {
			t.Errorf("rendered case %s was never planned", name)
		}
	}
	if !strings.Contains(src, "func TestGenerated_MCPCalls(t *testing.T)") {
		t.Error("the rendered file does not define TestGenerated_MCPCalls")
	}
}

func TestMCPRenderingIsDeterministic(t *testing.T) {
	spec := loadSpec(t)
	pd := loadPolishDescriptorForTest(t)
	a, ta := genMCP(spec, pd)
	b, tb := genMCP(spec, pd)
	if a != b {
		t.Error("the MCP server surface is not deterministic")
	}
	if ta != tb {
		t.Error("the MCP table is not deterministic")
	}
}

// TestMCPRendererRefuses pins every refusal as a regression: each probe is
// the real descriptor with one mistake introduced, and the renderer must
// refuse it with the named reason instead of rendering a tool that lies.
func TestMCPRendererRefuses(t *testing.T) {
	spec := loadSpec(t)
	base := loadPolishDescriptorForTest(t)

	mixedScope := base.with(t, "milestone/view", func(c *PolishCommand) {})
	mixedScope.Groups[0].Commands = append(mixedScope.Groups[0].Commands,
		PolishCommand{Name: "whoami", Short: "Who am I", Op: "userGet"})

	namelessFail := base
	for i := range namelessFail.Groups {
		for j := range namelessFail.Groups[i].Commands {
			if namelessFail.Groups[i].Name == "issue" && namelessFail.Groups[i].Commands[j].Name == "create" {
				for k := range namelessFail.Groups[i].Commands[j].Also {
					if namelessFail.Groups[i].Commands[j].Also[k].Name == "empty-title" {
						namelessFail.Groups[i].Commands[j].Also[k].Fail = "wrong title"
					}
				}
			}
		}
	}

	bareObjectEmpty := base.with(t, "milestone/view", func(c *PolishCommand) {
		c.Empty = "no such milestone"
		if c.Test != nil {
			c.Test.Expect = []string{"no such milestone"}
		}
	})

	requiredWithDefault := base.with(t, "milestone/create", func(c *PolishCommand) {
		if f, ok := c.Body["title"]; ok {
			f.Default = "fx-test"
			c.Body["title"] = f
		}
	})

	probes := []struct {
		name, want string
		pd         PolishDescriptor
	}{
		{"mixed repo/host scope", "mixes repo-scoped and host-scoped", mixedScope},
		{"refusal naming no argument", "names no argument of the command", namelessFail},
		{"emptiness on a bare object", "cannot assert it", bareObjectEmpty},
		{"required with a default", "required and has a default", requiredWithDefault},
	}
	for _, p := range probes {
		t.Run(p.name, func(t *testing.T) {
			defer func() {
				r := recover()
				if r == nil {
					t.Fatalf("the renderer accepted a descriptor it must refuse")
				}
				err, ok := r.(polishError)
				if !ok {
					panic(r)
				}
				if !strings.Contains(err.Error(), p.want) {
					t.Fatalf("refusal %q does not name %q", err.Error(), p.want)
				}
			}()
			_, _ = genMCP(spec, p.pd)
		})
	}
}
