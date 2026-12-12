package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"go/format"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Info captures the swagger document metadata. info.version records the
// exact Forgejo application version the SDK was generated from, and the
// `+gitea-<v>` suffix encodes the Gitea REST API compatibility level
// (the API "major" that kubectl-style clients track).
type Info struct {
	Version string `json:"version"`
	Title   string `json:"title"`
}

type SwaggerSpec struct {
	Info      Info                     `json:"info"`
	Paths     map[string]map[string]Op `json:"paths"`
	Defs      map[string]Schema        `json:"definitions"`
	Responses map[string]RespDef       `json:"responses"`
}
type RespDef struct {
	Schema *Schema `json:"schema"`
}
type Op struct {
	OperationID string          `json:"operationId"`
	Summary     string          `json:"summary"`
	Parameters  []Param         `json:"parameters"`
	Responses   map[string]Resp `json:"responses"`
}
type Resp struct {
	Schema *Schema `json:"schema"`
	Ref    string  `json:"$ref"`
}
type Param struct {
	Name     string  `json:"name"`
	In       string  `json:"in"`
	Type     string  `json:"type"`
	Format   string  `json:"format"`
	Schema   *Schema `json:"schema"`
	Required bool    `json:"required"`
}
type Schema struct {
	Type     string            `json:"type"`
	Format   string            `json:"format"`
	Ref      string            `json:"$ref"`
	Title    string            `json:"title"`
	Items    *Schema           `json:"items"`
	Props    map[string]Schema `json:"properties"`
	Addl     *Schema           `json:"additionalProperties"`
	Required []string          `json:"required"`
	Enum     []json.RawMessage `json:"enum"`
}

func main() {
	specPath := flag.String("spec", "api/spec/swagger.json", "")
	outDir := flag.String("out", "api/", "")
	cliOutDir := flag.String("cli-out", "", "output dir for generated CLI commands (empty = skip)")
	testOutDir := flag.String("test-out", "", "output dir for generated integration tests (empty = skip)")
	polishOutDir := flag.String("polish-out", "", "output dir for descriptor-driven polished commands (empty = skip)")
	polishDesc := flag.String("polish", "gen/polish.json", "polish descriptor (groups -> operations)")
	cmdTestOutDir := flag.String("cmd-test-out", "", "output dir for generated polished-command tests (empty = skip)")
	mcpOutDir := flag.String("mcp-out", "", "output dir for the generated MCP server surface (empty = skip)")
	mcpTestOutDir := flag.String("mcp-test-out", "", "output dir for the generated MCP integration table (empty = skip)")
	flag.Parse()
	defer reportPolishError()
	raw, _ := os.ReadFile(*specPath)
	var spec SwaggerSpec
	json.Unmarshal(raw, &spec)
	if spec.Defs == nil {
		spec.Defs = map[string]Schema{}
	}
	if spec.Paths == nil {
		spec.Paths = map[string]map[string]Op{}
	}
	hoistInlineObjects(&spec)
	dereferenceAliasDefs(&spec)

	fmt.Printf("spec: %d defs, %d paths, %d responses\n", len(spec.Defs), len(spec.Paths), len(spec.Responses))

	writeFile(filepath.Join(*outDir, "zz_generated_types.go"), genTypes(&spec))
	fmt.Println("wrote zz_generated_types.go")

	writeFile(filepath.Join(*outDir, "zz_generated_specversion.go"), genSpecVersion(&spec))
	fmt.Printf("wrote zz_generated_specversion.go (spec info.version=%s)\n", spec.Info.Version)

	for svc, ops := range groupByService(&spec) {
		writeFile(filepath.Join(*outDir, "zz_generated_"+svc+".go"), genService(svc, ops, &spec))
		fmt.Printf("wrote zz_generated_%s.go (%d)\n", svc, len(ops))
	}

	// Generate CLI command stubs for the fj binary. Each SDK method gets a
	// thin Cobra command under `fj api <service> <method>` that calls the
	// SDK method and prints JSON output. This auto-extends the CLI when
	// upstream adds new API endpoints — no hand-written command needed for
	// raw API access (polished UX commands stay hand-written at the top level).
	if *cliOutDir != "" {
		writeFile(filepath.Join(*cliOutDir, "zz_generated_commands.go"), genCLICommands(&spec))
		fmt.Printf("wrote zz_generated_commands.go (%d services)\n", len(groupByService(&spec)))
	}

	// Generate integration tests — one test per SDK method that exercises the
	// corresponding CLI command against a live Forgejo. Path params are mapped
	// to test fixtures (owner→testUser, repo→shared test repo). Body params are
	// skipped (too complex to auto-generate meaningful payloads — lifecycle
	// tests cover representative create/update/delete flows separately).
	if *testOutDir != "" {
		writeFile(filepath.Join(*testOutDir, "zz_generated_integration_test.go"), genIntegrationTests(&spec))
		fmt.Printf("wrote zz_generated_integration_test.go (%d services)\n", len(groupByService(&spec)))
	}

	// Generate the descriptor-driven polished command groups (gen/polish.json):
	// human-readable top-level commands (fj milestone, …) bound to SDK
	// operations by operationId, with flag/arg/body bindings and printf-style
	// rendering via the shared render helpers. A group is added by editing
	// the descriptor and regenerating — never by hand-writing a command file.
	// Validation is fail-loudly (unknown op/field/helper, verb mismatch), so
	// descriptor drift breaks the build instead of shipping wrong wiring.
	if *polishOutDir != "" || *cmdTestOutDir != "" {
		pd := loadPolishDescriptor(*polishDesc)
		if *polishOutDir != "" {
			writeFile(filepath.Join(*polishOutDir, "zz_generated_polished.go"), genPolished(&spec, pd.Groups))
			fmt.Printf("wrote zz_generated_polished.go (%d groups)\n", len(pd.Groups))
		}
		// The polished commands' tests come from the same descriptor: each
		// `test` block is planned against the operations and the fixture rule
		// table (fail-loudly), then rendered as a data table the integration
		// harness executes. Coverage parity is enforced in gen/main_test.go.
		if *cmdTestOutDir != "" {
			cases := planPolishTests(&spec, pd)
			writeFile(filepath.Join(*cmdTestOutDir, "zz_generated_command_test.go"), genPolishTests(cases))
			fmt.Printf("wrote zz_generated_command_test.go (%d cases)\n", len(cases))
		}
	}

	// Generate the MCP server surface from the same descriptor (issue #206):
	// one consolidated tool per group (the CLI's group), a `method` enum per
	// command (the CLI's subcommand), schemas derived from the same
	// args/params/body bindings, handlers calling client-go and answering
	// JSON. The integration table is planned by planPolishTests — the same
	// plan as the CLI suite — so one descriptor edit extends both surfaces
	// and both suites together. Fail-loudly like every layer.
	if *mcpOutDir != "" || *mcpTestOutDir != "" {
		pd := loadPolishDescriptor(*polishDesc)
		serverSrc, testSrc := genMCP(&spec, pd)
		if *mcpOutDir != "" {
			writeFile(filepath.Join(*mcpOutDir, "zz_generated_mcp.go"), serverSrc)
			fmt.Printf("wrote zz_generated_mcp.go (%d tools)\n", len(pd.Groups))
		}
		if *mcpTestOutDir != "" {
			writeFile(filepath.Join(*mcpTestOutDir, "zz_generated_mcp_test.go"), testSrc)
			fmt.Printf("wrote zz_generated_mcp_test.go (%d cases)\n", len(planPolishTests(&spec, pd)))
		}
	}
}

// loadPolishDescriptor reads gen/polish.json or exits: generation never
// proceeds on a descriptor it cannot parse.
func loadPolishDescriptor(path string) PolishDescriptor {
	raw, err := os.ReadFile(path)
	if err != nil {
		fmt.Fprintf(os.Stderr, "polish descriptor: %v\n", err)
		os.Exit(1)
	}
	var pd PolishDescriptor
	if err := json.Unmarshal(raw, &pd); err != nil {
		fmt.Fprintf(os.Stderr, "polish descriptor: %v\n", err)
		os.Exit(1)
	}
	return pd
}

// ---------- TYPES ----------

func genTypes(spec *SwaggerSpec) string {
	var b strings.Builder
	b.WriteString("// Code generated by api/gen. DO NOT EDIT.\n\npackage forgejo\n\nimport \"time\"\n\n")
	for _, name := range sortedKeys(spec.Defs) {
		s := spec.Defs[name]
		gn := pc(name)
		switch {
		case s.Type == "array" && s.Items != nil:
			b.WriteString(fmt.Sprintf("type %s []%s\n\n", gn, gt(s.Items, spec)))
		case (s.Type == "object" || len(s.Props) > 0) && s.Addl == nil:
			b.WriteString(fmt.Sprintf("type %s struct {\n", gn))
			for _, pn := range sortedKeys(s.Props) {
				ps := s.Props[pn]
				cn := pn
				if len(cn) > 0 && !isAlpha(rune(cn[0])) {
					cn = "X" + strings.TrimLeft(cn, "@#$%^&*")
				}
				f := pc(cn)
				if kw(f) {
					f += "_"
				}
				// Optional date-time fields MUST be pointers: encoding/json never
				// omits a zero time.Time (structs are never "empty"), so a value
				// type serialises "0001-01-01T00:00:00Z" and the server's date
				// guard rejects it (seen live: forgejo 16.0.2 issue comments,
				// 403 unallowed update date). Required stays a value type.
				t := gt(&ps, spec)
				isRequired := false
				for _, r := range s.Required {
					if r == pn {
						isRequired = true
						break
					}
				}
				if t == "time.Time" && !isRequired {
					t = "*time.Time"
				}
				b.WriteString(fmt.Sprintf("\t%s %s `json:\"%s,omitempty\"`\n", f, t, pn))
			}
			b.WriteString("}\n\n")
		case s.Type == "string":
			b.WriteString(fmt.Sprintf("type %s string\n\n", gn))
		case s.Type == "integer" && s.Format == "int64" && gn == "Duration":
			b.WriteString("type Duration time.Duration\n\n")
		case s.Type != "":
			b.WriteString(fmt.Sprintf("type %s %s\n\n", gn, gt(&Schema{Type: s.Type, Format: s.Format}, spec)))
		default:
			b.WriteString(fmt.Sprintf("type %s map[string]interface{}\n\n", gn))
		}
	}
	return b.String()
}

// ---------- SERVICES ----------

type MD struct {
	OpID    string
	Method  string
	Path    string
	Summary string
	Params  []Param
	RetTy   string
	HasRet  bool
	Has204  bool // the spec declares a 204 (empty) success response alongside the return type
}

func groupByService(spec *SwaggerSpec) map[string][]MD {
	svcs := map[string][]MD{}
	for path, methods := range spec.Paths {
		for hm, op := range methods {
			hm = strings.ToUpper(hm)
			if hm == "PARAMETERS" || op.OperationID == "" {
				continue
			}
			rt, hr := resolveRet(&op, spec)
			_, has204 := op.Responses["204"]
			svcs[classify(path)] = append(svcs[classify(path)], MD{
				OpID: op.OperationID, Method: hm, Path: path,
				Summary: op.Summary, Params: op.Parameters, RetTy: rt, HasRet: hr, Has204: has204,
			})
		}
	}
	return svcs
}

func classify(path string) string {
	p := strings.Split(strings.Trim(path, "/"), "/")
	switch p[0] {
	case "repos":
		return "repo"
	case "admin":
		return "admin"
	case "orgs":
		return "org"
	case "users":
		return "user"
	case "notifications":
		return "notify"
	default:
		if strings.HasPrefix(p[0], "activitypub") {
			return "activitypub"
		}
		return "misc"
	}
}

func resolveRet(op *Op, spec *SwaggerSpec) (string, bool) {
	for _, code := range []string{"200", "201"} {
		if r, ok := op.Responses[code]; ok {
			if r.Ref != "" {
				rn := last(r.Ref)
				if rd, ok := spec.Responses[rn]; ok && rd.Schema != nil {
					return dgt(rd.Schema), true
				}
				return "", false
			}
			if r.Schema != nil {
				return dgt(r.Schema), true
			}
		}
	}
	return "", false
}

func dgt(s *Schema) string {
	if s == nil {
		return ""
	}
	if s.Ref != "" {
		return pc(last(s.Ref))
	}
	if s.Type == "array" && s.Items != nil {
		if s.Items.Ref != "" {
			return "[]" + pc(last(s.Items.Ref))
		}
		return "[]" + gt(s.Items, nil)
	}
	if s.Title != "" && len(s.Props) > 0 {
		return pc(s.Title) // an inline titled object, hoisted into the definitions
	}
	return gt(s, nil)
}

func genService(svc string, methods []MD, spec *SwaggerSpec) string {
	sort.Slice(methods, func(i, j int) bool { return methods[i].OpID < methods[j].OpID })
	var b strings.Builder
	b.WriteString("// Code generated by api/gen. DO NOT EDIT.\n\npackage forgejo\n\n")
	b.WriteString("import (\n\t\"bytes\"\n\t\"context\"\n\t\"encoding/json\"\n\t\"fmt\"\n\t\"io\"\n\t\"net/http\"\n\t\"time\"\n)\n\n")
	for _, m := range methods {
		b.WriteString(genMethod(svc, m, spec))
	}
	return b.String()
}

