// Package mcp exposes the fj command surface — the descriptor-driven
// polished groups — as a Model Context Protocol server. The surface itself
// is generated (zz_generated_mcp.go, from client-go/gen/polish.json): one
// consolidated tool per group, a `method` enum selecting the operation, and
// handlers that call client-go and answer the raw API JSON. This file is
// the hand-written runtime the generated surface rides on: registration,
// dispatch, schema building, argument extraction, auth and stdio.
//
// Conventions (mirroring the reference servers studied for #206):
//
//   - tool failures are CallToolResults with IsError set; only a malformed
//     arguments payload is a protocol-level error;
//   - read-only mode hides mutating methods at registration;
//   - one host per server process, one client in Handlers — a repo-scoped
//     method's owner/repo are schema properties, never ambient state.
package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	api "forgejo.org/client-go"
	"forgejo.org/fj/internal/client"
	"forgejo.org/fj/internal/keys"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ToolPrefix namespaces the tools: one exists per descriptor group.
const ToolPrefix = "fj_"

// Handlers carries what every method needs: a client bound to one host.
type Handlers struct {
	Client   *api.Client
	ReadOnly bool
}

// The generated mirror of these types lives in zz_generated_mcp.go; the
// contract test pins their shape against the descriptor.

type mcpProp struct {
	Name     string
	Kind     string // string|int64|bool|time|strslice|stringalias
	AliasT   string // stringalias: the named api type
	Desc     string
	Required bool
	Default  string // string kinds: the CLI flag's default, honored by the handler
}

type mcpMethod struct {
	Name, Desc, Op string
	Mutating       bool
	ArrayRet       bool
	RepoScope      bool
	Props          []mcpProp
	Handle         func(context.Context, *Handlers, map[string]any) (any, error)
}

type mcpGroup struct {
	Name, Desc string
	RepoScoped bool
	Methods    []mcpMethod
}

// mcpOK is the result of a successful call whose API carries no body.
func mcpOK() any { return map[string]any{"ok": true} }

// ─────────────────────────────────────────────────────────────────────────────
// registration

// RegisterTools mounts one tool per group; read-only mode hides mutating
// methods, and a group left with none is not mounted.
func RegisterTools(s *mcp.Server, h *Handlers) {
	for i := range generatedGroups {
		g := &generatedGroups[i]
		methods := visibleMethods(g, h.ReadOnly)
		if len(methods) == 0 {
			continue
		}
		s.AddTool(groupTool(g, methods), groupDispatch(g, methods, h))
	}
}

func visibleMethods(g *mcpGroup, readOnly bool) []mcpMethod {
	var out []mcpMethod
	for _, m := range g.Methods {
		if readOnly && m.Mutating {
			continue
		}
		out = append(out, m)
	}
	return out
}

// groupTool builds the consolidated tool: the description carries the
// method menu (what the model reads), the schema the method enum and the
// union of the visible methods' properties.
func groupTool(g *mcpGroup, methods []mcpMethod) *mcp.Tool {
	menu := methodMenu(g, methods)
	schema := &jsonschema.Schema{
		Type:        "object",
		Description: menu,
		Properties: map[string]*jsonschema.Schema{
			"method": {Type: "string", Description: "the operation to run", Enum: methodEnum(methods)},
		},
		Required: []string{"method"},
	}
	if g.RepoScoped {
		schema.Properties["owner"] = &jsonschema.Schema{Type: "string", Description: "repository owner (required by every method of this tool)"}
		schema.Properties["repo"] = &jsonschema.Schema{Type: "string", Description: "repository name (required by every method of this tool)"}
		schema.Required = append(schema.Required, "owner", "repo")
	}
	for _, m := range methods {
		for _, p := range m.Props {
			if _, dup := schema.Properties[p.Name]; dup {
				continue
			}
			schema.Properties[p.Name] = propSchema(p)
		}
	}
	return &mcp.Tool{Name: ToolPrefix + g.Name, Description: menu, InputSchema: schema}
}

func methodMenu(g *mcpGroup, methods []mcpMethod) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n\nmethods:\n", g.Desc)
	for _, m := range methods {
		kind := "read"
		if m.Mutating {
			kind = "write"
		}
		fmt.Fprintf(&b, "- %s (%s): %s\n", m.Name, kind, m.Desc)
	}
	return b.String()
}

