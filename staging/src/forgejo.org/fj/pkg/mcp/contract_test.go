package mcp

// The surface contract: properties every tool and method must hold, pinned
// against the descriptor (client-go/gen/polish.json) the surface is
// generated from. Not a snapshot — a descriptor edit that regenerates the
// surface must keep these true, and a hand-edited generated file that
// drifted from the descriptor fails here. Parity runs both directions:
// every descriptor command is exposed exactly once, every exposed method
// names a descriptor command.

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// contractDescriptor is the subset of gen/polish.json the contract reads.
type contractDescriptor struct {
	Groups []contractGroup `json:"groups"`
}

type contractGroup struct {
	Name     string            `json:"name"`
	Short    string            `json:"short"`
	Commands []contractCommand `json:"commands"`
}

type contractCommand struct {
	Name  string `json:"name"`
	Short string `json:"short"`
	Op    string `json:"op"`
	Args  []struct {
		Name string `json:"name"`
		Use  string `json:"use"`
	} `json:"args"`
	Params map[string]struct {
		Flag string `json:"flag"`
	} `json:"params"`
	Body map[string]struct {
		Flag string `json:"flag"`
	} `json:"body"`
	BodyConst map[string]string `json:"bodyConst"`
}

func loadDescriptorForContract(t *testing.T) contractDescriptor {
	t.Helper()
	raw, err := os.ReadFile("../../../client-go/gen/polish.json")
	if err != nil {
		t.Fatalf("read descriptor: %v — the contract is pinned against the monorepo checkout", err)
	}
	var d contractDescriptor
	if err := json.Unmarshal(raw, &d); err != nil {
		t.Fatalf("parse descriptor: %v", err)
	}
	return d
}

func findGroup(name string) *mcpGroup {
	for i := range generatedGroups {
		if generatedGroups[i].Name == name {
			return &generatedGroups[i]
		}
	}
	return nil
}

// TestMCPContractParity pins the surface against the descriptor, both
// directions.
func TestMCPContractParity(t *testing.T) {
	d := loadDescriptorForContract(t)
	if len(generatedGroups) != len(d.Groups) {
		t.Fatalf("%d generated groups for %d descriptor groups", len(generatedGroups), len(d.Groups))
	}
	seenTools, seenMethods := map[string]bool{}, map[string]bool{}
	for _, dg := range d.Groups {
		g := findGroup(dg.Name)
		if g == nil {
			t.Errorf("descriptor group %q has no tool", dg.Name)
			continue
		}
		if seenTools[ToolPrefix+g.Name] {
			t.Errorf("tool name %q used twice", ToolPrefix+g.Name)
		}
		seenTools[ToolPrefix+g.Name] = true
		if g.Desc != dg.Short {
			t.Errorf("tool %s desc %q, descriptor short %q", ToolPrefix+g.Name, g.Desc, dg.Short)
		}
		if len(g.Methods) != len(dg.Commands) {
			t.Fatalf("group %s: %d methods for %d descriptor commands", g.Name, len(g.Methods), len(dg.Commands))
		}
		for i, dc := range dg.Commands {
			m := g.Methods[i]
			if seenMethods[g.Name+"/"+m.Name] {
				t.Errorf("method %s/%s exposed twice", g.Name, m.Name)
			}
			seenMethods[g.Name+"/"+m.Name] = true
			if m.Name != dc.Name {
				t.Errorf("group %s method %d is %q, descriptor command %q", g.Name, i, m.Name, dc.Name)
			}
			if m.Desc != dc.Short {
				t.Errorf("%s/%s desc %q, descriptor short %q", g.Name, m.Name, m.Desc, dc.Short)
			}
			if m.Op != dc.Op {
				t.Errorf("%s/%s op %q, descriptor op %q", g.Name, m.Name, m.Op, dc.Op)
			}
			if m.Handle == nil {
				t.Errorf("%s/%s has no handler", g.Name, m.Name)
			}
			// every positional arg must surface as a required property
			props := map[string]mcpProp{}
			for _, p := range m.Props {
				props[p.Name] = p
			}
			for _, a := range dc.Args {
				p, ok := props[a.Name]
				if !ok {
					t.Errorf("%s/%s: arg %q is not a property", g.Name, m.Name, a.Name)
					continue
				}
				if !p.Required {
					t.Errorf("%s/%s: arg %q is optional — positionals are required", g.Name, m.Name, a.Name)
				}
			}
			// every property must name a descriptor binding
			for pn, p := range props {
				if !contractNamesProp(dc, pn) {
					t.Errorf("%s/%s: property %q names no descriptor binding", g.Name, m.Name, pn)
				}
				if p.Required && p.Kind != "string" && p.Kind != "int64" && p.Kind != "time" && p.Kind != "stringalias" {
					t.Errorf("%s/%s: required property %q has non-text kind %q", g.Name, m.Name, pn, p.Kind)
				}
			}
		}
	}
	for _, g := range generatedGroups {
		allScoped := true
		for _, m := range g.Methods {
			if !m.RepoScope {
				allScoped = false
			}
		}
		if g.RepoScoped != allScoped {
			t.Errorf("group %s: RepoScoped %t disagrees with its methods' scopes", g.Name, g.RepoScoped)
		}
	}
}