func genMethod(svc string, m MD, spec *SwaggerSpec) string {
	gn := pc(m.OpID)
	ss := pc(svc) + "Service"

	type a struct{ n, t, in, sw string }
	var args []a
	as := ""
	for _, p := range m.Params {
		if p.In == "path" || p.In == "query" || p.In == "body" {
			gt2 := pt(&p, spec)
			ga := cc(p.Name)
			if kw(ga) {
				ga += "_"
			}
			args = append(args, a{ga, gt2, p.In, p.Name})
			as += fmt.Sprintf(", %s %s", ga, gt2)
		}
	}

	var rt, rz string
	if m.HasRet && m.RetTy != "" {
		if strings.HasPrefix(m.RetTy, "[]") {
			rt = m.RetTy
			rz = "nil"
		} else if isPrimitive(m.RetTy) {
			rt = m.RetTy
			rz = zeroVal(m.RetTy)
		} else {
			rt = "*" + m.RetTy
			rz = "nil"
		}
	} else if m.HasRet {
		rt = m.RetTy
		rz = zeroVal(m.RetTy)
	}
	rp := func() string {
		if rt != "" {
			return rz + ", "
		}
		return ""
	}

	pf := m.Path
	for _, a2 := range args {
		if a2.in == "path" {
			v := "%s"
			if a2.t == "int" || a2.t == "int64" {
				v = "%d"
			}
			pf = strings.ReplaceAll(pf, "{"+a2.sw+"}", v)
		}
	}

	var qp, ba []a
	for _, a2 := range args {
		if a2.in == "query" {
			qp = append(qp, a2)
		}
		if a2.in == "body" {
			ba = append(ba, a2)
		}
	}

	sum := m.Summary
	if sum == "" {
		sum = m.OpID
	}
	var b strings.Builder
	b.WriteString(fmt.Sprintf("// %s — %s\n// %s %s\n", gn, sum, m.Method, m.Path))
	b.WriteString(fmt.Sprintf("func (s *%s) %s(ctx context.Context%s) ", ss, gn, as))
	if rt != "" {
		b.WriteString(fmt.Sprintf("(%s, *Response, error)", rt))
	} else {
		b.WriteString("(*Response, error)")
	}
	b.WriteString(" {\n")

	b.WriteString(fmt.Sprintf("\tu := s.client.base.JoinPath(fmt.Sprintf(\"%s\"", eq(pf)))
	for _, a2 := range args {
		if a2.in == "path" {
			b.WriteString(fmt.Sprintf(", %s", a2.n))
		}
	}
	b.WriteString("))\n")

	if len(qp) > 0 {
		b.WriteString("\tqry := u.Query()\n")
		for _, a2 := range qp {
			// Only set non-zero-value optional query params. Slice params
			// serialize as repeated query values — the server reads them via
			// FormStrings (url.Values[key]), never as a joined string, so
			// fmt.Sprintf("%v", slice) ("[a b]") or comma-joining are both
			// rejected. Emit one value per occurrence with qry.Add.
			if strings.HasPrefix(a2.t, "[]") {
				b.WriteString(fmt.Sprintf("\tif %s != nil { for _, v := range %s { qry.Add(%q, fmt.Sprintf(\"%%v\", v)) } }\n", a2.n, a2.n, a2.sw))
				continue
			}
			// Only set non-zero-value optional query params.
			b.WriteString(fmt.Sprintf("\tif %s != %s { qry.Set(%q, fmt.Sprintf(\"%%v\", %s)) }\n", a2.n, zeroForType(a2.t), a2.sw, a2.n))
		}
		b.WriteString("\tu.RawQuery = qry.Encode()\n")
	}

	if len(ba) > 0 {
		b.WriteString(fmt.Sprintf("\tbodyBytes, err := json.Marshal(%s)\n", ba[0].n))
		b.WriteString(fmt.Sprintf("\tif err != nil { return %snil, fmt.Errorf(\"marshal: %%w\", err) }\n", rp()))
		b.WriteString(fmt.Sprintf("\treq, err := http.NewRequestWithContext(ctx, http.Method%s, u.String(), bytes.NewReader(bodyBytes))\n", tc(m.Method)))
		b.WriteString("\treq.Header.Set(\"Content-Type\", \"application/json\")\n")
	} else {
		b.WriteString(fmt.Sprintf("\treq, err := http.NewRequestWithContext(ctx, http.Method%s, u.String(), nil)\n", tc(m.Method)))
	}
	b.WriteString(fmt.Sprintf("\tif err != nil { return %snil, fmt.Errorf(\"request: %%w\", err) }\n\n", rp()))
	b.WriteString("\tresp, err := s.client.client.Do(req)\n")
	b.WriteString(fmt.Sprintf("\tif err != nil { return %snil, fmt.Errorf(\"do: %%w\", err) }\n", rp()))
	b.WriteString("\tdefer resp.Body.Close()\n\n")
	b.WriteString(fmt.Sprintf("\tif resp.StatusCode >= 400 { return %snil, handleError(resp) }\n\n", rp()))

	// #114: an operation whose spec declares a 204 alongside an object/array
	// success response (e.g. DispatchWorkflow's return_run_info=false) gets a
	// no-content short-circuit — decoding an empty body EOF-errors otherwise.
	if m.Has204 && m.HasRet && m.RetTy != "" {
		b.WriteString(fmt.Sprintf("\tif resp.StatusCode == http.StatusNoContent { return %s&Response{Response: resp}, nil }\n", rp()))
	}

	if m.HasRet && m.RetTy != "" {
		// "[]byte" is a byte string, not a slice of results: it must be read
		// raw — a JSON decode of file content fails on the first non-JSON
		// byte (the raw-file commands were broken until the generated parity
		// tests exercised them against a real file).
		if m.RetTy == "string" || m.RetTy == "[]byte" {
			b.WriteString("\trawBody, err := io.ReadAll(resp.Body)\n")
			b.WriteString(fmt.Sprintf("\tif err != nil { return %snil, fmt.Errorf(\"read: %%w\", err) }\n", rp()))
			if m.RetTy == "string" {
				b.WriteString("\treturn string(rawBody), &Response{Response: resp}, nil\n")
			} else {
				b.WriteString("\treturn rawBody, &Response{Response: resp}, nil\n")
			}
		} else if strings.HasPrefix(m.RetTy, "[]") {
			b.WriteString(fmt.Sprintf("\tvar result %s\n", rt))
			b.WriteString(fmt.Sprintf("\tif err := json.NewDecoder(resp.Body).Decode(&result); err != nil { return %snil, fmt.Errorf(\"decode: %%w\", err) }\n", rp()))
			b.WriteString("\treturn result, &Response{Response: resp}, nil\n")
		} else if isPrimitive(m.RetTy) {
			// primitive non-string: decode into the value directly, return without pointer
			b.WriteString(fmt.Sprintf("\tvar result %s\n", m.RetTy))
			b.WriteString(fmt.Sprintf("\tif err := json.NewDecoder(resp.Body).Decode(&result); err != nil { return %s nil, fmt.Errorf(\"decode: %%w\", err) }\n", rp()))
			b.WriteString("\treturn result, &Response{Response: resp}, nil\n")
		} else {
			b.WriteString(fmt.Sprintf("\tvar result %s\n", m.RetTy))
			b.WriteString(fmt.Sprintf("\tif err := json.NewDecoder(resp.Body).Decode(&result); err != nil { return %s nil, fmt.Errorf(\"decode: %%w\", err) }\n", rp()))
			b.WriteString("\treturn &result, &Response{Response: resp}, nil\n")
		}
	} else {
		b.WriteString("\treturn &Response{Response: resp}, nil\n")
	}
	_ = rz
	b.WriteString("}\n\n")
	return b.String()
}

// hoistInlineObjects promotes every inline titled object in an operation's
// response schema (e.g. UserSearchResults: {data: [User], ok}) into the
// definitions, so the SDK gets a real type instead of interface{}. A title
// that collides with a differently shaped definition is refused loudly.
func hoistInlineObjects(spec *SwaggerSpec) {
	for _, ops := range spec.Paths {
		for _, op := range ops {
			for _, r := range op.Responses {
				s := r.Schema
				if s == nil || s.Ref != "" || s.Title == "" || s.Type != "object" || len(s.Props) == 0 {
					continue
				}
				if existing, ok := spec.Defs[s.Title]; ok {
					x, _ := json.Marshal(existing.Props)
					y, _ := json.Marshal(s.Props)
					if string(x) != string(y) {
						fmt.Fprintf(os.Stderr, "gen: inline response object %q differs from the definition of the same name\n", s.Title)
						os.Exit(1)
					}
					continue
				}
				spec.Defs[s.Title] = *s
			}
		}
	}
}

// dereferenceAliasDefs resolves definitions that are a bare "$ref" — the
// stripped spec emits that form when upstream declares `type Options Base`
// (observed: v18 refactored CreatePullReviewCommentOptions into exactly
// that). Every def-resolution site in the generator wants concrete props;
// chasing the ref here once (depth-capped, cycle-refused) keeps all of them
// honest without each site knowing the alias exists.
func dereferenceAliasDefs(spec *SwaggerSpec) {
	for depth := 0; depth < 8; depth++ {
		changed := false
		for name, d := range spec.Defs {
			if d.Ref == "" || len(d.Props) != 0 || d.Type != "" {
				continue
			}
			target, ok := spec.Defs[last(d.Ref)]
			if !ok {
				polishFatal("definition %q is a bare $ref to unknown definition %q", name, last(d.Ref))
			}
			if target.Ref != "" && len(target.Props) == 0 {
				changed = true // chase the chain next round
				continue
			}
			spec.Defs[name] = target
			changed = true
		}
		if !changed {
			return
		}
	}
	polishFatal("definition $ref chain deeper than 8 — refusing to guess")
}

// ---------- HELPERS ----------

var refRe = regexp.MustCompile(`#/definitions/(.+)`)

func gt(s *Schema, spec *SwaggerSpec) string {
	if s == nil {
		return "interface{}"
	}
	if s.Ref != "" {
		m := refRe.FindStringSubmatch(s.Ref)
		if len(m) > 1 {
			return "*" + pc(m[1])
		}
		return "interface{}"
	}
	switch s.Type {
	case "string":
		if s.Format == "date-time" {
			return "time.Time"
		}
		return "string"
	case "integer":
		if s.Format == "int64" {
			return "int64"
		}
		return "int"
	case "number":
		return "float64"
	case "boolean":
		return "bool"
	case "array":
		if s.Items != nil {
			return "[]" + gt(s.Items, spec)
		}
		return "[]interface{}"
	case "object":
		if s.Addl != nil {
			return "map[string]" + gt(s.Addl, spec)
		}
		return "interface{}"
	case "file":
		return "[]byte"
	default:
		return "interface{}"
	}
}
func pt(p *Param, spec *SwaggerSpec) string {
	if p.Schema != nil {
		return gt(p.Schema, spec)
	}
	return gt(&Schema{Type: p.Type, Format: p.Format}, spec)
}
func pc(s string) string {
	s = strings.ReplaceAll(s, "_", " ")
	s = strings.ReplaceAll(s, "-", " ")
	ws := strings.Fields(s)
	for i, w := range ws {
		if len(w) > 0 {
			ws[i] = strings.ToUpper(w[:1]) + w[1:]
		}
	}
	return strings.Join(ws, "")
}
func cc(s string) string {
	p := pc(s)
	if len(p) > 0 {
		return strings.ToLower(p[:1]) + p[1:]
	}
	return p
}
func tc(s string) string {
	if len(s) > 0 {
		return strings.ToUpper(s[:1]) + strings.ToLower(s[1:])
	}
	return s
}
func eq(s string) string     { return strings.ReplaceAll(s, `"`, `\"`) }
func last(ref string) string { ps := strings.Split(ref, "/"); return ps[len(ps)-1] }
func sortedKeys[V any](m map[string]V) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}
func isAlpha(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')
}

var kws = map[string]bool{"type": true, "range": true, "func": true, "map": true, "chan": true, "interface": true, "struct": true, "go": true, "select": true, "case": true, "default": true, "for": true, "break": true, "continue": true, "if": true, "else": true, "return": true, "switch": true, "var": true, "const": true, "import": true, "package": true, "defer": true, "goto": true, "fallthrough": true}

func kw(s string) bool { return kws[strings.ToLower(s)] }
func writeFile(path, content string) {
	// Post-process: only keep imports that are actually used.
	content = stripUnusedImports(content)
	os.WriteFile(path, []byte(content), 0644)
}

// giteaAPIVersion extracts the Gitea REST API compatibility version from a
// Forgejo info.version string of the form "16.0.0-dev-507-<sha>+gitea-1.22.0".
// It is the API "major" clients track (analogous to kubectl's client API
// version). Falls back to the raw version when the suffix is absent.
func giteaAPIVersion(v string) string {
	if i := strings.LastIndex(v, "+gitea-"); i >= 0 {
		return v[i+len("+gitea-"):]
	}
	return v
}

// genSpecVersion emits constants recording which Forgejo swagger spec the SDK
// was generated from, so the CLI can report client/server API versions like
// `kubectl version` (ADR: the SDK declares the API it maps).
func genSpecVersion(spec *SwaggerSpec) string {
	title := spec.Info.Title
	if title == "" {
		title = "Forgejo API"
	}
	version := spec.Info.Version
	api := giteaAPIVersion(version)
	var b strings.Builder
	b.WriteString("// Code generated by api/gen; DO NOT EDIT.\n\n")
	b.WriteString("package forgejo\n\n")
	b.WriteString("// Spec metadata recording the exact Forgejo swagger spec this SDK was\n")
	b.WriteString("// generated from. The CLI reports SpecAPIVersion as its client API level\n")
	b.WriteString("// (like kubectl's client version) and queries the live server's /version\n")
	b.WriteString("// for the server side.\n\n")
	fmt.Fprintf(&b, "const SpecTitle = %q\n\n", title)
	fmt.Fprintf(&b, "// SpecVersion is info.version of the swagger.json the SDK was generated from\n")
	fmt.Fprintf(&b, "// (full Forgejo application version, including build metadata).\n")
	fmt.Fprintf(&b, "const SpecVersion = %q\n\n", version)
	fmt.Fprintf(&b, "// SpecAPIVersion is the Gitea REST API compatibility version derived from\n")
	fmt.Fprintf(&b, "// SpecVersion (the +gitea-<v> suffix). This is the API level the SDK maps.\n")
	fmt.Fprintf(&b, "const SpecAPIVersion = %q\n", api)
	return b.String()
}

func isPrimitive(t string) bool {
	switch t {
	case "string", "int", "int64", "float64", "bool", "[]byte":
		return true
	}
	return false
}
func zeroVal(t string) string {
	switch t {
	case "string":
		return `""`
	case "time.Time":
		return "(time.Time{})"
	case "int", "int64", "float64":
		return "0"
	case "bool":
		return "false"
	case "[]byte":
		return "nil"
	default:
		return "nil"
	}
}

// stripUnusedImports removes import lines for packages not referenced in the
// generated code. Replaces goimports — the generator produces clean, compilable
// output without external tools (critical for the CronJob environment).
func stripUnusedImports(content string) string {
	lines := strings.Split(content, "\n")

	inImport := false
	var result []string
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "import (" {
			inImport = true
			result = append(result, line)
			continue
		}
		if inImport && trimmed == ")" {
			inImport = false
			result = append(result, line)
			continue
		}
		if inImport {
			if strings.HasPrefix(trimmed, "_") || strings.HasPrefix(trimmed, ".") {
				result = append(result, line)
				continue
			}
			var pkgName string
			fields := strings.Fields(trimmed)
			if len(fields) >= 2 {
				pkgName = fields[0]
			} else {
				pkgName = last(strings.Trim(trimmed, "\""))
			}
			if strings.Contains(content, pkgName+".") {
				result = append(result, line)
			}
			continue
		}
		result = append(result, line)
	}
	return strings.Join(result, "\n")
}