func methodEnum(methods []mcpMethod) []any {
	enum := make([]any, 0, len(methods))
	for _, m := range methods {
		enum = append(enum, m.Name)
	}
	return enum
}

func propSchema(p mcpProp) *jsonschema.Schema {
	s := &jsonschema.Schema{Description: p.Desc}
	if p.Default != "" {
		s.Default = json.RawMessage(strconv.Quote(p.Default))
	}
	switch p.Kind {
	case "string", "stringalias":
		s.Type = "string"
	case "bool":
		s.Type = "boolean"
	case "int64", "int":
		s.Type = "integer"
	case "time":
		s.Type = "string"
		s.Format = "date-time"
	case "strslice":
		s.Type = "array"
		s.Items = &jsonschema.Schema{Type: "string"}
	default:
		panic(fmt.Sprintf("mcp: property %q has unknown kind %q", p.Name, p.Kind))
	}
	return s
}

// ─────────────────────────────────────────────────────────────────────────────
// dispatch

func groupDispatch(g *mcpGroup, methods []mcpMethod, h *Handlers) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := map[string]any{}
		if len(req.Params.Arguments) > 0 {
			if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
				// a malformed payload is a protocol-level error, not a tool result
				return nil, fmt.Errorf("invalid arguments: %w", err)
			}
		}
		name, isStr := args["method"].(string)
		if !isStr {
			return mcpErrorResult(fmt.Errorf("argument \"method\" must be a string naming one of the tool's methods — see the tool description")), nil
		}
		for i := range methods {
			if methods[i].Name != name {
				continue
			}
			res, err := methods[i].Handle(ctx, h, args)
			if err != nil {
				return mcpErrorResult(err), nil
			}
			out, err := json.Marshal(res)
			if err != nil {
				return mcpErrorResult(err), nil
			}
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(out)}}}, nil
		}
		return mcpErrorResult(fmt.Errorf("unknown method %q for tool %q — see the tool description for the method list", name, ToolPrefix+g.Name)), nil
	}
}

func mcpErrorResult(err error) *mcp.CallToolResult {
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: err.Error()}}}
}

// ───────────────────────────────────────────────────────────────────────────
// harness access — what the integration table needs from the surface

// PropInfo is the harness-visible view of one method property.
type PropInfo struct {
	Name     string
	Kind     string
	Required bool
}

// MethodProps resolves one generated method: its tool name, the property
// kinds its argument values must convert to, and whether the group is
// repo-scoped. ok is false for a (group, method) the surface does not carry
// — the parity guarantee's other half, checked by the harness on every case.
func MethodProps(groupName, methodName string) (tool string, props []PropInfo, repoScope, ok bool) {
	for i := range generatedGroups {
		g := &generatedGroups[i]
		if g.Name != groupName {
			continue
		}
		for _, m := range g.Methods {
			if m.Name != methodName {
				continue
			}
			tool = ToolPrefix + g.Name
			repoScope = g.RepoScoped
			for _, p := range m.Props {
				props = append(props, PropInfo{Name: p.Name, Kind: p.Kind, Required: p.Required})
			}
			return tool, props, repoScope, true
		}
	}
	return "", nil, false, false
}

// ─────────────────────────────────────────────────────────────────────────────
// argument extraction — the generated handlers' vocabulary

func mcpReqString(args map[string]any, name, where string) (string, error) {
	v, ok := args[name]
	if !ok || v == nil {
		return "", fmt.Errorf("%s: missing required argument %q", where, name)
	}
	s, isStr := v.(string)
	if !isStr {
		return "", fmt.Errorf("%s: argument %q must be a string", where, name)
	}
	// the CLI's required-semantic: `required` is a statement about a text
	// value, and an empty one is missing (pkg/cmd requiredText)
	if s == "" {
		return "", fmt.Errorf("%s: missing required argument %q", where, name)
	}
	return s, nil
}