func contractNamesProp(dc contractCommand, name string) bool {
	for _, a := range dc.Args {
		if a.Name == name {
			return true
		}
	}
	for _, f := range dc.Params {
		if f.Flag == name {
			return true
		}
	}
	for _, f := range dc.Body {
		if f.Flag == name {
			return true
		}
	}
	return false
}

// TestMCPContractSchemas pins what the schema states: the method enum, the
// owner/repo requirement, typed properties, and the description menu.
func TestMCPContractSchemas(t *testing.T) {
	for i := range generatedGroups {
		g := &generatedGroups[i]
		tool := groupTool(g, g.Methods)
		if tool.Name != ToolPrefix+g.Name {
			t.Errorf("tool name %q for group %s", tool.Name, g.Name)
		}
		s, ok := tool.InputSchema.(*jsonschema.Schema)
		if !ok {
			t.Fatalf("tool %s: input schema is not a *jsonschema.Schema", tool.Name)
		}
		if s.Type != "object" {
			t.Errorf("tool %s: schema type %q", tool.Name, s.Type)
		}
		mprop := s.Properties["method"]
		if mprop == nil {
			t.Fatalf("tool %s: no method property", tool.Name)
		}
		enum := map[string]bool{}
		for _, e := range mprop.Enum {
			enum[e.(string)] = true
		}
		if len(enum) != len(g.Methods) {
			t.Errorf("tool %s: %d enum values for %d methods", tool.Name, len(enum), len(g.Methods))
		}
		for _, m := range g.Methods {
			if !enum[m.Name] {
				t.Errorf("tool %s: method %q not in the enum", tool.Name, m.Name)
			}
			if !strings.Contains(tool.Description, "- "+m.Name+" ") {
				t.Errorf("tool %s: method %q missing from the description menu", tool.Name, m.Name)
			}
		}
		_, owner := s.Properties["owner"]
		_, repo := s.Properties["repo"]
		if g.RepoScoped && (!owner || !repo || !containsAll(s.Required, "owner", "repo")) {
			t.Errorf("tool %s: repo-scoped without required owner/repo properties", tool.Name)
		}
		if !g.RepoScoped && (owner || repo) {
			t.Errorf("tool %s: host-scoped with owner/repo properties", tool.Name)
		}
	}
}

func containsAll(list []string, want ...string) bool {
	set := map[string]bool{}
	for _, s := range list {
		set[s] = true
	}
	for _, w := range want {
		if !set[w] {
			return false
		}
	}
	return true
}

// mcpContractSession connects one in-memory client↔server pair.
func mcpContractSession(t *testing.T, h *Handlers) *mcp.ClientSession {
	t.Helper()
	srv := NewServer(h, "test")
	ct, st := mcp.NewInMemoryTransports()
	ctx := context.Background()
	if _, err := srv.Connect(ctx, st, nil); err != nil {
		t.Fatalf("server connect: %v", err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "contract", Version: "0"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

// TestMCPContractReadOnly pins read-only mode over the real protocol: the
// mutating methods vanish, the read methods stay — a client that only ever
// sees reads cannot trigger a write.
func TestMCPContractReadOnly(t *testing.T) {
	ctx := context.Background()
	cs := mcpContractSession(t, &Handlers{ReadOnly: true})
	res, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("list tools: %v", err)
	}
	readOnlyAll := map[string]bool{}
	for i := range generatedGroups {
		for _, m := range visibleMethods(&generatedGroups[i], true) {
			readOnlyAll[generatedGroups[i].Name+"/"+m.Name] = true
		}
	}
	seen := map[string]bool{}
	for _, tool := range res.Tools {
		// over the wire the schema is a generic map, not the Go schema struct
		raw, err := json.Marshal(tool.InputSchema)
		if err != nil {
			t.Fatalf("tool %s: schema: %v", tool.Name, err)
		}
		var wire struct {
			Properties map[string]struct {
				Enum []any `json:"enum"`
			} `json:"properties"`
		}
		if err := json.Unmarshal(raw, &wire); err != nil {
			t.Fatalf("tool %s: schema: %v", tool.Name, err)
		}
		mprop, ok := wire.Properties["method"]
		if !ok {
			t.Fatalf("tool %s: no method enum over the wire", tool.Name)
		}
		for _, e := range mprop.Enum {
			name, _ := e.(string)
			group := strings.TrimPrefix(tool.Name, ToolPrefix)
			seen[group+"/"+name] = true
			if !readOnlyAll[group+"/"+name] {
				t.Errorf("read-only server exposes %s/%s — a mutating method leaked", group, name)
			}
		}
	}
	for key := range readOnlyAll {
		if !seen[key] {
			t.Errorf("read-only server hides %s — a read method was dropped", key)
		}
	}
}