func zeroForType(t string) string {
	switch t {
	case "int", "int64":
		return "0"
	case "float64":
		return "0"
	case "bool":
		return "false"
	case "string":
		return `""`
	case "time.Time":
		return "(time.Time{})"
	default:
		if strings.HasPrefix(t, "[]") {
			return "nil"
		}
		if strings.HasPrefix(t, "*") {
			return "nil"
		}
		return "nil"
	}
}

// ---------- CLI COMMAND GENERATION ----------
//
// Generates thin Cobra command stubs for every SDK method, registered under
// `fj api <service> <method>`. Each command:
//   - defines flags for path/query parameters
//   - builds and calls the SDK method
//   - prints the result as JSON
//
// This auto-extends the CLI when upstream adds new API endpoints — no
// hand-written command is needed for raw API access. Polished UX commands
// (with human-readable output, aliases, help) stay hand-written at the top
// level, exactly like kubectl's hand-written commands vs raw client-go calls.

func genCLICommands(spec *SwaggerSpec) string {
	services := groupByService(spec)

	var b strings.Builder
	b.WriteString("// Code generated by api/gen; DO NOT EDIT.\n\n")
	b.WriteString("package cmd\n\n")
	b.WriteString("import (\n")
	b.WriteString("\t\"context\"\n")
	b.WriteString("\t\"encoding/json\"\n")
	b.WriteString("\t\"fmt\"\n")
	b.WriteString("\t\"strconv\"\n")
	b.WriteString("\t\"strings\"\n")
	b.WriteString("\t\"time\"\n")
	b.WriteString("\n")
	b.WriteString("\tforgejo \"forgejo.org/client-go\"\n")
	b.WriteString("\t\"github.com/spf13/cobra\"\n")
	b.WriteString(")\n\n")
	b.WriteString("// parseTime converts a string flag to time.Time (RFC3339).\n")
	b.WriteString("func parseTime(s string) time.Time {\n")
	b.WriteString("\tif s == \"\" { return time.Time{} }\n")
	b.WriteString("\tt, _ := time.Parse(time.RFC3339, s)\n")
	b.WriteString("\treturn t\n")
	b.WriteString("}\n\n")
	b.WriteString("// parseStringSlice converts a comma-separated string to []interface{}.\n")
	b.WriteString("func parseStringSlice(s string) []interface{} {\n")
	b.WriteString("\tif s == \"\" { return nil }\n")
	b.WriteString("\tparts := strings.Split(s, \",\")\n")
	b.WriteString("\tres := make([]interface{}, len(parts))\n")
	b.WriteString("\tfor i, p := range parts { res[i] = p }\n")
	b.WriteString("\treturn res\n")
	b.WriteString("}\n\n")

	// Generate the parent command that registers all sub-services.
	b.WriteString("// NewGeneratedAPICmd creates the `fj api` command tree with one subcommand\n")
	b.WriteString("// per SDK method. Auto-generated from the swagger spec.\n")
	b.WriteString("func NewGeneratedAPICmd() *cobra.Command {\n")
	b.WriteString("\tcmd := &cobra.Command{\n")
	b.WriteString("\t\tUse: \"api\",\n")
	b.WriteString("\t\tShort: \"Raw API access (auto-generated from swagger spec)\",\n")
	b.WriteString("\t\tLong: `Raw API access to every Forgejo REST endpoint. Each subcommand\ncorresponds to an SDK method generated from the swagger spec. For polished\ncommands with human-readable output, use the top-level commands (issue, pr,\nactions, etc.) instead.`,\n")
	b.WriteString("\t}\n")

	// Sort services for deterministic output
	svcNames := make([]string, 0, len(services))
	for svc := range services {
		svcNames = append(svcNames, svc)
	}
	sort.Strings(svcNames)

	for _, svc := range svcNames {
		methods := services[svc]
		sort.Slice(methods, func(i, j int) bool { return methods[i].OpID < methods[j].OpID })

		b.WriteString(fmt.Sprintf("\t{ // service: %s\n", svc))
		b.WriteString(fmt.Sprintf("\t\tsvcCmd := &cobra.Command{Use: %q, Short: %q}\n", svc, svc+" service (auto-generated)"))
		for _, m := range methods {
			b.WriteString(genCLISubcommand(svc, m, spec))
		}
		b.WriteString("\t\tcmd.AddCommand(svcCmd)\n")
		b.WriteString("\t}\n")
	}

	b.WriteString("\treturn cmd\n")
	b.WriteString("}\n")
	return b.String()
}

// serviceField maps a classify() service name to the actual Client struct field.
// Most are just pc(svc), but some differ (e.g. activitypub → ActivityPub).
func serviceField(svc string) string {
	switch svc {
	case "activitypub":
		return "ActivityPub"
	case "repo":
		return "Repo"
	case "admin":
		return "Admin"
	case "org":
		return "Org"
	case "user":
		return "User"
	case "notify":
		return "Notify"
	case "misc":
		return "Misc"
	default:
		return pc(svc)
	}
}

// genCLISubcommand generates one cobra.Command for a single SDK method.
func genCLISubcommand(svc string, m MD, spec *SwaggerSpec) string {
	cmdName := cmdNameFor(svc, m.OpID)
	methodName := pc(m.OpID)
	svcFld := serviceField(svc)
	varname := sanitizeVar(m.OpID) // unique var prefix per method

	// Separate params by type
	type cliParam struct {
		flagName  string
		shorthand string
		goName    string
		goType    string
		required  bool
		isBody    bool
		// bodyDef: when the body param refs a definition, its name — lets the
		// emitter detect option structs with a required string `body` property
		// and accept plain text for them (r130).
		bodyDef string
	}
	var pathParams, queryParams, bodyParams []cliParam
	for _, p := range m.Params {
		if p.In == "path" || p.In == "query" || p.In == "body" {
			cp := cliParam{
				flagName: dashCase(p.Name),
				goName:   cc(p.Name),
				goType:   pt(&p, spec),
				required: p.In == "path",
				isBody:   p.In == "body",
				// The repo path param takes the global -r shorthand. Without it the
				// local --repo shadowed the persistent -r and `-r owner/name` died at
				// parsing ("unknown shorthand flag: 'r'") on every generated command,
				// while every polished command accepted it (#178). With the shorthand
				// the value lands on the local flag and cmd.adoptRepoFlag splits it
				// into owner+repo before cobra validates required flags.
				shorthand: shorthandFor(p),
			}
			if p.In == "body" && p.Schema != nil && p.Schema.Ref != "" {
				cp.bodyDef = strings.TrimPrefix(p.Schema.Ref, "#/definitions/")
			}
			if cp.isBody {
				bodyParams = append(bodyParams, cp)
			} else if p.In == "query" {
				queryParams = append(queryParams, cp)
			} else {
				pathParams = append(pathParams, cp)
			}
		}
	}

	var b strings.Builder
	b.WriteString(fmt.Sprintf("\t\t{ // %s %s -> %s.%s\n", m.Method, m.Path, svcFld, methodName))
	b.WriteString(fmt.Sprintf("\t\tmc := &cobra.Command{Use: %q, Short: %q}\n", cmdName, eqStr(m.Summary)))

	// Add flags
	for _, cp := range append(append(pathParams, queryParams...), bodyParams...) {
		flag := fmt.Sprintf("%s_%s", varname, cp.goName)
		// time.Time params use a string flag, converted at call site
		isTime := cp.goType == "time.Time"
		if isTime {
			b.WriteString(fmt.Sprintf("\t\tvar %s string\n", flag))
			b.WriteString(fmt.Sprintf("\t\tmc.Flags().StringVar(&%s, %q, \"\", %q)\n", flag, cp.flagName, cp.flagName))
		} else if cp.goType == "int" || cp.goType == "int64" {
			if cp.goType == "int" {
				b.WriteString(fmt.Sprintf("\t\tvar %s int\n", flag))
				b.WriteString(fmt.Sprintf("\t\tmc.Flags().IntVar(&%s, %q, 0, %q)\n", flag, cp.flagName, cp.flagName))
			} else {
				b.WriteString(fmt.Sprintf("\t\tvar %s int64\n", flag))
				b.WriteString(fmt.Sprintf("\t\tmc.Flags().Int64Var(&%s, %q, 0, %q)\n", flag, cp.flagName, cp.flagName))
			}
		} else if cp.goType == "[]interface{}" || strings.HasPrefix(cp.goType, "[]") {
			b.WriteString(fmt.Sprintf("\t\tvar %s string\n", flag))
			b.WriteString(fmt.Sprintf("\t\tmc.Flags().StringVar(&%s, %q, \"\", %q+\" (comma-separated)\")\n", flag, cp.flagName, cp.flagName))
		} else if cp.goType == "bool" {
			b.WriteString(fmt.Sprintf("\t\tvar %s bool\n", flag))
			b.WriteString(fmt.Sprintf("\t\tmc.Flags().BoolVar(&%s, %q, false, %q)\n", flag, cp.flagName, cp.flagName))
		} else {
			// A shorthand is only ever needed for the repo param (a string); the
			// other kinds keep the plain registration they have always had.
			b.WriteString(fmt.Sprintf("\t\tvar %s string\n", flag))
			if cp.shorthand != "" {
				b.WriteString(fmt.Sprintf("\t\tmc.Flags().StringVarP(&%s, %q, %q, \"\", %q)\n", flag, cp.flagName, cp.shorthand, cp.flagName))
			} else {
				b.WriteString(fmt.Sprintf("\t\tmc.Flags().StringVar(&%s, %q, \"\", %q)\n", flag, cp.flagName, cp.flagName))
			}
		}
	}

	// RunE
	b.WriteString("\t\tmc.RunE = func(cmd *cobra.Command, args []string) error {\n")
	b.WriteString("\t\t\tcli, e := resolveHostClient(cmd, \"\")\n")
	b.WriteString("\t\t\tif e != nil { return e }\n")

	// Body params need unmarshalling
	var callArgs []string
	for _, cp := range pathParams {
		if cp.goType == "time.Time" {
			callArgs = append(callArgs, fmt.Sprintf("parseTime(%s_%s)", varname, cp.goName))
		} else {
			callArgs = append(callArgs, fmt.Sprintf("%s_%s", varname, cp.goName))
		}
	}
	for _, cp := range queryParams {
		if cp.goType == "time.Time" {
			callArgs = append(callArgs, fmt.Sprintf("parseTime(%s_%s)", varname, cp.goName))
		} else if strings.HasPrefix(cp.goType, "[]") {
			callArgs = append(callArgs, fmt.Sprintf("parseStringSlice(%s_%s)", varname, cp.goName))
		} else {
			callArgs = append(callArgs, fmt.Sprintf("%s_%s", varname, cp.goName))
		}
	}
	for _, cp := range bodyParams {
		bt := strings.TrimPrefix(cp.goType, "*")
		if !isPrimitive(bt) && bt != "interface{}" {
			bt = "forgejo." + bt
		}
		b.WriteString(fmt.Sprintf("\t\t\tvar bodyVal %s\n", bt))
		// r130: the decode error MUST surface — a swallowed Unmarshal left the
		// struct zero and the server answered a cryptic 422 ("Body: Required").
		// For option structs whose schema carries a string `body` property
		// (comments, issues, releases), plain text is accepted and wrapped into
		// that field — the overwhelmingly common payload is markdown prose, not
		// a JSON object; full JSON objects keep working unchanged.
		def, hasDef := spec.Defs[cp.bodyDef]
		bodyStringProp := hasDef && func() bool {
			p, ok := def.Props["body"]
			return ok && p.Type == "string"
		}()
		if bodyStringProp {
			b.WriteString(fmt.Sprintf("\t\t\tif e := json.Unmarshal([]byte(%s_%s), &bodyVal); e != nil {\n", varname, cp.goName))
			b.WriteString(fmt.Sprintf("\t\t\t\tw, werr := json.Marshal(map[string]string{\"body\": %s_%s})\n", varname, cp.goName))
			b.WriteString("\t\t\t\tif werr != nil {\n")
			b.WriteString("\t\t\t\t\treturn werr\n")
			b.WriteString("\t\t\t\t}\n")
			b.WriteString("\t\t\t\tif e2 := json.Unmarshal(w, &bodyVal); e2 != nil {\n")
			b.WriteString(fmt.Sprintf("\t\t\t\t\treturn fmt.Errorf(\"flag --%s: not a JSON object for %s and not plain text (%%v / %%v)\", e, e2)\n", cp.flagName, bt))
			b.WriteString("\t\t\t\t}\n")
			b.WriteString("\t\t\t}\n")
		} else {
			b.WriteString(fmt.Sprintf("\t\t\tif e := json.Unmarshal([]byte(%s_%s), &bodyVal); e != nil {\n", varname, cp.goName))
			b.WriteString(fmt.Sprintf("\t\t\t\treturn fmt.Errorf(\"flag --%s: expected a JSON object for %s: %%w\", e)\n", cp.flagName, bt))
			b.WriteString("\t\t\t}\n")
		}
		// Primitive body types (string) are passed by value, not pointer
		if isPrimitive(bt) && !strings.HasPrefix(bt, "[]") {
			callArgs = append(callArgs, "bodyVal")
		} else {
			callArgs = append(callArgs, "&bodyVal")
		}
	}

	callStr := fmt.Sprintf("cli.%s.%s(context.Background()", svcFld, methodName)
	if len(callArgs) > 0 {
		callStr += ", " + strings.Join(callArgs, ", ")
	}
	callStr += ")"

	if m.HasRet && m.RetTy != "" {
		b.WriteString(fmt.Sprintf("\t\t\tres, _, err := %s\n", callStr))
	} else {
		b.WriteString(fmt.Sprintf("\t\t\t_, err := %s\n", callStr))
	}
	b.WriteString("\t\t\tif err != nil { return err }\n")
	if m.HasRet && m.RetTy != "" {
		// Only nil-check pointer/slice return types (primitives can't be nil)
		if strings.HasPrefix(m.RetTy, "*") || strings.HasPrefix(m.RetTy, "[]") {
			b.WriteString("\t\t\tif res != nil {\n")
			b.WriteString("\t\t\t\tj, _ := json.MarshalIndent(res, \"\", \"  \")\n")
			b.WriteString("\t\t\t\tfmt.Println(string(j))\n")
			b.WriteString("\t\t\t}\n")
		} else {
			b.WriteString("\t\t\tj, _ := json.MarshalIndent(res, \"\", \"  \")\n")
			b.WriteString("\t\t\tfmt.Println(string(j))\n")
		}
	}
	b.WriteString("\t\t\treturn nil\n")
	b.WriteString("\t\t}\n")

	// Mark required flags
	for _, cp := range pathParams {
		b.WriteString(fmt.Sprintf("\t\t_ = mc.MarkFlagRequired(%q)\n", cp.flagName))
	}

	b.WriteString("\t\tsvcCmd.AddCommand(mc)\n")
	b.WriteString("\t\t}\n")

	return b.String()
}

