package main

// The MCP emission — the descriptor pipeline's third output target. One
// consolidated tool per polish.json group (the CLI's group), a `method`
// enum selecting the command (the CLI's subcommand), input schemas derived
// from the same args/params/body bindings, handlers that call client-go and
// answer JSON text. The integration table is planned by planPolishTests —
// the same plan the CLI suite runs — so coverage parity is structural:
// every descriptor command has exactly one MCP surface entry and one case.
//
// Fail-loudly, like every layer: a descriptor the MCP surface cannot carry
// (a mixed-scope group, a refusal that names no argument, an emptiness that
// is neither an array nor an entries field) is refused at generation time,
// never rendered as a tool that lies.

import (
	"fmt"
	"go/format"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// ─────────────────────────────────────────────────────────────────────────────
// shared kind derivation — the one table the CLI and the MCP renderer both
// read, so the two surfaces cannot disagree about what a binding is.

// queryParamKind maps a swagger query-param type to a binding kind.
func queryParamKind(t, where, name string) string {
	switch t {
	case "string":
		return "string"
	case "bool":
		return "bool"
	case "int64":
		return "int64"
	case "int":
		return "int"
	case "time.Time":
		return "time"
	case "[]interface{}":
		return "strslice"
	default:
		polishFatal("%s: param %s has unsupported type %s", where, name, t)
		return ""
	}
}

// bodyFieldKind maps a body-schema field type to a binding kind and, for a
// string alias, the named forgejo type.
func bodyFieldKind(t string, spec *SwaggerSpec, where, name string) (kind, alias string) {
	switch {
	case t == "string":
		return "string", ""
	case t == "bool":
		return "bool", ""
	case t == "int64":
		return "int64", ""
	case t == "int":
		return "int", ""
	case t == "time.Time" || t == "*time.Time":
		return "time", ""
	case isStringAlias(t, spec):
		return "stringalias", strings.TrimPrefix(t, "*")
	default:
		polishFatal("%s: body field %q has unsupported type %s", where, name, t)
		return "", ""
	}
}

// pathArgKind maps a path/query param type bound as a positional arg.
func pathArgKind(t, where, name string) string {
	switch t {
	case "int64", "int":
		return "int64"
	case "string":
		return "string"
	default:
		polishFatal("%s: arg %s has unsupported type %s", where, name, t)
		return ""
	}
}

// ─────────────────────────────────────────────────────────────────────────────
// surface derivation

// mcpProp is the generator's view of one input property; the runtime type
// of the same name lives in fj/pkg/mcp and must stay shape-compatible.
type mcpProp struct {
	Name     string
	Kind     string // string|int64|bool|time|strslice|stringalias
	AliasT   string // stringalias: the named forgejo type
	Desc     string
	Required bool
	Default  string // string kinds: the CLI flag's default, honored by the handler
}

// mcpSafeVar derives a Go identifier for an extracted argument value; a
// collision with the handler's own names is a descriptor bug and is refused.
func mcpSafeVar(where, n string) string {
	v := cc(n)
	reserved := map[string]bool{"args": true, "err": true, "res": true, "h": true,
		"owner": true, "repo": true, "opt": true, "out": true}
	if reserved[v] || kw(v) {
		polishFatal("%s: identifier %q collides with a reserved name — rename the flag/arg", where, n)
	}
	return v
}

// mcpOpIndex indexes operations by operationId and refuses an unknown one —
// the descriptor's join key, validated before anything renders.
func mcpOpIndex(where string, ops map[string]polishOpRef, opID string) polishOpRef {
	ref, ok := ops[opID]
	if !ok {
		polishFatal("%s: unknown operationId %q", where, opID)
	}
	return ref
}

// mcpGroupScope reports whether every method of the group addresses a
// repository (owner+repo path params). A group mixing the two scopes cannot
// carry honest owner/repo properties and is refused.
func mcpGroupScope(where string, ops map[string]polishOpRef, g PolishGroup) bool {
	scoped := false
	for i, c := range g.Commands {
		if s := repoScopedOp(mcpOpIndex(g.Name, ops, c.Op).m); i == 0 {
			scoped = s
		} else if s != scoped {
			polishFatal("%s: the group mixes repo-scoped and host-scoped operations — split it", where)
		}
	}
	return scoped
}

// mcpBody resolves the command's body schema definition and its Go type
// name (the same rule the CLI applies: a body param must reference a named
// schema). ok reports whether the command takes a body at all.
func mcpBody(where string, c PolishCommand, m MD, spec *SwaggerSpec) (def Schema, goType string, ok bool) {
	if len(c.Body) == 0 && len(c.BodyConst) == 0 {
		return def, "", false
	}
	for i := range m.Params {
		p := &m.Params[i]
		if p.In != "body" {
			continue
		}
		if p.Schema == nil || p.Schema.Ref == "" {
			polishFatal("%s: body param %s must reference a named schema", where, p.Name)
		}
		dn := last(p.Schema.Ref)
		d, found := spec.Defs[dn]
		if !found {
			polishFatal("%s: body schema %q not in spec", where, dn)
		}
		def, goType, ok = d, "forgejo."+pc(dn), true
	}
	if !ok {
		polishFatal("%s: body/bodyConst given but %s takes no body", where, c.Op)
	}
	return def, goType, true
}

// mcpMethodProps derives the input properties of one method: args first
// (required), then params in spec order, then body fields in json-name
// order, with the command's consts as optional properties whose schema
// default is the pinned value — pagination stays reachable and the pin
// stays documented.
func mcpMethodProps(where string, c PolishCommand, m MD, spec *SwaggerSpec) []mcpProp {
	var props []mcpProp
	for _, a := range c.Args {
		found := false
		for i := range m.Params {
			p := &m.Params[i]
			if p.Name == a.Name && (p.In == "path" || p.In == "query") {
				found = true
				props = append(props, mcpProp{
					Name: a.Name, Kind: pathArgKind(pt(p, spec), where, a.Name),
					Desc: strings.Trim(a.Use, "<>"), Required: true,
				})
			}
		}
		if !found {
			polishFatal("%s: arg %q is not a path or query param of %s", where, a.Name, c.Op)
		}
	}
	for i := range m.Params {
		p := &m.Params[i]
		if p.In != "query" {
			continue
		}
		if f, ok := c.Params[p.Name]; ok {
			props = append(props, mcpProp{
				Name: f.Flag, Kind: queryParamKind(pt(p, spec), where, p.Name),
				Desc: mcpPropDesc(f.Help, f.Flag), Default: f.Default,
			})
			continue
		}
		// a const pins the query param for the CLI; the MCP surface exposes
		// it as an optional property whose schema default is the pin, so a
		// caller can paginate where the command hard-codes the page
		if cv, isConst := c.Consts[p.Name]; isConst {
			kind := queryParamKind(pt(p, spec), where, p.Name)
			if kind != "int" && kind != "int64" {
				polishFatal("%s: const %s is %s — the MCP surface carries only numeric consts", where, p.Name, kind)
			}
			props = append(props, mcpProp{
				Name: p.Name, Kind: kind,
				Desc:    fmt.Sprintf("the fj command pins this to %d — override to paginate", int64(cv)),
				Default: strconv.FormatInt(int64(cv), 10),
			})
		}
	}
	// a param and a const on the same query param would bind it twice —
	// the const branch above never sees a bound param, so refuse here
	for pn := range c.Consts {
		if _, clash := c.Params[pn]; clash {
			polishFatal("%s: query param %s is bound as both a param and a const", where, pn)
		}
	}
	bodyDef, _, hasBody := mcpBody(where, c, m, spec)
	jns := make([]string, 0, len(c.Body))
	for jn := range c.Body {
		jns = append(jns, jn)
	}
	sort.Strings(jns)
	for _, jn := range jns {
		f := c.Body[jn]
		ps, found := bodyDef.Props[jn]
		if hasBody && !found {
			polishFatal("%s: body field %q not in the body schema", where, jn)
		}
		kind, alias := bodyFieldKind(gt(&ps, spec), spec, where, jn)
		if f.Required {
			// the same rule the CLI's required-half enforces: required is a
			// statement about a text argument; a bool/int always has a value
			switch kind {
			case "string", "stringalias", "time":
			default:
				polishFatal("%s: body field %q is required and is %s — required applies to a text argument", where, jn, kind)
			}
			if f.Default != "" {
				polishFatal("%s: body field %q is required and has a default — the requirement would never bite", where, jn)
			}
		}
		props = append(props, mcpProp{
			Name: f.Flag, Kind: kind, AliasT: alias,
			Desc: mcpPropDesc(f.Help, f.Flag), Required: f.Required, Default: f.Default,
		})
	}
	// property names must be unique within a method — a duplicate (raw or
	// after identifier conversion) would make one of the bindings
	// unreachable from the schema
	raw, conv := map[string]string{}, map[string]string{}
	for _, p := range props {
		if prev := raw[p.Name]; prev != "" {
			polishFatal("%s: property %q is bound twice (arg/param/body flag name collision with %s)", where, p.Name, prev)
		}
		if prev := conv[cc(p.Name)]; prev != "" {
			polishFatal("%s: property %q converts to the same identifier as %q — rename one", where, p.Name, prev)
		}
		raw[p.Name] = p.Name
		conv[cc(p.Name)] = p.Name
	}
	return props
}

func mcpPropDesc(help, fallback string) string {
	if help != "" {
		return help
	}
	return fallback
}

// ─────────────────────────────────────────────────────────────────────────────
// server-surface rendering

func genMCPServer(spec *SwaggerSpec, groups []PolishGroup, ops map[string]polishOpRef) string {
	for _, g := range groups {
		for _, c := range g.Commands {
			mcpOpIndex(g.Name, ops, c.Op)
		}
	}
	var b strings.Builder
	b.WriteString("// Code generated by api/gen from gen/polish.json; DO NOT EDIT.\n\n")
	b.WriteString("package mcp\n\n")
	b.WriteString("import (\n\t\"context\"\n\n\tforgejo \"forgejo.org/client-go\"\n)\n\n")
	b.WriteString("// generatedGroups is the descriptor surface as MCP methods: one group\n")
	b.WriteString("// per polish.json group, one method per command. server.go registers and\n")
	b.WriteString("// dispatches; contract_test.go pins the properties against the descriptor.\n")
	b.WriteString("var generatedGroups = []mcpGroup{\n")
	for _, g := range groups {
		scoped := mcpGroupScope(g.Name, ops, g)
		fmt.Fprintf(&b, "\t{\n\t\tName: %q, Desc: %q, RepoScoped: %t,\n\t\tMethods: []mcpMethod{\n", g.Name, g.Short, scoped)
		for _, c := range g.Commands {
			where := g.Name + "/" + c.Name
			m := ops[c.Op].m
			props := mcpMethodProps(where, c, m, spec)
			fmt.Fprintf(&b, "\t\t\t{\n\t\t\t\tName: %q, Desc: %q, Op: %q,\n", c.Name, c.Short, c.Op)
			fmt.Fprintf(&b, "\t\t\t\tMutating: %t, ArrayRet: %t, RepoScope: %t,\n", mutating(m.Method), returnsArray(m), repoScopedOp(m))
			if len(props) == 0 {
				b.WriteString("\t\t\t\tProps: nil,\n")
			} else {
				b.WriteString("\t\t\t\tProps: []mcpProp{\n")
				for _, p := range props {
					req := ""
					if p.Required {
						req = ", Required: true"
					}
					alias := ""
					if p.AliasT != "" {
						alias = fmt.Sprintf(", AliasT: %q", p.AliasT)
					}
					def := ""
					if p.Default != "" {
						def = fmt.Sprintf(", Default: %q", p.Default)
					}
					fmt.Fprintf(&b, "\t\t\t\t\t{Name: %q, Kind: %q, Desc: %q%s%s%s},\n", p.Name, p.Kind, p.Desc, alias, req, def)
				}
				b.WriteString("\t\t\t\t},\n")
			}
			fmt.Fprintf(&b, "\t\t\t\tHandle: mcp%s%s,\n\t\t\t},\n", pc(g.Name), pc(c.Name))
		}
		b.WriteString("\t\t},\n\t},\n")
	}
	b.WriteString("}\n\n")
	for _, g := range groups {
		for _, c := range g.Commands {
			b.WriteString(genMCPHandler(g.Name+"/"+c.Name, c, ops[c.Op], spec))
		}
	}
	src, err := format.Source([]byte(b.String()))
	if err != nil {
		fmt.Fprintf(os.Stderr, "gen: generated MCP surface does not parse: %v\n", err)
		os.Exit(1)
	}
	return stripUnusedImports(string(src))
}

// genMCPHandler renders one method handler: typed extraction from the
// argument map (mirroring the CLI's flag/arg derivation, requiredness
// included), the SDK call in spec order, and a JSON-ready result.
func genMCPHandler(where string, c PolishCommand, ref polishOpRef, spec *SwaggerSpec) string {
	m := ref.m
	fname := "mcp" + pc(strings.SplitN(where, "/", 2)[0]) + pc(c.Name)

	var b strings.Builder
	fmt.Fprintf(&b, "// %s calls %s and returns the API response for the MCP result.\n", fname, c.Op)
	fmt.Fprintf(&b, "func %s(ctx context.Context, h *Handlers, args map[string]any) (any, error) {\n", fname)

	// required/opt declarations; every declaration introduces a new variable,
	// so := is valid on each line. The extracted vars feed the call assembly
	// below — an extraction without a use would be a descriptor bug the
	// unbound-param refusals catch.
	req := func(kind, name string) string {
		v := mcpSafeVar(where, name)
		switch kind {
		case "string":
			fmt.Fprintf(&b, "\t%s, err := mcpReqString(args, %q, %q)\n\tif err != nil { return nil, err }\n", v, name, where)
		case "int64":
			fmt.Fprintf(&b, "\t%s, err := mcpReqInt(args, %q, %q)\n\tif err != nil { return nil, err }\n", v, name, where)
		default:
			polishFatal("%s: required property %s has unsupported kind %s", where, name, kind)
		}
		return v
	}
	// opt declares an optional property: typed extraction whose wrong-type
	// cases are errors — the schema types the property, and a client that
	// ignores types gets a named refusal, never a coerced value. The
	// descriptor default applies only when the property is absent.
	opt := func(kind, name, def string) string {
		v := mcpSafeVar(where, name)
		ext := ""
		switch kind {
		case "string", "stringalias", "time":
			ext = "mcpOptString"
		case "bool":
			ext = "mcpOptBool"
		case "int64", "int":
			ext = "mcpOptInt"
		case "strslice":
			if def != "" {
				polishFatal("%s: property %s is a list and has a default — unsupported", where, name)
			}
			fmt.Fprintf(&b, "\t%sL, err := mcpStringSlice(args, %q)\n\tif err != nil { return nil, err }\n", v, name)
			return v
		default:
			polishFatal("%s: property %s has unsupported kind %s", where, name, kind)
		}
		if def != "" {
			if kind == "bool" {
				polishFatal("%s: property %s is a bool and has a default — unsupported", where, name)
			}
			has := "has" + strings.ToUpper(v[:1]) + v[1:]
			fmt.Fprintf(&b, "\t%s, %s, err := %s(args, %q)\n\tif err != nil { return nil, err }\n", v, has, ext, name)
			switch kind {
			case "string", "stringalias", "time":
				fmt.Fprintf(&b, "\tif !%s { %s = %q }\n", has, v, def)
			case "int64", "int":
				fmt.Fprintf(&b, "\tif !%s { %s = %s }\n", has, v, def)
			}
			return v
		}
		fmt.Fprintf(&b, "\t%s, _, err := %s(args, %q)\n\tif err != nil { return nil, err }\n", v, ext, name)
		return v
	}

	// owner/repo first: every repo-scoped method needs them and the schema
	// marks them required. They are the handler's own names — no vars.
	repoScoped := repoScopedOp(m)
	if repoScoped {
		fmt.Fprintf(&b, "\towner, err := mcpReqString(args, \"owner\", %q)\n\tif err != nil { return nil, err }\n", where)
		fmt.Fprintf(&b, "\trepo, err := mcpReqString(args, \"repo\", %q)\n\tif err != nil { return nil, err }\n", where)
	}

	// positional args, in descriptor order
	for _, a := range c.Args {
		kind := "string"
		for i := range m.Params {
			p := &m.Params[i]
			if p.Name == a.Name && (p.In == "path" || p.In == "query") {
				kind = pathArgKind(pt(p, spec), where, a.Name)
			}
		}
		req(kind, a.Name)
	}

	// params in spec order
	for i := range m.Params {
		p := &m.Params[i]
		if p.In != "query" {
			continue
		}
		f, ok := c.Params[p.Name]
		if !ok {
			continue
		}
		kind := queryParamKind(pt(p, spec), where, p.Name)
		v := opt(kind, f.Flag, f.Default)
		if kind == "time" {
			fmt.Fprintf(&b, "\t%sV, err := mcpParseTime(%s)\n\tif err != nil { return nil, err }\n", v, v)
		}
	}

	// consts: extracted like params — absent falls back to the pinned value
	// the schema default documents
	cns := make([]string, 0, len(c.Consts))
	for pn := range c.Consts {
		cns = append(cns, pn)
	}
	sort.Strings(cns)
	for _, pn := range cns {
		var cp *Param
		for i := range m.Params {
			if m.Params[i].Name == pn && m.Params[i].In == "query" {
				cp = &m.Params[i]
				break
			}
		}
		if cp == nil {
			polishFatal("%s: const %s names no query param of %s", where, pn, c.Op)
		}
		opt(queryParamKind(pt(cp, spec), where, pn), pn, strconv.FormatInt(int64(c.Consts[pn]), 10))
	}

	// body fields, deterministic order; conversions after all declarations
	bodyDef, bodyGo, hasBody := mcpBody(where, c, m, spec)
	jns := make([]string, 0, len(c.Body))
	for jn := range c.Body {
		jns = append(jns, jn)
	}
	sort.Strings(jns)
	type conv struct{ text string }
	var convs []conv
	for _, jn := range jns {
		f := c.Body[jn]
		ps, found := bodyDef.Props[jn]
		if hasBody && !found {
			polishFatal("%s: body field %q not in the body schema", where, jn)
		}
		kind, alias := bodyFieldKind(gt(&ps, spec), spec, where, jn)
		var v string
		if f.Required {
			// the handler refuses before the call, like the CLI's requiredText;
			// the kinds derivation refuses a non-text required field, so the
			// extraction is always the string form (time/alias convert below)
			v = req("string", f.Flag)
		} else {
			v = opt(kind, f.Flag, f.Default)
		}
		switch kind {
		case "time":
			convs = append(convs, conv{fmt.Sprintf("\t%sV, err := mcpParseTime(%s)\n\tif err != nil { return nil, err }\n", v, v)})
		case "stringalias":
			convs = append(convs, conv{fmt.Sprintf("\tvar %sP *forgejo.%s\n\tif %s != \"\" { alias := forgejo.%s(%s); %sP = &alias }\n", v, alias, v, alias, v, v)})
		}
	}
	for _, cv := range convs {
		b.WriteString(cv.text)
	}

	// the call, in spec order — mirrors genPolishCommand's assembly
	queryCallArg := func(kind, v string) string {
		switch kind {
		case "time":
			return "mcpTimeVal(" + v + "V)"
		case "strslice":
			return v + "L"
		case "int":
			return "int(" + v + ")"
		}
		return v
	}
	var callArgs []string
	for i := range m.Params {
		p := &m.Params[i]
		switch p.In {
		case "path":
			switch {
			case p.Name == "owner" || (repoScoped && p.Name == "username"):
				callArgs = append(callArgs, "owner")
			case p.Name == "repo" || (repoScoped && p.Name == "reponame"):
				callArgs = append(callArgs, "repo")
			default:
				if _, isArg := argNamed(c.Args, p.Name); isArg {
					callArgs = append(callArgs, mcpSafeVar(where, p.Name))
				} else if _, ok := c.Params[p.Name]; ok {
					polishFatal("%s: path param %s is bound as a flag — the MCP schema carries path params as args only", where, p.Name)
				} else {
					polishFatal("%s: path param %s unbound — declare an arg", where, p.Name)
				}
			}
		case "query":
			if _, isArg := argNamed(c.Args, p.Name); isArg {
				// a query param bound as a positional arg — the var the args
				// section already declared
				callArgs = append(callArgs, mcpSafeVar(where, p.Name))
			} else if f, ok := c.Params[p.Name]; ok {
				callArgs = append(callArgs, queryCallArg(queryParamKind(pt(p, spec), where, p.Name), mcpSafeVar(where, f.Flag)))
			} else if _, isConst := c.Consts[p.Name]; isConst {
				callArgs = append(callArgs, queryCallArg(queryParamKind(pt(p, spec), where, p.Name), mcpSafeVar(where, p.Name)))
			} else {
				polishFatal("%s: query param %s unbound — bind a param or a const", where, p.Name)
			}
		case "body":
			lit := "&" + bodyGo + "{"
			allJns := make([]string, 0, len(c.Body)+len(c.BodyConst))
			for jn := range c.Body {
				allJns = append(allJns, jn)
			}
			for jn := range c.BodyConst {
				allJns = append(allJns, jn)
			}
			sort.Strings(allJns)
			for _, jn := range allJns {
				if cv, ok := c.BodyConst[jn]; ok {
					lit += fmt.Sprintf("\n\t\t%s: %q,", goFieldName(jn), cv)
					continue
				}
				f := c.Body[jn]
				ps, found := bodyDef.Props[jn]
				if !found {
					polishFatal("%s: body field %q not in the body schema", where, jn)
				}
				kind, _ := bodyFieldKind(gt(&ps, spec), spec, where, jn)
				v := mcpSafeVar(where, f.Flag)
				switch kind {
				case "time":
					lit += fmt.Sprintf("\n\t\t%s: %sV,", goFieldName(jn), v)
				case "stringalias":
					lit += fmt.Sprintf("\n\t\t%s: %sP,", goFieldName(jn), v)
				case "int":
					lit += fmt.Sprintf("\n\t\t%s: int(%s),", goFieldName(jn), v)
				default:
					lit += fmt.Sprintf("\n\t\t%s: %s,", goFieldName(jn), v)
				}
			}
			if len(allJns) > 0 {
				lit += "\n\t}"
			} else {
				lit += "}"
			}
			callArgs = append(callArgs, lit)
		}
	}

	callStr := fmt.Sprintf("h.Client.%s.%s(ctx", serviceField(ref.svc), pc(m.OpID))
	if len(callArgs) > 0 {
		callStr += ", " + strings.Join(callArgs, ", ")
	}
	callStr += ")"

	if m.HasRet {
		fmt.Fprintf(&b, "\tres, _, err := %s\n\tif err != nil { return nil, err }\n", callStr)
		if returnsArray(m) {
			fmt.Fprintf(&b, "\tif res == nil { res = %s{} }\n", mcpArrayNormType(m))
		}
		fmt.Fprintf(&b, "\treturn res, nil\n")
	} else {
		// inline in the if: valid whether or not err was already declared
		fmt.Fprintf(&b, "\tif _, err := %s; err != nil { return nil, err }\n\treturn mcpOK(), nil\n", callStr)
	}
	b.WriteString("}\n\n")
	return b.String()
}

// mcpArrayNormType derives the empty-normalization type for an array return:
// a definition-backed array becomes its forgejo type; a primitive array
// keeps the verbatim SDK type.
func mcpArrayNormType(m MD) string {
	elem := strings.TrimPrefix(m.RetTy, "[]")
	elem = strings.TrimPrefix(elem, "*")
	if elem != "" && elem[0] >= 'A' && elem[0] <= 'Z' {
		return "[]forgejo." + elem
	}
	return m.RetTy
}

// ─────────────────────────────────────────────────────────────────────────────
// integration-table rendering — the same plan as the CLI suite

// mcpFailTokenRe finds the argument a refusal names: a quoted flag or an
// --flag form. The MCP surface refuses by argument name, so the harness
// asserts the token, not the CLI's wording.
var mcpFailTokenRe = regexp.MustCompile(`"(\w[\w-]*)"|--(\w[\w-]*)`)

// mcpEmptyKind classifies how a case asserts emptiness: a bare array, or a
// named entries field of an object response. An emptiness that is neither
// cannot be asserted on the MCP surface.
func mcpEmptyKind(where string, c PolishCommand, m MD) string {
	if returnsArray(m) {
		return "array"
	}
	if c.Entries != nil {
		return "entries:" + goFieldName(c.Entries.Field)
	}
	polishFatal("%s: the empty expectation is neither an array return nor an entries field — the MCP surface cannot assert it", where)
	return ""
}

// mcpCaseArgs derives the case's argument map: positional args by param
// name, flags by flag name. Every key must name a property of the method.
func mcpCaseArgs(where string, c PolishCommand, m MD, spec *SwaggerSpec, tc polishCase) map[string]string {
	props := mcpMethodProps(where, c, m, spec)
	valid := map[string]bool{}
	for _, p := range props {
		valid[p.Name] = true
	}
	args := map[string]string{}
	for i, a := range c.Args {
		if i >= len(tc.Args) {
			polishFatal("%s: the plan carries fewer positional values than the command has args", where)
		}
		args[a.Name] = tc.Args[i]
	}
	for _, kv := range tc.Flags {
		name := strings.TrimPrefix(kv[0], "--")
		if !valid[name] {
			polishFatal("%s: case flag %q names no property of the method", where, name)
		}
		args[name] = kv[1]
	}
	return args
}

// mcpExpectTokenRe matches a {Field}/{Unique}/{ID} placeholder in a plan
// expect entry.
var mcpExpectTokenRe = regexp.MustCompile(`\{[A-Za-z]+\}`)

// mcpReadExpect keeps the expect entries the MCP surface can assert: a
// resolved {Field}/{Unique} token must appear in the JSON response, while
// rendered fragments (#-prefixed ids, printf decor) assert nothing here.
// {ID} exists only on the CLI's stdout. A read case left with neither
// tokens, an after-check, nor an emptiness assertion is refused — silently
// counting it as "asserted" would be a green test that covers nothing.
func mcpReadExpect(where string, expects []string, mutating, hasAfter, hasEmpty bool) []string {
	var out []string
	for _, e := range expects {
		if strings.Contains(e, "{ID}") || !mcpExpectTokenRe.MatchString(e) {
			continue
		}
		out = append(out, e)
	}
	if !mutating && !hasAfter && !hasEmpty && len(out) == 0 {
		polishFatal("%s: a read case asserts nothing the MCP surface can carry — every expect entry is CLI-render decor; give it a token expect or an after-check", where)
	}
	return out
}

// mcpFailToken extracts and validates the argument a refusal names.
func mcpFailToken(where, fail string, c PolishCommand, m MD, spec *SwaggerSpec) string {
	mt := mcpFailTokenRe.FindStringSubmatch(fail)
	tok := ""
	if mt != nil {
		tok = mt[1]
		if tok == "" {
			tok = mt[2]
		}
	}
	for _, p := range mcpMethodProps(where, c, m, spec) {
		if p.Name == tok {
			return tok
		}
	}
	polishFatal("%s: fail text %q names no argument of the command — the MCP surface refuses by argument name", where, fail)
	return ""
}

// goAfterNamed renders an after-check for the named harness type; the CLI
// table and the MCP table share the same shape.
func goAfterNamed(typeName string, a *polishAfter) string {
	if a == nil {
		return "nil"
	}
	return fmt.Sprintf("&%s{Path: %q, Query: %s, Status: %d, Contains: %q, RowCount: %t}",
		typeName, a.Path, goPairs(a.Query), a.Status, a.Contains, a.RowCount)
}

// genMCP renders both MCP outputs: the server surface and the integration
// table. The table is planned once — the same plan the CLI suite renders.
func genMCP(spec *SwaggerSpec, pd PolishDescriptor) (string, string) {
	ops := map[string]polishOpRef{}
	for svc, methods := range groupByService(spec) {
		for _, m := range methods {
			ops[m.OpID] = polishOpRef{svc, m}
		}
	}
	server := genMCPServer(spec, pd.Groups, ops)
	cases := planPolishTests(spec, pd)
	test := genMCPTests(spec, pd.Groups, ops, cases)
	return server, test
}

func genMCPTests(spec *SwaggerSpec, groups []PolishGroup, ops map[string]polishOpRef, cases []polishCase) string {
	var b strings.Builder
	b.WriteString("// Code generated by api/gen from gen/polish.json; DO NOT EDIT.\n\n")
	b.WriteString("package integration\n\n")
	b.WriteString("import \"testing\"\n\n")
	b.WriteString("// mcpCases: one entry per `test` block, in descriptor order — the same\n")
	b.WriteString("// plan as the CLI table, rendered for the MCP surface. The harness\n")
	b.WriteString("// (mcp_case_test.go) resolves placeholders, converts values by the\n")
	b.WriteString("// method's property kinds, and asserts through the in-memory transport.\n")
	b.WriteString("var mcpCases = []mcpCase{\n")
	cursor := 0
	for _, g := range groups {
		for _, c := range g.Commands {
			for si := 0; si < 1+len(c.Also); si++ {
				if cursor >= len(cases) {
					polishFatal("%s/%s: more commands than planned cases", g.Name, c.Name)
				}
				tc := cases[cursor]
				cursor++
				where := tc.Name
				m := ops[c.Op].m
				emptyKind := ""
				if len(tc.Expect) == 1 && c.Empty != "" && tc.Expect[0] == c.Empty {
					emptyKind = mcpEmptyKind(where, c, m)
				}
				failToken := ""
				if tc.Fail != "" {
					failToken = mcpFailToken(where, tc.Fail, c, m, spec)
				}
				args := mcpCaseArgs(where, c, m, spec, tc)
				expect := mcpReadExpect(where, tc.Expect, tc.Mutating, tc.After != nil, emptyKind != "")
				needs := tc.Needs
				if needs == "" {
					needs = "0"
				}
				// deterministic key order for the args map
				keys := make([]string, 0, len(args))
				for k := range args {
					keys = append(keys, k)
				}
				sort.Strings(keys)
				fmt.Fprintf(&b, "\t{Name: %q, Args: map[string]string{", tc.Name)
				for i, k := range keys {
					if i > 0 {
						b.WriteString(", ")
					}
					fmt.Fprintf(&b, "%q: %q", k, args[k])
				}
				fmt.Fprintf(&b, "}, Needs: %s, Mutating: %t, EmptyKind: %q, ArrayRet: %t, Expect: %s, After: %s, FailToken: %q},\n",
					needs, tc.Mutating, emptyKind, returnsArray(m), goStringSlice(expect), goAfterNamed("mcpAfter", tc.After), failToken)
			}
		}
	}
	if cursor != len(cases) {
		polishFatal("the plan carries %d cases but the descriptor walks only %d", len(cases), cursor)
	}
	b.WriteString("}\n\n")
	b.WriteString("// TestGenerated_MCPCalls proves every descriptor-driven MCP method\n")
	b.WriteString("// against a live instance through the in-memory transport: the JSON\n")
	b.WriteString("// response, refusal tokens, emptiness kinds, and raw-API post-conditions.\n")
	b.WriteString("func TestGenerated_MCPCalls(t *testing.T) {\n")
	b.WriteString("\tskipIfNoInstance(t)\n")
	b.WriteString("\tfor _, c := range mcpCases {\n")
	b.WriteString("\t\tt.Run(c.Name, func(t *testing.T) { runMCPCase(t, c) })\n")
	b.WriteString("\t}\n")
	b.WriteString("}\n")
	src, err := format.Source([]byte(b.String()))
	if err != nil {
		fmt.Fprintf(os.Stderr, "gen: generated MCP tests do not parse: %v\n", err)
		os.Exit(1)
	}
	return string(src)
}