func mcpReqInt(args map[string]any, name, where string) (int64, error) {
	v, ok := args[name]
	if !ok || v == nil {
		return 0, fmt.Errorf("%s: missing required argument %q", where, name)
	}
	switch n := v.(type) {
	case float64:
		return int64(n), nil
	case string:
		i, err := strconv.ParseInt(n, 10, 64)
		if err != nil {
			return 0, fmt.Errorf("%s: argument %q must be a number", where, name)
		}
		return i, nil
	default:
		return 0, fmt.Errorf("%s: argument %q must be a number", where, name)
	}
}

func mcpOptString(args map[string]any, name string) string {
	v, _ := args[name].(string)
	return v
}

func mcpOptBool(args map[string]any, name string) bool {
	v, _ := args[name].(bool)
	return v
}

func mcpOptInt(args map[string]any, name string) int64 {
	switch n := args[name].(type) {
	case float64:
		return int64(n)
	case string:
		i, _ := strconv.ParseInt(n, 10, 64)
		return i
	}
	return 0
}

// mcpStringSlice reads an array-of-strings property; a comma-separated
// string (the CLI flag's form) is tolerated. The SDK's array query params
// are []interface{}, so the slice converts.
func mcpStringSlice(args map[string]any, name string) ([]any, error) {
	v, ok := args[name]
	if !ok || v == nil {
		return nil, nil
	}
	var parts []string
	if s, isStr := v.(string); isStr {
		parts = splitComma(s)
	} else if arr, isArr := v.([]any); isArr {
		for _, it := range arr {
			if s, _ := it.(string); s != "" {
				parts = append(parts, s)
			}
		}
	} else {
		return nil, fmt.Errorf("argument %q must be an array of strings", name)
	}
	out := make([]any, len(parts))
	for i, p := range parts {
		out[i] = p
	}
	return out, nil
}

func splitComma(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// mcpParseTime parses an optional RFC3339 value: absent means nil (and the
// call omits it — the same partial-update semantics the CLI's parseOptTime
// implements).
func mcpParseTime(s string) (*time.Time, error) {
	if s == "" {
		return nil, nil
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return nil, fmt.Errorf("invalid time (RFC3339): %s", s)
	}
	return &t, nil
}

// mcpTimeVal adapts an optional time to an SDK value parameter: absent
// becomes the zero time the SDK omits from the query.
func mcpTimeVal(t *time.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return *t
}

// ─────────────────────────────────────────────────────────────────────────────
// server assembly and auth

// NewServer assembles the fj MCP server over the generated surface.
func NewServer(h *Handlers, version string) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "fj-mcp", Version: version, Title: "fj"},
		&mcp.ServerOptions{
			Instructions: "One tool per fj command group; pass method=<name> to choose the operation. " +
				"Arguments map one-to-one to the fj command's flags and positional args; " +
				"responses are the raw API JSON of the underlying Forgejo endpoint.",
		})
	RegisterTools(s, h)
	return s
}

// RunStdio serves the MCP protocol over stdin/stdout.
func RunStdio(h *Handlers, version string) error {
	return NewServer(h, version).Run(context.Background(), &mcp.StdioTransport{})
}

// Connect binds the server's one client. Precedence: the --token flag, the
// fj key store (the same store `fj auth` manages — the CLI's order), then
// FORGEJO_TOKEN. The host comes from the --host flag or FORGEJO_HOST — an
// MCP server has no git checkout to discover a remote from.
func Connect(hostFlag, tokenFlag string) (*api.Client, error) {
	host := hostFlag
	if host == "" {
		host = os.Getenv("FORGEJO_HOST")
	}
	if host == "" {
		return nil, fmt.Errorf("no host: pass --host or set FORGEJO_HOST")
	}
	if !strings.HasPrefix(host, "http://") && !strings.HasPrefix(host, "https://") {
		host = "https://" + host
	}
	if tokenFlag != "" {
		return client.FromTokenURL(host, tokenFlag)
	}
	ki, _ := keys.Load()
	if ki != nil {
		if login := ki.GetLogin(host); login != nil {
			return client.FromKeysURL(host, ki)
		}
	}
	if token := os.Getenv("FORGEJO_TOKEN"); token != "" {
		return client.FromTokenURL(host, token)
	}
	return nil, fmt.Errorf("not logged in to %s — pass --token, set FORGEJO_TOKEN, or run `fj auth login`", host)
}