// shorthandFor gives the generated tree the repo shorthand the polished surface
// already has. Only a `repo` path param qualifies: without the shorthand the
// command's own --repo shadows the persistent -r, so `-r owner/name` is rejected
// at parsing on every generated command while every polished command accepts it
// (#178). No other param needs a shorthand.
func shorthandFor(p Param) string {
	// repo only: the shorthand works by SHADOWING the persistent -r (same
	// flag name). upstream's reponame spelling cannot shadow — a different
	// name would collide with the inherited r — so those commands are fed
	// from the persistent -r through adoptRepoFlag instead.
	if p.In == "path" && p.Name == "repo" {
		return "r"
	}
	return ""
}

// dashCase converts camelCase or snake_case to kebab-case for CLI flags/commands.
func dashCase(s string) string {
	var b strings.Builder
	for i, r := range s {
		if i > 0 && r >= 'A' && r <= 'Z' {
			b.WriteByte('-')
		}
		if r == '_' {
			b.WriteByte('-')
		} else {
			b.WriteString(strings.ToLower(string(r)))
		}
	}
	return b.String()
}

// cmdNameFor derives the CLI command name from a swagger operationId, stripping a
// redundant leading service prefix. Forgejo's swagger operationIds are
// inconsistent — some carry the service word (repoGetWikiPages, repoCreateBranch)
// while others don't (issueCreateMilestone, acceptRepoTransfer). Without this,
// 159 of 265 commands under `fj api repo` are redundantly prefixed `repo-…`, so a
// user/agent typing `fj api repo get` / `wiki-pages` hits an unknown subcommand
// (cobra then reports the next flag as "unknown flag") with empty stdout.
// Stripping makes every command name guessable: get, create-branch,
// get-wiki-pages, issue-create-milestone. Collision-free (verified at generation).
func cmdNameFor(svc, opID string) string {
	return strings.TrimPrefix(dashCase(opID), dashCase(svc)+"-")
}

// eqStr escapes a string for use as a Go string literal.
func eqStr(s string) string {
	if s == "" {
		return ""
	}
	return strings.ReplaceAll(s, `"`, `\\\"`)
}

// sanitizeVar converts an operation ID to a safe Go identifier prefix (lowercase
// alphanumeric, guaranteed unique since operation IDs are unique).
func sanitizeVar(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// ---------- INTEGRATION TEST GENERATION ----------
//
// One test per SDK method — planned as data, rendered as one apiCase literal
// per operation into zz_generated_integration_test.go. The harness
// (fj/tests/integration/api_case_test.go) runs each case twice against a live
// Forgejo: the generated `fj api <service> <cmd>` and a raw HTTP request built
// from the SAME literal (method, path values, query, body). It asserts the
// CLI is a transparent pipe — identical status, valid JSON of the same
// top-level kind on 2xx, never a client-side error (flag typing, URL
// building, decoding). That is strict without predicting what the server
// answers, and it is what makes every operation testable.
//
// Path values come from the fixture graph (fj/tests/integration/
// fixtures_test.go): the rule table below maps each path param — keyed by the
// static segment before it, plus a path substring where the same (segment,
// param) pair names different entities — to a field of the fixture set and
// the entity the seed must create. An operation whose path params are ALL
// mapped is "seeded": its success path must be reachable, so a seeded GET
// must answer 200 (fixture rot or an API change fails loudly instead of
// degrading every case to "404 == 404"). Unmapped params leave the op on the
// parity tier: whatever the server answers, both sides must agree.
//
// Mutating methods (POST/PUT/PATCH/DELETE) get a fresh fixture clone per side
// so raw and CLI start from identical state — a merge, a delete or a create
// answers the same twice. Synthesized string placeholders ("fj-test") are made
// unique per side by the harness so a create never collides with its twin.
//
// Body params are synthesized from the schema's REQUIRED properties only
// (typed placeholders, first enum value, nested object refs recursed). The
// goal is a well-formed request that reaches the handler, not a valid payload:
// a 422 both sides agree on is a pass; a 422 only one side sees is a bug.
// Query params are sent only when the spec marks them required.

// fxRule maps one path param to a fixture field. Rules are matched in order;
// the first rule whose parent segment, param name and (optional) path
// substring match wins — put the more specific (where-bearing) rule first.
// parent is the static path segment immediately before {param}, or "{}" when
// that segment is itself a parameter.
type fxRule struct {
	parent, param string
	field         string // fixtureSet field (fj/tests/integration/fixtures_test.go)
	need          string // fxNeeds constant the seed must create ("" = constant field)
	where         string // path must contain this substring (disambiguation)
}

var fxRules = []fxRule{
	// ── namespaces ──────────────────────────────────────────────────────
	{"repos", "owner", "Owner", "", ""},
	{"repos", "username", "Owner", "", ""}, // upstream's alias spelling (v18 project paths)
	{"repos", "template_owner", "Owner", "", ""},
	{"unadopted", "owner", "Owner", "", ""},
	{"starred", "owner", "Owner", "fxStarring", ""},
	{"repos", "repo", "OrgRepo", "fxOrgRepo", "/orgs/"},
	{"{}", "repo", "OrgRepo", "fxOrgRepo", "/teams/"},
	{"{}", "repo", "Repo", "fxStarring", "/starred/"},
	// every /repos/{owner}/{repo}/… path: the segment before {repo} is {owner}
	{"{}", "repo", "Repo", "fxRepo", ""},
	{"{}", "reponame", "Repo", "fxRepo", ""}, // upstream's alias spelling (v18 project paths)
	{"{}", "template_repo", "Repo", "fxRepo", "/generate"},
	{"repos", "org", "Org", "fxOrg", "/teams/"},
	{"orgs", "org", "Org", "fxOrg", ""},
	{"org", "org", "Org", "fxOrg", ""},
	{"users", "username", "User", "fxUser", ""},
	{"block", "username", "User", "fxUser", ""},
	{"unblock", "username", "User", "fxUser", ""},
	{"repositories", "id", "RepoID", "fxRepo", ""},

	// ── repo-scoped entities ────────────────────────────────────────────
	{"issues", "index", "IssueIndex", "fxIssue", ""},
	{"pulls", "index", "PullIndex", "fxPull", ""},
	{"index", "index", "RunIndex", "fxWorkflow", "/actions/runs/index/"},
	{"comments", "id", "ReviewCommentID", "fxReviewComment", "/pulls/"},
	{"times", "id", "TimeID", "fxTime", ""},
	{"comments", "comment", "ReviewCommentID", "fxReviewComment", ""},
	// /issues/{index}/times/{id} also contains /issues/ — the time rule comes first.
	{"{}", "id", "CommentID", "fxComment", "/issues/"},
	{"comments", "id", "CommentID", "fxComment", ""},
	{"reviews", "id", "ReviewID", "fxReview", ""},
	{"assets", "attachment_id", "IssueAssetID", "fxIssueAsset", "/issues/{index}/assets/"},
	{"assets", "attachment_id", "CommentAssetID", "fxCommentAsset", "/comments/{id}/assets/"},
	{"assets", "attachment_id", "AssetID", "fxAsset", "/releases/{id}/assets/"},
	{"releases", "id", "ReleaseID", "fxRelease", ""},
	{"runs", "run_id", "RunID", "fxWorkflow", ""},
	{"jobs", "job_id", "JobID", "fxWorkflow", ""},
	{"workflows", "workflowfilename", "WorkflowFile", "fxWorkflow", ""},
	{"labels", "id", "OrgLabelID", "fxOrgLabel", "/orgs/"},
	{"labels", "id", "LabelID", "fxLabel", ""},
	{"labels", "identifier", "LabelID", "fxLabel", "/issues/"},
	{"milestones", "id", "MilestoneID", "fxMilestone", ""},
	{"projects", "project_id", "ProjectID", "fxProject", ""},
	{"hooks", "id", "OrgHookID", "fxOrgHook", "/orgs/"},
	{"hooks", "id", "AdminHookID", "fxAdminHook", "/admin/"},
	{"hooks", "id", "UserHookID", "fxSelfHook", "/user/"},
	{"hooks", "id", "HookID", "fxHook", ""},
	{"keys", "id", "DeployKeyID", "fxDeployKey", "/repos/"},
	{"keys", "id", "UserSSHKeyID", "fxUserKey", "/admin/"},
	{"keys", "id", "SSHKeyID", "fxSelfKey", "/user/"},
	{"teams", "id", "TeamID", "fxTeamRepo", "/teams/{id}/repos/"},
	{"teams", "id", "TeamID", "fxTeam", ""},
	{"variables", "variablename", "OrgVariable", "fxOrgVariable", "/orgs/"},
	{"variables", "variablename", "UserVariable", "fxSelfVariable", "/user/"},
	{"variables", "variablename", "Variable", "fxVariable", ""},
	{"secrets", "secretname", "OrgSecret", "fxOrgSecret", "/orgs/"},
	{"secrets", "secretname", "UserSecret", "fxSelfSecret", "/user/"},
	{"secrets", "secretname", "Secret", "fxSecret", ""},
	{"collaborators", "collaborator", "Member", "fxCollab", ""},
	{"members", "username", "Member", "fxMember", ""},
	{"public_members", "username", "Member", "fxMember", ""},
	{"following", "username", "Member", "fxFollowing", "/user/"},
	{"following", "username", "Member", "", ""},
	{"following", "target", "Member", "", ""},
	{"subscriptions", "user", "Member", "", ""},
	{"times", "user", "Owner", "", ""},
	{"contents", "filepath", "Filepath", "", ""},
	{"editorconfig", "filepath", "EditorConfigPath", "", ""},
	{"media", "filepath", "Filepath", "", ""},
	{"raw", "filepath", "Filepath", "", ""},
	{"tags", "tag", "Tag", "fxRelease", ""},
	{"tag_protections", "id", "TagProtID", "fxTagProtection", ""},
	{"branch_protections", "name", "BPRule", "fxBranchProtection", ""},
	{"branches", "branch", "Branch", "", ""},
	{"sync_fork", "branch", "Branch", "", ""},
	{"commits", "sha", "SHA", "", ""},
	{"statuses", "sha", "SHA", "fxStatus", ""},
	{"notes", "sha", "SHA", "fxNote", ""},
	{"trees", "sha", "SHA", "", ""},
	{"blobs", "sha", "BlobSHA", "fxBlob", ""},
	{"oauth2", "id", "OAuthAppID", "fxSelfOAuth", ""},
	{"page", "pageName", "WikiPage", "fxWiki", ""},
	{"revisions", "pageName", "WikiPage", "fxWiki", ""},
	{"topics", "topic", "Topic", "fxTopic", ""},
	{"pin", "position", "Position", "", ""},
	{"archive", "archive", "Archive", "", ""},
	{"compare", "basehead", "BaseHead", "fxPull", ""},
	{"refs", "ref", "RefPath", "", ""},
	{"commits", "ref", "Branch", "", ""},
	{"pulls", "base", "Branch", "", ""},
	{"{}", "head", "PRBranch", "fxPull", "/pulls/"},
	{"pulls", "diffType", "DiffType", "", ""},
	{"commits", "diffType", "DiffType", "", ""},
	{"licenses", "name", "License", "", ""},
}

// fxNeed constants — mirrored by the harness (fixtures_test.go). The generated
// literal spells them as Go identifiers, so a name that drifts fails the build.
var fxNeedNames = []string{
	"fxRepo", "fxIssue", "fxComment", "fxIssueAsset", "fxCommentAsset", "fxTime",
	"fxLabel", "fxMilestone", "fxProject", "fxProjectIssue", "fxPull", "fxReview", "fxReviewComment", "fxRelease",
	"fxAsset", "fxStatus", "fxHook", "fxVariable", "fxSecret", "fxTopic", "fxWiki",
	"fxBranchProtection", "fxTagProtection", "fxWorkflow", "fxDeployKey",
	"fxNote", "fxBlob", "fxOrg", "fxOrgRepo", "fxTeam", "fxTeamRepo", "fxOrgHook",
	"fxOrgLabel", "fxOrgVariable", "fxOrgSecret", "fxMember", "fxCollab", "fxFollowing", "fxStarring", "fxUser",
	"fxUserKey", "fxSelfKey", "fxSelfOAuth", "fxSelfHook", "fxSelfVariable",
	"fxSelfSecret", "fxAdminHook",
}

// apiExpectStatus is the status a seeded operation must answer when its
// contract is not the default (GET 200 / write below 500). Each entry is a
// server behavior that is deterministic for any instance — the API's design
// or a server bug tracked upstream — and the parity check still runs on top.
var apiExpectStatus = map[string]int{
	// Membership/follow/star checks answer 204 when yes, 404 when no — the
	// fixture's answer for each is deterministic:
	"orgIsMember":               204, // the secondary user is in the org's team
	"repoCheckCollaborator":     204, // …and a collaborator of the repo
	"userCurrentCheckFollowing": 204, // root follows the secondary user
	"userCurrentCheckStarring":  204, // …and stars the fixture repo
	"orgIsPublicMember":         404, // publicizing needs the org owner, not the site admin
	"userCheckFollowing":        404, // following as the disposable user needs its own credentials
	"repoPullRequestIsMerged":   404, // the fixture PR is open (204 once merged)
	"repoGetCommitPullRequest":  404, // looked up by MERGED commit: an open PR never matches
	"repoListTeams":             405, // the fixture repo is user-owned, not an org's
	"repoGetActionJobLogs":      404, // no runner: the job never produced a log
	// /actions/run is reserved for the automatic actions token; a personal
	// access token is rejected by design.
	"getActionsRun": 403,
	// not a fork: the fixture repo cannot be synced.
	"repoSyncForkBranchInfo": 400, "repoSyncForkDefaultInfo": 400,
	// the spec-required `shas` query takes a comma list of blob shas; a
	// placeholder is rejected before the fixture matters.
	"GetBlobs": 400,
	// Server bugs — a 500 where a 4xx belongs. The expectation makes the
	// finding visible and its upstream fix loud.
	"orgCreateTeam":                     422, // CreateTeamOption without units — v18 validates and answers 422; the v17 tree answered 500 (a server bug), the declared spec error is 422
	"issueCreateIssueAttachment":        500, // a non-multipart body
	"issueCreateIssueCommentAttachment": 500,
	"repoApplyDiffPatch":                500, // git apply on an empty patch list
}

// apiReachOnly lists operations with no path params whose success depends on
// instance configuration rather than on any fixture. They keep the full
// parity check but are exempt from the success-path assertion: "404 because
// federation is off" is the CI container's config, not the CLI.
var apiReachOnly = map[string]bool{
	"activitypubInstanceActor":       true, // federation disabled
	"activitypubInstanceActorInbox":  true,
	"activitypubInstanceActorOutbox": true,
	"getNodeInfo":                    true, // not served under /api/v1
	"getSSHSigningKey":               true, // no signing key configured
	"repoListGitHooks":               true, // git hooks disabled for the API
	"repoListFlags":                  true, // [repository] ENABLE_FLAGS off
}

// quotaRoutesAreConfigGated: every /quota route is registered only when
// [quota] ENABLED is set (routers/api/v1/api.go), which the CI image is not.
func reachOnly(path, opID string) bool {
	return apiReachOnly[opID] || strings.Contains(path, "/quota")
}

// apiCase is the plan for one operation — the single source both sides of the
// parity check are built from. It mirrors the harness's apiCase type; the
// generator validates every field name and need against the lists above.
type apiCase struct {
	OpID, Method, Path string
	Svc, Cmd           string      // `fj api <svc> <cmd>`
	PathArgs           [][4]string // (path param, flag, fixture field | "", literal | "") in spec order: a mapped param names a fixtureSet field; an unmapped one carries a typed placeholder so the command still runs (reach tier)
	Query              [][2]string // (flag, value) — required query params only
	Body, BodyFlag     string      // synthesized JSON + the flag carrying it ("" = none)
	BodyType           string      // SDK option type (wire-body round trip)
	Needs              string      // Go expression of type fxNeeds
	Mutating, Seeded   bool
	ReachOnly          bool // no path params, success depends on instance config
	Expect             int
}

// pathParent returns the rule-table parent key of a path param: the static
// segment before it, or "{}" when that segment is itself a parameter. A
// segment may carry two params ("/git/commits/{sha}.{diffType}") — the
// first param's parent is the static segment, the second's is that segment's
// own static prefix.
func pathParent(path, param string) string {
	segs := strings.Split(path, "/")
	for i, s := range segs {
		if strings.Contains(s, "{"+param+"}") {
			if i == 0 {
				return ""
			}
			prev := segs[i-1]
			if strings.HasPrefix(prev, "{") {
				return "{}"
			}
			return prev
		}
	}
	return ""
}

// fxRuleFor resolves a path param to its fixture rule.
func fxRuleFor(path, param string) (fxRule, bool) {
	parent := pathParent(path, param)
	for _, r := range fxRules {
		if r.parent == parent && r.param == param && (r.where == "" || strings.Contains(path, r.where)) {
			return r, true
		}
	}
	return fxRule{}, false
}

func mutating(method string) bool { return method != "GET" }

func planAPICase(svc string, m MD, spec *SwaggerSpec) apiCase {
	c := apiCase{OpID: m.OpID, Method: m.Method, Path: m.Path, Svc: svc, Cmd: cmdNameFor(svc, m.OpID), Seeded: true}
	needs := map[string]bool{}
	for _, p := range m.Params {
		switch p.In {
		case "path":
			if r, ok := fxRuleFor(m.Path, p.Name); ok {
				c.PathArgs = append(c.PathArgs, [4]string{p.Name, "--" + dashCase(p.Name), r.field, ""})
				if r.need != "" {
					needs[r.need] = true
				}
				continue
			}
			c.Seeded = false
			c.PathArgs = append(c.PathArgs, [4]string{p.Name, "--" + dashCase(p.Name), "", pathPlaceholder(p)})
		case "query":
			if p.Required {
				c.Query = append(c.Query, [2]string{"--" + dashCase(p.Name), queryPlaceholder(p)})
			}
		case "body":
			c.BodyFlag = "--" + dashCase(p.Name)
			c.Body, c.BodyType = synthBody(p, spec)
		}
	}
	names := make([]string, 0, len(needs))
	for n := range needs {
		names = append(names, n)
	}
	sort.Strings(names)
	c.Needs = strings.Join(names, "|")
	c.Mutating = mutating(m.Method)
	c.ReachOnly = reachOnly(m.Path, m.OpID)
	c.Expect = apiExpectStatus[m.OpID]
	return c
}

// planIntegrationTests returns one case per SDK method, in service then
// operationId order — the same order the command tree is generated in.
func planIntegrationTests(spec *SwaggerSpec) []apiCase {
	services := groupByService(spec)
	svcNames := make([]string, 0, len(services))
	for svc := range services {
		svcNames = append(svcNames, svc)
	}
	sort.Strings(svcNames)
	var cases []apiCase
	for _, svc := range svcNames {
		methods := services[svc]
		sort.Slice(methods, func(i, j int) bool { return methods[i].OpID < methods[j].OpID })
		for _, m := range methods {
			cases = append(cases, planAPICase(svc, m, spec))
		}
	}
	return cases
}

// validateAPICases fails generation loudly on a rule that names an unknown
// fixture need (an unknown fixture FIELD fails the build instead: the
// rendered file references every field on fixtureSet).
func validateAPICases(cases []apiCase) {
	known := map[string]bool{}
	for _, n := range fxNeedNames {
		known[n] = true
	}
	for _, c := range cases {
		if c.Needs == "" {
			continue
		}
		for _, n := range strings.Split(c.Needs, "|") {
			if !known[n] {
				fmt.Fprintf(os.Stderr, "gen: %s: rule names unknown fixture need %q\n", c.OpID, n)
				os.Exit(1)
			}
		}
		if e, ok := apiExpectStatus[c.OpID]; ok && (e < 200 || e > 599) {
			fmt.Fprintf(os.Stderr, "gen: %s: apiExpectStatus %d is not an HTTP status\n", c.OpID, e)
			os.Exit(1)
		}
	}
}

// pathPlaceholder is the value an unmapped path param carries: typed so the
// generated flag parses, never an existing entity — the op stays reachable.
func pathPlaceholder(p Param) string {
	if p.Type == "integer" {
		return "1"
	}
	return "fj-test"
}

// queryPlaceholder values the four spec-required query params by type.
func queryPlaceholder(p Param) string {
	if p.Type == "integer" {
		return "1"
	}
	return "fj-test"
}

// synthBody renders a JSON literal for a body param from the REQUIRED
// properties of its schema (see the section comment), plus the SDK type
// name so the harness can marshal the exact wire body.
func synthBody(p Param, spec *SwaggerSpec) (jsonLiteral, goType string) {
	s := p.Schema
	if s == nil {
		return "", ""
	}
	if s.Ref != "" {
		def := last(s.Ref)
		return synthObject(def, spec, 0), def
	}
	switch s.Type {
	case "string":
		return `"fj-test"`, ""
	case "integer", "number":
		return "1", ""
	case "boolean":
		return "false", ""
	case "array":
		return "[]", ""
	}
	return "{}", ""
}

func synthObject(def string, spec *SwaggerSpec, depth int) string {
	d, ok := spec.Defs[def]
	if !ok || depth > 3 {
		return "{}"
	}
	m := map[string]json.RawMessage{}
	for _, r := range d.Required {
		ps, ok := d.Props[r]
		if !ok {
			continue
		}
		m[r] = json.RawMessage(synthValue(ps, spec, depth+1))
	}
	b, err := json.Marshal(m) // map keys are sorted — deterministic output
	if err != nil {
		return "{}"
	}
	return string(b)
}

func synthValue(s Schema, spec *SwaggerSpec, depth int) string {
	if len(s.Enum) > 0 {
		return string(s.Enum[0])
	}
	if s.Ref != "" {
		if d, ok := spec.Defs[last(s.Ref)]; ok && d.Type == "string" {
			return `"fj-test"`
		}
		return synthObject(last(s.Ref), spec, depth)
	}
	switch s.Type {
	case "string":
		switch s.Format {
		case "date-time":
			return `"2026-01-01T00:00:00Z"`
		case "uri", "url":
			return `"https://example.com/fj-test"`
		}
		return `"fj-test"`
	case "integer", "number":
		return "1"
	case "boolean":
		return "false"
	case "array":
		return "[]"
	case "object":
		return "{}"
	}
	return "null"
}

// genIntegrationTests renders the plan: one test function per service, each
// iterating its slice of the case table, plus the fixture-field and body-type
// registries the harness resolves at runtime.
func genIntegrationTests(spec *SwaggerSpec) string {
	cases := planIntegrationTests(spec)
	validateAPICases(cases)

	var b strings.Builder
	b.WriteString("// Code generated by api/gen; DO NOT EDIT.\n\n")
	b.WriteString("package integration\n\nimport (\n\t\"testing\"\n\n\tforgejo \"forgejo.org/client-go\"\n)\n\n")

	// Compile-time proof that every fixture field the rule table names exists
	// on fixtureSet — a renamed or removed field fails the build, not the run.
	fields, bodyTypes := map[string]bool{}, map[string]bool{}
	for _, c := range cases {
		for _, a := range c.PathArgs {
			if a[2] != "" {
				fields[a[2]] = true
			}
		}
		if c.BodyType != "" {
			bodyTypes[c.BodyType] = true
		}
	}
	names := sortedKeys(fields)
	b.WriteString("// _fxFields pins the fixtureSet members the generated cases resolve by\n// name at runtime — a removed or renamed field fails the build, and the\n// harness audits the key set against the struct (no dead fixture fields).\nvar _fxFields = map[string]any{\n")
	for _, n := range names {
		fmt.Fprintf(&b, "\t%q: fixtureSet{}.%s,\n", n, n)
	}
	// the polished-command tests read seeded state by name too (fxNamedFields)
	for _, n := range sortedSet(fxNamedFieldNames()) {
		if !fields[n] {
			fmt.Fprintf(&b, "\t%q: fixtureSet{}.%s,\n", n, n)
		}
	}
	b.WriteString("}\n\n")
	names = sortedKeys(bodyTypes)
	b.WriteString("// apiBodyTypes lets the harness marshal a synthesized body through the SDK\n// option type, so the raw side sends the exact bytes the CLI side sends.\nvar apiBodyTypes = map[string]any{\n")
	for _, n := range names {
		fmt.Fprintf(&b, "\t%q: forgejo.%s{},\n", n, n)
	}
	b.WriteString("}\n\n")

	bySvc := map[string][]apiCase{}
	for _, c := range cases {
		bySvc[c.Svc] = append(bySvc[c.Svc], c)
	}
	for _, svc := range sortedKeys(bySvc) {
		fmt.Fprintf(&b, "// TestGenerated_%s runs every generated `%s` command next to a raw\n// HTTP request built from the same case (see runAPICase).\n", pc(svc), svc)
		fmt.Fprintf(&b, "func TestGenerated_%s(t *testing.T) {\n\tskipIfNoInstance(t)\n\tbinary := buildFjBinary(t)\n\tfor _, c := range apiCases_%s {\n\t\tt.Run(c.OpID, func(t *testing.T) { runAPICase(t, binary, c) })\n\t}\n}\n\n", pc(svc), svc)
		fmt.Fprintf(&b, "var apiCases_%s = []apiCase{\n", svc)
		for _, c := range bySvc[svc] {
			b.WriteString(renderAPICase(c))
		}
		b.WriteString("}\n\n")
	}
	// Canonical formatting: the output is gofmt-clean by construction, so the
	// committed file never depends on who ran the generator.
	src, err := format.Source([]byte(b.String()))
	if err != nil {
		fmt.Fprintf(os.Stderr, "gen: generated integration tests do not parse: %v\n", err)
		os.Exit(1)
	}
	return string(src)
}

// renderAPICase emits one apiCase literal (one source line, the fields the
// harness reads — nothing derived is left to be recomputed on either side).
func renderAPICase(c apiCase) string {
	var b strings.Builder
	fmt.Fprintf(&b, "\t{OpID: %q, Method: %q, Path: %q, Cmd: []string{%q, %q}", c.OpID, c.Method, c.Path, c.Svc, c.Cmd)
	if len(c.PathArgs) > 0 {
		b.WriteString(", PathArgs: [][4]string{")
		for _, a := range c.PathArgs {
			fmt.Fprintf(&b, "{%q, %q, %q, %q}, ", a[0], a[1], a[2], a[3])
		}
		b.WriteString("}")
	}
	if len(c.Query) > 0 {
		b.WriteString(", Query: [][2]string{")
		for _, q := range c.Query {
			fmt.Fprintf(&b, "{%q, %q}, ", q[0], q[1])
		}
		b.WriteString("}")
	}
	if c.Body != "" {
		fmt.Fprintf(&b, ", Body: %q, BodyFlag: %q, BodyType: %q", c.Body, c.BodyFlag, c.BodyType)
	}
	if c.Needs != "" {
		fmt.Fprintf(&b, ", Needs: %s", c.Needs)
	}
	if c.Mutating {
		b.WriteString(", Mutating: true")
	}
	if c.Seeded {
		b.WriteString(", Seeded: true")
	}
	if c.ReachOnly {
		b.WriteString(", ReachOnly: true")
	}
	if c.Expect != 0 {
		fmt.Fprintf(&b, ", Expect: %d", c.Expect)
	}
	b.WriteString("},\n")
	return b.String()
}

// ---------- POLISHED COMMANDS (descriptor-driven) ----------
//
// The `fj api` tree covers 100% of the API with JSON output. Polished,
// human-readable command groups used to be hand-written one file per group
// (issue.go, pr.go, release.go…). The polish layer moves that shape into a
// descriptor (gen/polish.json): each group maps commands to SDK operations
// (by operationId) with flag/arg/body bindings and printf-style rendering.
// The generator emits zz_generated_polished.go (NewPolishedCmds) — a group
// is added by editing the descriptor and regenerating, never by hand-writing
// a command file. Rendering stays shared: column expressions reference the
// hand-written render helpers (statusSymbol, stateStr, timeStr…) by name.
//
// Everything is validated fail-loudly at generation time (like the delta
// signatures in sync-validate.sh): unknown op, unbound param, unknown
// field/helper, printf-verb/format mismatch, unsupported kinds.
//
// Deliberate scope limits (extend when a port needs them):
//   - repo-scoped commands only (resolveClient supplies owner/repo)
//   - path args: int64/int or string
//   - body fields: string, bool, int64/int, date-time; bodyConst: string
//   - columns: response fields, bound args/flags, single-arg render helpers

type PolishGroup struct {
	Name     string          `json:"name"`
	Alias    string          `json:"alias,omitempty"`
	Short    string          `json:"short"`
	Commands []PolishCommand `json:"commands"`
	// Extra names hand-written cobra constructors (in pkg/cmd) that the
	// generated group mounts after its descriptor commands — the seam for
	// multi-operation commands (orchestration over several API ops) that a
	// single-op descriptor cannot express.
	Extra []string `json:"extra,omitempty"`
}

type PolishCommand struct {
	Name      string                     `json:"name"`
	Short     string                     `json:"short"`
	Use       string                     `json:"use,omitempty"`
	Op        string                     `json:"op"`
	Args      []PolishArg                `json:"args,omitempty"`
	Params    map[string]PolishFlag      `json:"params,omitempty"`
	Consts    map[string]float64         `json:"consts,omitempty"`
	Body      map[string]PolishBodyField `json:"body,omitempty"`
	BodyConst map[string]string          `json:"bodyConst,omitempty"`
	Empty     string                     `json:"empty,omitempty"`
	Row       *PolishRender              `json:"row,omitempty"`
	Entries   *PolishEntries             `json:"entries,omitempty"`
	Lines     []PolishLine               `json:"lines,omitempty"`
	// Test proves the command against a live instance (zz_generated_command_test.go);
	// Also adds named scenarios. Absent only with a descriptor-level testSkips entry.
	Test *PolishTest      `json:"test,omitempty"`
	Also []PolishScenario `json:"also,omitempty"`
}

type PolishArg struct {
	Name string `json:"name"` // swagger path param name
	Use  string `json:"use"`  // Use placeholder, e.g. "<ID>"
}

type PolishFlag struct {
	Flag    string `json:"flag"`
	Short   string `json:"short,omitempty"`
	Default string `json:"default,omitempty"`
	Help    string `json:"help,omitempty"`
}

type PolishBodyField struct {
	Flag  string `json:"flag"`
	Short string `json:"short,omitempty"`
	// Default pre-fills a string field (`--base main`); a required field
	// cannot have one — the requirement would never bite.
	Default  string `json:"default,omitempty"`
	Required bool   `json:"required,omitempty"`
	Help     string `json:"help,omitempty"`
}

type PolishRender struct {
	Format  string   `json:"format"`
	Columns []string `json:"columns"`
}

type PolishLine struct {
	Format      string   `json:"format"`
	Columns     []string `json:"columns"`
	UnlessEmpty string   `json:"unlessEmpty,omitempty"` // response json field name
}

// PolishEntries renders repeated rows over an array-of-object response
// field (e.g. CombinedStatus.statuses): Field names the response json field;
// Columns resolve against the ELEMENT definition with receiver `it`, under
// the same grammar and fail-loud validation as row/lines.
type PolishEntries struct {
	Field   string   `json:"field"`
	Format  string   `json:"format"`
	Columns []string `json:"columns"`
}

// polishRenderers is the render vocabulary column expressions may call.
// name -> printf verb of the return value. A name not listed here fails
// generation. Kept in one place on purpose: this is the contract between
// the descriptor DSL and the hand-written render layer (render.go/helpers.go).
var polishRenderers = map[string]string{
	"statusSymbol":   "s",
	"stateStr":       "s",
	"timeStr":        "s",
	"valI64":         "d",
	"commitStateStr": "s",
	"optSuffix":      "s",
	"iff":            "s",
}

// polishStringLitRe matches a Go string literal — a render helper's text
// argument ('" — "', '" (branch deleted)"').
var polishStringLitRe = regexp.MustCompile(`^"(?:[^"\\]|\\.)*"$`)

// polishError is the panic polishFatal raises for a descriptor the generator
// must refuse; main reports it and exits (tests can catch it instead).
type polishError struct{ msg string }

func (e polishError) Error() string { return e.msg }

func polishFatal(format string, a ...any) {
	panic(polishError{fmt.Sprintf(format, a...)})
}

// reportPolishError, deferred in main, turns a refused descriptor into the
// exit the CLI has always had — and lets anything else keep panicking.
func reportPolishError() {
	if r := recover(); r != nil {
		if e, ok := r.(polishError); ok {
			fmt.Fprintf(os.Stderr, "polish: %v\n", e)
			os.Exit(1)
		}
		panic(r)
	}
}

// a column identifier: a response field (or one level into an object field:
// Head.Ref), or a bound arg/flag var
var polishIdentRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*(?:\.[A-Za-z_][A-Za-z0-9_]*)?$`)
var polishFuncRe = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_]*)\s*\((.*)\)$`)

// goFieldName replicates the zz_generated_types.go field naming (json name →
// Go exported name) so descriptor references cannot drift from the SDK types.
func goFieldName(jn string) string {
	cn := jn
	if len(cn) > 0 && !isAlpha(rune(cn[0])) {
		cn = "X" + strings.TrimLeft(cn, "@#$%^&*")
	}
	f := pc(cn)
	if kw(f) {
		f += "_"
	}
	return f
}

// isStringAlias reports whether t names a defined string type (e.g.
// *ReviewStateType): a $ref to a spec definition whose underlying type is
// string. Polished commands bind those as plain string flags with a
// conversion at the call site.
func isStringAlias(t string, spec *SwaggerSpec) bool {
	if t == "string" || t == "*string" {
		return false
	}
	d, ok := spec.Defs[strings.TrimPrefix(t, "*")]
	return ok && d.Type == "string"
}

func isRequiredProp(s Schema, pn string) bool {
	for _, r := range s.Required {
		if r == pn {
			return true
		}
	}
	return false
}

// verbForType maps a Go field type to its printf verb; "" = not printable
// bare (pointers, structs — must be wrapped in a render helper).
func verbForType(t string) string {
	switch t {
	case "int", "int64":
		return "d"
	case "string":
		return "s"
	case "bool":
		return "t"
	case "float64":
		return "f"
	case "time.Time":
		return "s" // Stringer
	}
	return ""
}

// responseFields maps Go field name → printf verb for a spec definition.
// Pointer-ish fields map to "" (wrap them: stateStr(State), timeStr(DueOn)).
// An object field's own printable fields are flattened one level deep
// (Head.Ref, Owner.Login): what a view of a nested object prints.
func responseFields(def string, spec *SwaggerSpec) map[string]string {
	s, ok := spec.Defs[def]
	if !ok {
		polishFatal("definition %q not in spec", def)
	}
	fields := map[string]string{}
	for pn, ps := range s.Props {
		t := gt(&ps, spec)
		if ps.Type == "string" && ps.Format == "date-time" && !isRequiredProp(s, pn) {
			t = "*time.Time"
		}
		fields[goFieldName(pn)] = verbForType(t)
	}
	for pn, ps := range s.Props {
		if ps.Ref == "" {
			continue
		}
		nested, ok := spec.Defs[last(ps.Ref)]
		if !ok {
			continue
		}
		for nn, nps := range nested.Props {
			if v := verbForType(gt(&nps, spec)); v != "" {
				fields[goFieldName(pn)+"."+goFieldName(nn)] = v
			}
		}
	}
	return fields
}

// polishResolve resolves a bare identifier: response fields get the receiver
// prefix (and mark the result as used), bound args/flags pass through.
// Pointer-ish fields resolve with verb "" — printable only inside a helper.
func polishResolve(name, recv string, fields, vars map[string]string, where string, touched *bool) (string, string) {
	if v, ok := fields[name]; ok {
		*touched = true
		return recv + "." + name, v
	}
	if v, ok := vars[name]; ok {
		return name, v
	}
	polishFatal("%s: unknown identifier %q (not a response field, bound arg, or flag)", where, name)
	return "", ""
}

// polishArgExpr renders an expression in helper-argument position. Pointer
// fields are exactly what helpers exist for, so no bare-print restriction.
// polishCallArgs renders a helper call's argument list: each argument is a
// Go string literal or a resolvable expression (optSuffix(" — ", FullName),
// iff(deleteBranch, " (branch deleted)")). Commas inside literals or nested
// calls do not split the list.
func polishCallArgs(args, recv string, fields, vars map[string]string, where string, touched *bool) []string {
	args = strings.TrimSpace(args)
	if args == "" {
		return nil
	}
	var parts []string
	depth, start := 0, 0
	quote, escaped := false, false
	for i, r := range args {
		switch {
		case escaped:
			escaped = false
		case quote && r == '\\':
			escaped = true
		case r == '"':
			quote = !quote
		case quote:
		case r == '(':
			depth++
		case r == ')':
			depth--
		case r == ',' && depth == 0:
			parts = append(parts, args[start:i])
			start = i + 1
		}
	}
	parts = append(parts, args[start:])
	if len(parts) > 2 {
		polishFatal("%s: a render helper takes at most two arguments", where)
	}
	out := make([]string, len(parts))
	for i, a := range parts {
		a = strings.TrimSpace(a)
		if polishStringLitRe.MatchString(a) {
			out[i] = a
			continue
		}
		out[i] = polishArgExpr(a, recv, fields, vars, where, touched)
	}
	return out
}

func polishArgExpr(e, recv string, fields, vars map[string]string, where string, touched *bool) string {
	e = strings.TrimSpace(e)
	if m := polishFuncRe.FindStringSubmatch(e); m != nil && !strings.Contains(m[2], ",") {
		if _, ok := polishRenderers[m[1]]; !ok {
			polishFatal("%s: unknown render helper %q", where, m[1])
		}
		return m[1] + "(" + polishArgExpr(m[2], recv, fields, vars, where, touched) + ")"
	}
	if polishIdentRe.MatchString(e) {
		expr, _ := polishResolve(e, recv, fields, vars, where, touched)
		return expr
	}
	polishFatal("%s: unsupported column expression %q", where, e)
	return ""
}

// polishRenderExpr renders one top-level column expression, returning the
// expression and its printf verb. Grammar: IDENT | FUNC '(' EXPR ')'.
// At the top level a pointer-ish field cannot be printed bare — it must be
// wrapped in a render helper (stateStr(State), timeStr(DueOn)); the verb
// then comes from the helper's registry entry. touched reports whether any
// response field was referenced (decides if the SDK result is bound).
func polishRenderExpr(e, recv string, fields, vars map[string]string, where string, touched *bool) (string, string) {
	e = strings.TrimSpace(e)
	if m := polishFuncRe.FindStringSubmatch(e); m != nil && polishRenderers[m[1]] != "" {
		verb := polishRenderers[m[1]]
		return m[1] + "(" + strings.Join(polishCallArgs(m[2], recv, fields, vars, where, touched), ", ") + ")", verb
	}
	if polishIdentRe.MatchString(e) {
		expr, verb := polishResolve(e, recv, fields, vars, where, touched)
		if verb == "" {
			polishFatal("%s: field %s cannot be printed bare — wrap it in a render helper", where, e)
		}
		return expr, verb
	}
	polishFatal("%s: unsupported column expression %q", where, e)
	return "", ""
}

// polishVerbs extracts printf verbs in order from a format string.
func polishVerbs(format string) []string {
	var verbs []string
	for i := 0; i < len(format); i++ {
		if format[i] != '%' {
			continue
		}
		if i+1 >= len(format) {
			polishFatal("dangling %% in format %q", format)
		}
		if format[i+1] == '%' {
			i++
			continue
		}
		// skip printf flags, width, and precision — only the final verb
		// character is constrained (the %% case is excluded above)
		j := i + 1
		for j < len(format) && strings.ContainsRune("-+ 0#.0123456789", rune(format[j])) {
			j++
		}
		if j >= len(format) {
			polishFatal("unsupported verb in format %q", format)
		}
		switch format[j] {
		case 'd', 's', 't', 'f':
			verbs = append(verbs, string(format[j]))
			i = j
		default:
			polishFatal("unsupported verb %%%c in format %q", format[j], format)
		}
	}
	return verbs
}

// polishOpRef joins a swagger operation to its classify() service.
type polishOpRef struct {
	svc string
	m   MD
}

func genPolished(spec *SwaggerSpec, groups []PolishGroup) string {
	// Index every operation by operationId — the descriptor's join key.
	ops := map[string]polishOpRef{}
	for svc, methods := range groupByService(spec) {
		for _, m := range methods {
			ops[m.OpID] = polishOpRef{svc, m}
		}
	}

	var b strings.Builder
	b.WriteString("// Code generated by api/gen from gen/polish.json; DO NOT EDIT.\n\n")
	b.WriteString("package cmd\n\n")
	b.WriteString("import (\n")
	b.WriteString("\t\"context\"\n")
	b.WriteString("\t\"fmt\"\n")
	b.WriteString("\t\"strconv\"\n")
	b.WriteString("\t\"time\"\n\n")
	b.WriteString("\tforgejo \"forgejo.org/client-go\"\n")
	b.WriteString("\t\"github.com/spf13/cobra\"\n")
	b.WriteString(")\n\n")

	// Validating optional-time parser: absent flag → nil (omitempty drops it
	// server-side, preserving partial-PATCH semantics); invalid values are
	// errors — a zero time would marshal 0001-01-01 and clobber the field.
	b.WriteString("func parseOptTime(s string) (*time.Time, error) {\n")
	b.WriteString("\tif s == \"\" { return nil, nil }\n")
	b.WriteString("\tt, err := time.Parse(time.RFC3339, s)\n")
	b.WriteString("\tif err != nil { return nil, fmt.Errorf(\"invalid time (RFC3339): %s\", s) }\n")
	b.WriteString("\treturn &t, nil\n")
	b.WriteString("}\n\n")
	// timeArg adapts parseOptTime's *time.Time to SDK signatures that take a
	// value time.Time for a query param (e.g. issueListIssues since/before):
	// an absent flag becomes the zero time, which the SDK omits from the
	// query string — same absent-means-unfiltered semantics as the body path.
	b.WriteString("func timeArg(t *time.Time) time.Time {\n")
	b.WriteString("\tif t == nil { return time.Time{} }\n")
	b.WriteString("\treturn *t\n")
	b.WriteString("}\n\n")

	for _, g := range groups {
		b.WriteString(genPolishGroup(g, ops, spec))
	}

	b.WriteString("// NewPolishedCmds returns the descriptor-driven polished command groups\n")
	b.WriteString("// (gen/polish.json). Root registers these once; adding a group is a\n")
	b.WriteString("// descriptor edit + regen — no hand-written command file, no root edit.\n")
	b.WriteString("func NewPolishedCmds() []*cobra.Command {\n")
	b.WriteString("\treturn []*cobra.Command{\n")
	for _, g := range groups {
		b.WriteString(fmt.Sprintf("\t\tnewPolish%sCmd(),\n", pc(g.Name)))
	}
	b.WriteString("\t}\n}\n\n")
	return b.String()
}

func genPolishGroup(g PolishGroup, ops map[string]polishOpRef, spec *SwaggerSpec) string {
	var b strings.Builder
	b.WriteString(fmt.Sprintf("func newPolish%sCmd() *cobra.Command {\n", pc(g.Name)))
	b.WriteString("\tcmd := &cobra.Command{\n")
	b.WriteString(fmt.Sprintf("\t\tUse:   %q,\n", g.Name))
	b.WriteString(fmt.Sprintf("\t\tShort: %q,\n", g.Short))
	if g.Alias != "" {
		b.WriteString(fmt.Sprintf("\t\tAliases: []string{%q},\n", g.Alias))
	}
	b.WriteString("\t}\n")
	var defs strings.Builder
	for _, c := range g.Commands {
		defs.WriteString(genPolishCommand(g, c, ops, spec))
		b.WriteString(fmt.Sprintf("\tcmd.AddCommand(newPolish%s%sCmd())\n", pc(g.Name), pc(c.Name)))
	}
	for _, ctor := range g.Extra {
		b.WriteString(fmt.Sprintf("\tcmd.AddCommand(%s())\n", ctor))
	}
	b.WriteString("\treturn cmd\n}\n\n")
	b.WriteString(defs.String())
	return b.String()
}

// repoScopedOp reports whether an operation addresses a repository: its path
// carries both {owner} and {repo} — or upstream's alias spelling {username}
// and {reponame}, which the newer project paths use. Such a command resolves
// owner/repo (from -r, flags or the git remote) and its tests run on a
// fixture clone; anything else is host-scoped and resolves only the host.
func repoScopedOp(m MD) bool {
	seen := map[string]bool{}
	for _, p := range m.Params {
		if p.In != "path" {
			continue
		}
		switch p.Name {
		case "owner", "username":
			seen["owner"] = true
		case "repo", "reponame":
			seen["repo"] = true
		}
	}
	return seen["owner"] && seen["repo"]
}

func genPolishCommand(g PolishGroup, c PolishCommand, ops map[string]polishOpRef, spec *SwaggerSpec) string {
	where := fmt.Sprintf("%s.%s", g.Name, c.Name)
	ref, ok := ops[c.Op]
	if !ok {
		polishFatal("%s: unknown operationId %q", where, c.Op)
	}
	m := ref.m
	svcFld := serviceField(ref.svc)
	methodName := pc(m.OpID)
	fname := fmt.Sprintf("newPolish%s%sCmd", pc(g.Name), pc(c.Name))

	reserved := map[string]bool{"cmd": true, "args": true, "err": true, "res": true, "it": true, "c": true, "owner": true, "repo": true, "fmt": true}
	safeVar := func(n string) string {
		v := cc(n)
		if reserved[v] || kw(v) {
			polishFatal("%s: identifier %q collides with a reserved name — rename the flag/arg", where, n)
		}
		return v
	}

	// ---- resolve bindings ------------------------------------------------
	// args: path params (and, when a descriptor wants a positional filter, query
	// params) as positionals
	argVars := map[string]string{} // param name -> var name
	argVerbs := map[string]string{}
	for _, a := range c.Args {
		found := false
		for i := range m.Params {
			p := &m.Params[i]
			if p.Name == a.Name && (p.In == "path" || p.In == "query") {
				found = true
				switch pt(p, spec) {
				case "int64", "int":
					argVerbs[a.Name] = "d"
				case "string":
					argVerbs[a.Name] = "s"
				default:
					polishFatal("%s: arg %s has unsupported type %s", where, a.Name, pt(p, spec))
				}
				argVars[a.Name] = safeVar(a.Name)
			}
		}
		if !found {
			polishFatal("%s: arg %q is not a path or query param of %s", where, a.Name, c.Op)
		}
	}

	// params: query params -> flags
	type pBind struct {
		varName string
		kind    string // string|bool|int64|int|time
		flag    PolishFlag
	}
	paramBinds := map[string]pBind{}
	for i := range m.Params {
		p := &m.Params[i]
		if p.In != "query" {
			continue
		}
		f, ok := c.Params[p.Name]
		if !ok {
			continue
		}
		if _, isArg := argVars[p.Name]; isArg {
			polishFatal("%s: %s is bound both as an arg and as a param", where, p.Name)
		}
		t := pt(p, spec)
		kind := queryParamKind(t, where, p.Name)
		if (kind != "string") && f.Default != "" {
			polishFatal("%s: default values are only supported for string flags (%s)", where, p.Name)
		}
		paramBinds[p.Name] = pBind{safeVar(f.Flag), kind, f}
	}

	// body schema + field binds
	var bodyDef Schema
	var bodyGo string
	haveBody := false
	for i := range m.Params {
		p := &m.Params[i]
		if p.In != "body" {
			continue
		}
		if p.Schema == nil || p.Schema.Ref == "" {
			polishFatal("%s: body param %s must reference a named schema", where, p.Name)
		}
		dn := last(p.Schema.Ref)
		d, ok := spec.Defs[dn]
		if !ok {
			polishFatal("%s: body schema %q not in spec", where, dn)
		}
		bodyDef, bodyGo, haveBody = d, "forgejo."+pc(dn), true
	}
	if (len(c.Body) > 0 || len(c.BodyConst) > 0) && !haveBody {
		polishFatal("%s: body/bodyConst given but %s takes no body", where, c.Op)
	}

	type bBind struct {
		goName string
		kind   string // string|stringalias|bool|int64|int|time|const
		f      PolishBodyField
		val    string
		aliasT string // stringalias: the named type (e.g. ReviewStateType)
	}
	bodyBinds := map[string]bBind{}
	for jn, f := range c.Body {
		ps, ok := bodyDef.Props[jn]
		if !ok {
			polishFatal("%s: body field %q not in the %s schema", where, jn, bodyGo)
		}
		if _, dup := c.BodyConst[jn]; dup {
			polishFatal("%s: body field %q bound twice (flag + const)", where, jn)
		}
		if f.Required && f.Default != "" {
			polishFatal("%s: body field %q is required and has a default", where, jn)
		}
		t := gt(&ps, spec)
		kind, alias := bodyFieldKind(t, spec, where, jn)
		bodyBinds[jn] = bBind{goName: goFieldName(jn), kind: kind, f: f, aliasT: alias}
	}
	for jn, val := range c.BodyConst {
		ps, ok := bodyDef.Props[jn]
		if !ok {
			polishFatal("%s: bodyConst field %q not in the %s schema", where, jn, bodyGo)
		}
		if ps.Type != "string" {
			polishFatal("%s: bodyConst supports string fields only (%s is %s)", where, jn, ps.Type)
		}
		bodyBinds[jn] = bBind{goName: goFieldName(jn), kind: "const", f: PolishBodyField{}, val: val}
	}

	// consts: literal call values for int query params
	constVerbs := map[string]bool{}
	for pn := range c.Consts {
		t := ""
		for i := range m.Params {
			if m.Params[i].Name == pn && m.Params[i].In == "query" {
				t = pt(&m.Params[i], spec)
			}
		}
		if t != "int" && t != "int64" {
			polishFatal("%s: const %q must bind an int query param (got %q)", where, pn, t)
		}
		constVerbs[pn] = true
	}

	// ---- response fields + pre-rendered output ---------------------------
	var fields map[string]string
	if m.HasRet && m.RetTy != "" {
		base := m.RetTy
		if strings.HasPrefix(base, "[]") {
			base = strings.TrimPrefix(base, "[]")
		}
		if _, ok := spec.Defs[base]; ok {
			fields = responseFields(base, spec)
		}
	}
	vars := map[string]string{}
	for n, v := range argVars {
		vars[v] = argVerbs[n]
	}
	for _, pb := range paramBinds {
		switch pb.kind {
		case "string", "time":
			vars[pb.varName] = "s"
		case "bool":
			vars[pb.varName] = "t"
		default:
			vars[pb.varName] = "d"
		}
	}
	for _, bb := range bodyBinds {
		switch bb.kind {
		case "string", "stringalias":
			vars[safeVar(bb.f.Flag)] = "s"
		case "bool":
			vars[safeVar(bb.f.Flag)] = "t"
		}
	}

	type outLine struct {
		exprs  []string
		verbs  []string
		format string
		guard  string
	}
	var rows *outLine
	var lines []outLine
	var entries *outLine
	entriesField := ""
	touched := false

	if c.Row != nil {
		if fields == nil || !strings.HasPrefix(m.RetTy, "[]") {
			polishFatal("%s: row rendering requires an array-of-object return (%s returns %q)", where, c.Op, m.RetTy)
		}
		r := &outLine{format: c.Row.Format}
		for _, col := range c.Row.Columns {
			e, v := polishRenderExpr(col, "it", fields, vars, where, &touched)
			r.exprs = append(r.exprs, e)
			r.verbs = append(r.verbs, v)
		}
		rows = r
	}
	if c.Row != nil && c.Entries != nil {
		polishFatal("%s: row and entries are mutually exclusive", where)
	}
	if c.Entries != nil {
		if fields == nil || strings.HasPrefix(m.RetTy, "[]") {
			polishFatal("%s: entries requires a single-object return (%s returns %q)", where, c.Op, m.RetTy)
		}
		ps, ok := spec.Defs[m.RetTy].Props[c.Entries.Field]
		if !ok {
			polishFatal("%s: entries field %q not in %s", where, c.Entries.Field, m.RetTy)
		}
		// the field must be an array of named refs so element columns resolve
		// against a concrete definition — the same rule row returns follow
		if ps.Items == nil || ps.Items.Ref == "" {
			polishFatal("%s: entries field %q is not an array of objects", where, c.Entries.Field)
		}
		elem := last(ps.Items.Ref)
		elemFields := responseFields(elem, spec)
		entriesField = goFieldName(c.Entries.Field)
		e := &outLine{format: c.Entries.Format}
		for _, col := range c.Entries.Columns {
			ex, v := polishRenderExpr(col, "it", elemFields, vars, where, &touched)
			e.exprs = append(e.exprs, ex)
			e.verbs = append(e.verbs, v)
		}
		entries = e
	}
	for _, ln := range c.Lines {
		ol := outLine{format: ln.Format}
		for _, col := range ln.Columns {
			e, v := polishRenderExpr(col, "res", fields, vars, where, &touched)
			ol.exprs = append(ol.exprs, e)
			ol.verbs = append(ol.verbs, v)
		}
		if ln.UnlessEmpty != "" {
			if fields == nil || strings.HasPrefix(m.RetTy, "[]") {
				polishFatal("%s: unlessEmpty requires a single-object return", where)
			}
			base := m.RetTy
			ps, ok := spec.Defs[base].Props[ln.UnlessEmpty]
			if !ok {
				polishFatal("%s: unlessEmpty field %q not in %s", where, ln.UnlessEmpty, base)
			}
			gn := goFieldName(ln.UnlessEmpty)
			// any string format (plain, email, uri, …) is a Go string guarded
			// by emptiness; a date-time is an optional time guarded by nil
			if ps.Type == "string" && ps.Format != "date-time" {
				ol.guard = fmt.Sprintf("res.%s != \"\"", gn)
			} else if ps.Type == "string" && ps.Format == "date-time" {
				ol.guard = fmt.Sprintf("res.%s != nil", gn)
			} else {
				polishFatal("%s: unlessEmpty supports string and date-time fields (%s is %s/%s)", where, ln.UnlessEmpty, ps.Type, ps.Format)
			}
		}
		lines = append(lines, ol)
	}
	for _, ol := range append(lines, func() []outLine {
		if rows != nil {
			return []outLine{*rows}
		}
		if entries != nil {
			return []outLine{*entries}
		}
		return nil
	}()...) {
		verbs := polishVerbs(ol.format)
		if len(verbs) != len(ol.verbs) {
			polishFatal("%s: format %q has %d verbs but %d columns", where, ol.format, len(verbs), len(ol.verbs))
		}
		for i, v := range verbs {
			if v != ol.verbs[i] {
				polishFatal("%s: format %q verb %d is %%%s but column %d is %%%s", where, ol.format, i+1, v, i+1, ol.verbs[i])
			}
		}
	}

	// ---- emit ------------------------------------------------------------
	// guardDottedExprs rewrites dotted column bindings (`Parent.Child`) into
	// nil-guarded locals and returns the prelude lines that define them. Every
	// dotted name responseFields precomputes crosses a $ref parent, which this
	// SDK renders as a pointer — upstream v18 made PullReviewComment.Resolver
	// nil for open conversations, and the bare `it.Resolver.Login` printf
	// argument panicked the whole command. Verbs: s → "", d → 0, t → false.
	guardDottedExprs := func(ol *outLine, recv string) []string {
		seen := map[string]string{}
		var prelude []string
		for i, e := range ol.exprs {
			rest, ok := strings.CutPrefix(e, recv+".")
			if !ok || !strings.Contains(rest, ".") {
				continue
			}
			if v, dup := seen[rest]; dup {
				ol.exprs[i] = v
				continue
			}
			parts := strings.Split(rest, ".")
			verb := ol.verbs[i]
			// the closure returns the verb's canonical Go type — d casts through
			// int64 because response ids are int64 while the verb covers int too
			closure := map[string][4]string{
				"s": {"string", "\"\"", "", ""},
				"d": {"int64", "0", "int64(", ")"},
				"t": {"bool", "false", "", ""},
			}[verb]
			if closure == [4]string{} {
				polishFatal("dotted binding %q has verb %q, expected s/d/t", rest, verb)
			}
			parent := recv + "." + strings.Join(parts[:len(parts)-1], ".")
			full := recv + "." + rest
			varName := "v" + strings.ReplaceAll(rest, ".", "")
			seen[rest] = varName
			prelude = append(prelude, fmt.Sprintf("\t\t\t\t%s := func() %s { if %s != nil { return %s%s%s }; return %s }()\n",
				varName, closure[0], parent, closure[2], full, closure[3], closure[1]))
			ol.exprs[i] = varName
		}
		return prelude
	}

	var b strings.Builder
	b.WriteString(fmt.Sprintf("// %s — %s\n", fname, c.Short))
	b.WriteString(fmt.Sprintf("func %s() *cobra.Command {\n", fname))

	// flag var declarations
	varDecls := []string{}
	flagRegs := []string{}
	reg := func(varName, flagName, short, def, help string) {
		if help == "" {
			help = flagName
		}
		if short != "" {
			flagRegs = append(flagRegs, fmt.Sprintf("\tcmd.Flags().StringVarP(&%s, %q, %q, %q, %q)", varName, flagName, short, def, eq(help)))
		} else {
			flagRegs = append(flagRegs, fmt.Sprintf("\tcmd.Flags().StringVar(&%s, %q, %q, %q)", varName, flagName, def, eq(help)))
		}
	}
	// params in spec order
	for i := range m.Params {
		p := &m.Params[i]
		pb, ok := paramBinds[p.Name]
		if !ok {
			continue
		}
		help := pb.flag.Help
		switch pb.kind {
		case "string":
			varDecls = append(varDecls, fmt.Sprintf("\tvar %s string", pb.varName))
			reg(pb.varName, pb.flag.Flag, pb.flag.Short, pb.flag.Default, help)
		case "time":
			varDecls = append(varDecls, fmt.Sprintf("\tvar %s string", pb.varName))
			reg(pb.varName, pb.flag.Flag, pb.flag.Short, "", help)
		case "strslice":
			varDecls = append(varDecls, fmt.Sprintf("\tvar %s string", pb.varName))
			reg(pb.varName, pb.flag.Flag, pb.flag.Short, "", help+" (comma-separated)")
		case "bool":
			varDecls = append(varDecls, fmt.Sprintf("\tvar %s bool", pb.varName))
			flagRegs = append(flagRegs, fmt.Sprintf("\tcmd.Flags().BoolVar(&%s, %q, false, %q)", pb.varName, pb.flag.Flag, eq(help)))
		case "int64":
			varDecls = append(varDecls, fmt.Sprintf("\tvar %s int64", pb.varName))
			flagRegs = append(flagRegs, fmt.Sprintf("\tcmd.Flags().Int64Var(&%s, %q, 0, %q)", pb.varName, pb.flag.Flag, eq(help)))
		case "int":
			varDecls = append(varDecls, fmt.Sprintf("\tvar %s int", pb.varName))
			flagRegs = append(flagRegs, fmt.Sprintf("\tcmd.Flags().IntVar(&%s, %q, 0, %q)", pb.varName, pb.flag.Flag, eq(help)))
		}
	}
	// body fields, deterministic order
	bodyJns := make([]string, 0, len(bodyBinds))
	for jn := range bodyBinds {
		bodyJns = append(bodyJns, jn)
	}
	sort.Strings(bodyJns)
	for _, jn := range bodyJns {
		bb := bodyBinds[jn]
		if bb.kind == "const" {
			continue
		}
		help := bb.f.Help
		vn := safeVar(bb.f.Flag)
		switch bb.kind {
		case "string", "stringalias":
			varDecls = append(varDecls, fmt.Sprintf("\tvar %s string", vn))
			reg(vn, bb.f.Flag, bb.f.Short, bb.f.Default, help)
		case "time":
			varDecls = append(varDecls, fmt.Sprintf("\tvar %s string", vn))
			reg(vn, bb.f.Flag, bb.f.Short, "", help)
		case "bool":
			varDecls = append(varDecls, fmt.Sprintf("\tvar %s bool", vn))
			flagRegs = append(flagRegs, fmt.Sprintf("\tcmd.Flags().BoolVar(&%s, %q, false, %q)", vn, bb.f.Flag, eq(help)))
		case "int64":
			varDecls = append(varDecls, fmt.Sprintf("\tvar %s int64", vn))
			flagRegs = append(flagRegs, fmt.Sprintf("\tcmd.Flags().Int64Var(&%s, %q, 0, %q)", vn, bb.f.Flag, eq(help)))
		case "int":
			varDecls = append(varDecls, fmt.Sprintf("\tvar %s int", vn))
			flagRegs = append(flagRegs, fmt.Sprintf("\tcmd.Flags().IntVar(&%s, %q, 0, %q)", vn, bb.f.Flag, eq(help)))
		}
	}
	for _, d := range varDecls {
		b.WriteString(d + "\n")
	}

	// What `required` means for this command, computed before any emission so the
	// two halves can be written where they belong: the empty-value check first
	// inside RunE (a refusal must precede any request), and cobra's
	// required-flagging after the flags exist.
	//
	// The absent half uses cobra's own required-flagging — the same mechanism the
	// raw `api` generator already uses for path params, and the one the CLI's
	// error surface reads (pkg/cmd/errors.go). Enforcement, the command listing,
	// --help and the one-line usage on a mistake are then one mechanism and
	// cannot disagree (#178). The inline guard this replaces was invisible to all
	// of them: the polished surface listed no Required Flags and its refusal
	// printed no usage, while `fj api …` showed both.
	var requiredFlags []string
	var requiredTexts [][2]string // (flag, var) — the empty half
	for _, jn := range bodyJns {
		bb := bodyBinds[jn]
		if bb.kind == "const" || !bb.f.Required {
			continue
		}
		// `required` is a statement about a text flag. A bool or int flag always
		// carries a value, so it can never be reported missing — a descriptor that
		// asks for it is refused here rather than rendered as a check that cannot
		// fail.
		switch bb.kind {
		case "string", "stringalias", "time":
			requiredFlags = append(requiredFlags, bb.f.Flag)
			requiredTexts = append(requiredTexts, [2]string{bb.f.Flag, safeVar(bb.f.Flag)})
		default:
			polishFatal("%s: body field %q is required and is %s — required applies to a text flag; a bool/int flag always has a value, so nothing could ever report it missing", where, jn, bb.kind)
		}
	}

	use := c.Use
	if use == "" {
		use = c.Name
		for _, a := range c.Args {
			use += " " + a.Use
		}
	}
	b.WriteString("\tcmd := &cobra.Command{\n")
	b.WriteString(fmt.Sprintf("\t\tUse:   %q,\n", use))
	b.WriteString(fmt.Sprintf("\t\tShort: %q,\n", c.Short))
	if len(c.Args) > 0 {
		b.WriteString(fmt.Sprintf("\t\tArgs:  cobra.ExactArgs(%d),\n", len(c.Args)))
	}
	b.WriteString("\t\tRunE: func(cmd *cobra.Command, args []string) error {\n")

	// The empty half of `required`, as one helper call per field. It stays a
	// per-field decision rather than a client-wide rule because the server does
	// accept an empty value for some required params — GET
	// /repos/{owner}/{repo}/contents/{filepath} with an empty filepath lists the
	// repository root — so "required" cannot mean "non-empty" everywhere.
	for _, rt := range requiredTexts {
		b.WriteString(fmt.Sprintf("\t\t\tif err := requiredText(cmd, %q, %s); err != nil { return err }\n", rt[0], rt[1]))
	}
	// time parses
	for _, jn := range bodyJns {
		bb := bodyBinds[jn]
		if bb.kind == "time" {
			vn := safeVar(bb.f.Flag)
			b.WriteString(fmt.Sprintf("\t\t\t%sVal, err := parseOptTime(%s)\n", vn, vn))
			b.WriteString("\t\t\tif err != nil { return err }\n")
		}
	}
	// string-alias conversions: nil-when-empty pointer to the named type
	for _, jn := range bodyJns {
		bb := bodyBinds[jn]
		if bb.kind == "stringalias" {
			vn := safeVar(bb.f.Flag)
			b.WriteString(fmt.Sprintf("\t\t\tvar %sP *forgejo.%s\n", vn, bb.aliasT))
			b.WriteString(fmt.Sprintf("\t\t\tif %s != \"\" { conv := forgejo.%s(%s); %sP = &conv }\n", vn, bb.aliasT, vn, vn))
		}
	}
	for i := range m.Params {
		p := &m.Params[i]
		if p.In != "query" {
			continue
		}
		if pb, ok := paramBinds[p.Name]; ok && pb.kind == "time" {
			b.WriteString(fmt.Sprintf("\t\t\t%sVal, err := parseOptTime(%s)\n", pb.varName, pb.varName))
			b.WriteString("\t\t\tif err != nil { return err }\n")
		}
	}
	// arg parses
	for ai, a := range c.Args {
		v := argVars[a.Name]
		kind := ""
		for i := range m.Params {
			p := &m.Params[i]
			if p.Name == a.Name && (p.In == "path" || p.In == "query") {
				if t := pt(p, spec); t == "int64" || t == "int" {
					kind = "int"
				} else {
					kind = "string"
				}
			}
		}
		if kind == "int" {
			b.WriteString(fmt.Sprintf("\t\t\t%s, err := strconv.ParseInt(args[%d], 10, 64)\n", v, ai))
			b.WriteString(fmt.Sprintf("\t\t\tif err != nil { return fmt.Errorf(\"invalid %s: %%s\", args[%d]) }\n", a.Name, ai))
		} else {
			b.WriteString(fmt.Sprintf("\t\t\t%s := args[%d]\n", v, ai))
		}
	}

	if repoScopedOp(m) {
		b.WriteString("\t\t\tc, owner, repo, err := resolveClient(cmd)\n")
		b.WriteString("\t\t\tif err != nil { return err }\n")
	} else {
		b.WriteString("\t\t\thost, _ := cmd.Flags().GetString(\"host\")\n")
		b.WriteString("\t\t\tc, err := resolveHostClient(cmd, host)\n")
		b.WriteString("\t\t\tif err != nil { return err }\n")
	}

	// call args in spec order (mirrors the SDK signature exactly)
	var callArgs []string
	rs := repoScopedOp(m)
	for i := range m.Params {
		p := &m.Params[i]
		switch p.In {
		case "path":
			switch {
			case p.Name == "owner" || (rs && p.Name == "username"):
				callArgs = append(callArgs, "owner")
			case p.Name == "repo" || (rs && p.Name == "reponame"):
				callArgs = append(callArgs, "repo")
			default:
				if _, ok := argVars[p.Name]; ok {
					callArgs = append(callArgs, argVars[p.Name])
				} else if pb, ok := paramBinds[p.Name]; ok {
					callArgs = append(callArgs, pb.varName)
				} else {
					polishFatal("%s: path param %s unbound — declare an arg or a param", where, p.Name)
				}
			}
		case "query":
			if v, ok := argVars[p.Name]; ok {
				callArgs = append(callArgs, v)
			} else if pb, ok := paramBinds[p.Name]; ok {
				switch pb.kind {
				case "time":
					callArgs = append(callArgs, "timeArg("+pb.varName+"Val)")
				case "strslice":
					callArgs = append(callArgs, "parseStringSlice("+pb.varName+")")
				default:
					callArgs = append(callArgs, pb.varName)
				}
			} else if cv, ok := c.Consts[p.Name]; ok {
				callArgs = append(callArgs, strconv.FormatInt(int64(cv), 10))
			} else {
				polishFatal("%s: query param %s unbound — bind a flag or a const", where, p.Name)
			}
		case "body":
			lit := "&" + bodyGo + "{"
			for _, jn := range bodyJns {
				bb := bodyBinds[jn]
				switch bb.kind {
				case "const":
					lit += fmt.Sprintf("\n\t\t\t\t%s: %q,", bb.goName, bb.val)
				case "time":
					lit += fmt.Sprintf("\n\t\t\t\t%s: %sVal,", bb.goName, safeVar(bb.f.Flag))
				case "stringalias":
					lit += fmt.Sprintf("\n\t\t\t\t%s: %sP,", bb.goName, safeVar(bb.f.Flag))
				default:
					lit += fmt.Sprintf("\n\t\t\t\t%s: %s,", bb.goName, safeVar(bb.f.Flag))
				}
			}
			if len(bodyJns) > 0 {
				lit += "\n\t\t\t}"
			} else {
				lit += "}"
			}
			callArgs = append(callArgs, lit)
		}
	}

	callStr := fmt.Sprintf("c.%s.%s(context.Background()", svcFld, methodName)
	if len(callArgs) > 0 {
		callStr += ", " + strings.Join(callArgs, ", ")
	}
	callStr += ")"

	switch {
	case rows != nil || entries != nil || touched:
		b.WriteString(fmt.Sprintf("\t\t\tres, _, err := %s\n", callStr))
	case m.HasRet:
		// err is already declared (arg parse / resolveClient) — assignment, not declaration
		b.WriteString(fmt.Sprintf("\t\t\t_, _, err = %s\n", callStr))
	default:
		b.WriteString(fmt.Sprintf("\t\t\t_, err = %s\n", callStr))
	}
	b.WriteString("\t\t\tif err != nil { return err }\n")

	if rows != nil {
		empty := c.Empty
		if empty == "" {
			empty = "no results"
		}
		b.WriteString(fmt.Sprintf("\t\t\tif len(res) == 0 {\n\t\t\t\tfmt.Println(%q)\n\t\t\t\treturn nil\n\t\t\t}\n", empty))
		b.WriteString("\t\t\tfor _, it := range res {\n")
		for _, pre := range guardDottedExprs(rows, "it") {
			b.WriteString(pre)
		}
		b.WriteString(fmt.Sprintf("\t\t\t\tfmt.Printf(%q, %s)\n", rows.format, strings.Join(rows.exprs, ", ")))
		b.WriteString("\t\t\t}\n")
	}
	for li := range lines {
		ol := &lines[li]
		for _, pre := range guardDottedExprs(ol, "res") {
			b.WriteString(pre)
		}
		call := fmt.Sprintf("fmt.Printf(%q, %s)", ol.format, strings.Join(ol.exprs, ", "))
		if ol.guard != "" {
			b.WriteString(fmt.Sprintf("\t\t\tif %s {\n\t\t\t\t%s\n\t\t\t}\n", ol.guard, call))
		} else {
			b.WriteString(fmt.Sprintf("\t\t\t%s\n", call))
		}
	}
	if entries != nil {
		// same empty semantics as row rendering, scoped to the entries slice
		empty := c.Empty
		if empty == "" {
			empty = "no results"
		}
		b.WriteString(fmt.Sprintf("\t\t\tif len(res.%s) == 0 {\n\t\t\t\tfmt.Println(%q)\n\t\t\t}\n", entriesField, empty))
		b.WriteString(fmt.Sprintf("\t\t\tfor _, it := range res.%s {\n", entriesField))
		for _, pre := range guardDottedExprs(entries, "it") {
			b.WriteString(pre)
		}
		b.WriteString(fmt.Sprintf("\t\t\t\tfmt.Printf(%q, %s)\n", entries.format, strings.Join(entries.exprs, ", ")))
		b.WriteString("\t\t\t}\n")
	}

	b.WriteString("\t\t\treturn nil\n")
	b.WriteString("\t\t},\n")
	b.WriteString("\t}\n")
	for _, r := range flagRegs {
		b.WriteString(r + "\n")
	}
	// The absent half, after the flags exist so cobra can mark them: the
	// annotation MarkFlagRequired writes is the one the CLI's error surface reads.
	for _, f := range requiredFlags {
		b.WriteString(fmt.Sprintf("\t_ = cmd.MarkFlagRequired(%q)\n", f))
	}
	b.WriteString("\treturn cmd\n}\n\n")
	return b.String()
}
