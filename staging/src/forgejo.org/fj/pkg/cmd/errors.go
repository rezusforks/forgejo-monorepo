package cmd

// The fj error and usage surface (issue #178).
//
// Two failures must never look alike: OUR git/flag/argument broke, and THE
// SERVER'S git broke. Until now both arrived as one flat string with the HTTP
// status buried mid-sentence ("…: 500 exit status 128 - error: Could not read
// …"), so a server-side 500 read as fj failing to parse a commit — the bytes
// took an external recording proxy to identify as upstream.
//
// One place enforces all of it:
//   - status + method + path lead on their own line, origin named, so the body
//     is read after the source is known;
//   - the body is printed exactly once (cobra's "Error:" line and main's print
//     were the same error twice);
//   - a runtime API error never drags in the usage block — usage implies a
//     usage problem, and printing it over a server 500 is a false accusation;
//   - flag/argument errors get THAT command's one-line usage, not the generic
//     tree dump;
//   - required flags are visible in the command listing and in --help, read
//     from cobra's own required-flagging so listing and enforcement cannot
//     disagree.
//
// cmd/fj calls ExecuteRoot. Nothing else prints an error.

import (
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"text/template"

	forgejo "forgejo.org/client-go"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// requiredText is the empty half of the descriptor's `required`, called by every
// generated polished command. The absent half is cobra's required-flagging, which
// the surface also reads for the listing, --help and the usage line; this covers
// the flag being present with an empty value, which no default can express and
// cobra does not check. The wording is the one the descriptor's own help text
// already states ("… (required)"), so a refusal reads the same as before — the
// difference is that it now comes with the command's one-line usage (#178).
//
// It is a helper, not a client-wide rule on required flags, because the server
// accepts an empty value for some required params: GET
// /repos/{owner}/{repo}/contents/{filepath} with an empty filepath lists the
// repository root. Whether a value may be empty is the descriptor's decision,
// field by field.
func requiredText(c *cobra.Command, flag, value string) error {
	if value != "" {
		return nil
	}
	return &flagErr{cmd: c, cause: fmt.Errorf("--%s is required", flag)}
}

// flagErr marks a usage-level failure (bad, unknown or missing flag/argument).
// It is the only error class that earns a usage block.
type flagErr struct {
	cmd   *cobra.Command
	cause error
}

func (f *flagErr) Error() string { return f.cause.Error() }

// Unwrap keeps the original error reachable — the integration harness matches
// on the underlying failure and must keep working unchanged.
func (f *flagErr) Unwrap() error { return f.cause }

// usageTemplate is cobra's default with two additions: {{useLine}} renders the
// usage line with the command's required flags inside it, {{reqInline}} renders
// them inline in the command listing. Written once on the root, so the generated
// tree, the polished groups and the hand-written commands render identically.
const usageTemplate = `Usage:{{if .Runnable}}
  {{useLine .}}{{end}}{{if .HasAvailableSubCommands}}
  {{.CommandPath}} [command]{{end}}{{if gt (len .Aliases) 0}}

Aliases:
  {{.NameAndAliases}}{{end}}{{if .HasExample}}

Examples:
{{.Example}}{{end}}{{if .HasAvailableSubCommands}}

Available Commands:{{range .Commands}}{{if (or .IsAvailableCommand (eq .Name "help"))}}
  {{rpad .Name .NamePadding}}  {{reqInline .}}{{.Short}}{{end}}{{end}}{{end}}{{if requiredFlagUsages .}}

Required Flags:
{{requiredFlagUsages . | trimTrailingWhitespaces}}{{end}}{{if optionalFlagUsages .}}

Flags:
{{optionalFlagUsages . | trimTrailingWhitespaces}}{{end}}{{if .HasAvailableInheritedFlags}}

Global Flags:
{{.InheritedFlags.FlagUsages | trimTrailingWhitespaces}}{{end}}{{if .HasHelpSubCommands}}

Additional help topics:{{range .Commands}}{{if .IsAdditionalHelpTopicCommand}}
  {{rpad .CommandPath .CommandPathPadding}} {{.Short}}{{end}}{{end}}{{end}}{{if .HasAvailableSubCommands}}

Use "{{.CommandPath}} [command] --help" for more information about a command.{{end}}
`

// installErrorSurface wires the contract onto the root: cobra stops printing (it
// was the second copy), every flag-level failure is typed, and required-flag
// validation is performed here so its error carries the command that needs it.
// It returns a function reporting a mistyped subcommand, if the run produced one
// (see the help hook below).
func installErrorSurface(root *cobra.Command) func() error {
	root.SilenceUsage = true
	root.SilenceErrors = true
	root.PersistentFlags().BoolP("verbose", "v", false,
		"on an API error, dump the HTTP status, headers and raw response body")
	root.SetFlagErrorFunc(func(c *cobra.Command, err error) error {
		return &flagErr{cmd: c, cause: err}
	})
	// cobra validates required flags itself, but it does not route that error
	// through FlagErrorFunc, so it arrives without the command that needs it.
	// cobra runs a persistent pre-run before its own validation and returns on
	// it, so both jobs belong here: adopt -r into the generated owner/repo pair,
	// then run the same check and type its error with the command.
	root.PersistentPreRunE = func(c *cobra.Command, _ []string) error {
		adoptRepoFlag(c)
		if err := c.ValidateRequiredFlags(); err != nil {
			return &flagErr{cmd: c, cause: err}
		}
		return nil
	}
	cobra.AddTemplateFuncs(template.FuncMap{
		"useLine":            useLine,
		"reqInline":          reqInline,
		"requiredFlagUsages": requiredFlagUsages,
		"optionalFlagUsages": optionalFlagUsages,
	})
	root.SetUsageTemplate(usageTemplate)

	// Cobra's argument validators (ExactArgs, MinimumNArgs, …) return plain
	// errors, so "accepts 2 arg(s), received 0" reached printError untyped and
	// printed no usage — while every other usage error did. Wrapping each
	// command's OWN validator types it with that command, keeping the validator
	// cobra chose. Only commands that declare one are wrapped: cobra reaches for
	// legacyArgs / ArbitraryArgs when Args is nil, and that path carries the
	// root's "unknown command" behaviour and the bare-group help, neither of
	// which this may change. Cobra reads c.Args again at run time and calls it
	// with the executed command, so the wrapper's inner call gets the same pair.
	walkCommands(root, func(c *cobra.Command) {
		inner := c.Args
		if inner == nil {
			return
		}
		c.Args = func(cmd *cobra.Command, args []string) error {
			if err := inner(cmd, args); err != nil {
				return &flagErr{cmd: cmd, cause: err}
			}
			return nil
		}
	})

	// cobra only rejects a stray argument on the ROOT (legacyArgs); below it a
	// mistyped subcommand falls into flag.ErrHelp, and ExecuteC always renders
	// help for that — on stdout, exit 0. The help renderer is therefore the one
	// place that can tell the two cases apart: help was asked for (print it), or
	// nothing matched (print nothing, record the error). A func set on the root is
	// inherited by every command, so the whole tree shares one decision.
	stray := error(nil)     // one process, one executed command: one slot is enough
	help := root.HelpFunc() // cobra's own renderer, captured before overriding
	root.SetHelpFunc(func(c *cobra.Command, a []string) {
		if err := straySubcommand(c); err != nil {
			stray = err
			return
		}
		help(c, a)
	})
	return func() error { return stray }
}

// ExecuteRoot runs the tree and prints any failure exactly once, in the shape
// above. It returns the process exit code; the caller must not print again.
func ExecuteRoot(root *cobra.Command) int {
	mistyped := installErrorSurface(root)
	cmd, err := root.ExecuteC()
	if err == nil {
		// A mistyped subcommand is not an error for cobra below the root: it
		// landed in the group's help and would exit 0, so the help renderer
		// recorded it instead (installErrorSurface).
		if stray := mistyped(); stray != nil {
			printError(os.Stderr, cmd, stray)
			return 1
		}
		return 0
	}
	printError(os.Stderr, cmd, err)
	return 1
}

// walkCommands visits every command in the tree. Cobra exposes no traversal of
// its own, and the surface must reach each command to wire it identically.
func walkCommands(c *cobra.Command, fn func(*cobra.Command)) {
	fn(c)
	for _, sub := range c.Commands() {
		walkCommands(sub, fn)
	}
}

// straySubcommand reports a leftover positional on a command that cannot be
// run: the argument that should have been a subcommand name. Explicit help
// (--help, a bare group) leaves no positional and is not a mistake.
func straySubcommand(c *cobra.Command) error {
	if c == nil || c.Runnable() || !c.HasSubCommands() {
		return nil
	}
	for _, a := range c.Flags().Args() {
		if a != "" {
			return &flagErr{cmd: c, cause: fmt.Errorf("unknown command %q for %q%s", a, c.CommandPath(), suggestions(c, a))}
		}
	}
	return nil
}

// suggestions reuses cobra's own fuzzy matcher so the hint is the one the root
// command would have given.
func suggestions(c *cobra.Command, arg string) string {
	s := c.SuggestionsFor(arg)
	if len(s) == 0 {
		return ""
	}
	out := "\n\nDid you mean this?"
	for _, name := range s {
		out += "\n\t" + name
	}
	return out
}

// printError renders one error to stderr. stdout stays clean for pipes.
func printError(w io.Writer, cmd *cobra.Command, err error) {
	var fe *flagErr
	if errors.As(err, &fe) {
		target := cmd
		if fe.cmd != nil {
			target = fe.cmd
		}
		fmt.Fprintf(w, "error: %v\n", fe.cause)
		fmt.Fprintf(w, "usage: %s\n", oneLineUsage(target))
		return
	}

	var apiErr *forgejo.ErrorResponse
	if errors.As(err, &apiErr) {
		printAPIError(w, cmd, apiErr)
		return
	}

	fmt.Fprintf(w, "error: %v\n", err)
}

// printAPIError: request line first (method, path, status, WHO failed), then
// the server's body once, indented so a multi-line git message cannot read as a
// second error or as fj's own output.
func printAPIError(w io.Writer, cmd *cobra.Command, e *forgejo.ErrorResponse) {
	method, path := "?", "?"
	if e.Response != nil && e.Response.Request != nil {
		method = e.Response.Request.Method
		if u := e.Response.Request.URL; u != nil {
			path = u.Path
			if u.RawQuery != "" {
				path += "?" + u.RawQuery
			}
		}
	}
	status := e.Status()

	// -v/--verbose: dump status + headers + body byte-for-byte. Until now the
	// only way to see the raw bytes was an external recording proxy.
	if isVerbose(cmd) {
		fmt.Fprintf(w, "%s %s -> HTTP %d\n", method, path, status)
		if e.Response != nil {
			names := make([]string, 0, len(e.Response.Header))
			for name := range e.Response.Header {
				names = append(names, name)
			}
			sort.Strings(names) // a dump must be reproducible across runs
			for _, name := range names {
				fmt.Fprintf(w, "  %s: %s\n", name, strings.Join(e.Response.Header[name], ", "))
			}
		}
		if n := len(e.RawBody); n > 0 {
			w.Write(e.RawBody)
			if e.RawBody[n-1] != '\n' {
				fmt.Fprintln(w)
			}
		}
		return
	}

	// 5xx names the server, 4xx names the request. A server-side git failure
	// can then never be mistaken for fj's own git.
	origin := "request rejected"
	if status >= 500 {
		origin = "server error"
	}
	fmt.Fprintf(w, "%s %s -> HTTP %d (%s)\n", method, path, status, origin)

	body := strings.TrimSpace(string(e.RawBody))
	if body == "" {
		body = strings.TrimSpace(e.Message)
	}
	if body != "" {
		fmt.Fprintf(w, "server said: %s\n", indentBody(body))
	}
}

func indentBody(body string) string {
	lines := strings.Split(body, "\n")
	for i, l := range lines {
		if i > 0 {
			lines[i] = "  " + strings.TrimLeft(l, " ")
		}
	}
	return strings.Join(lines, "\n")
}

// isVerbose reads -v/--verbose off the command that ran rather than a package
// global, so the flag is only ever what that invocation said.
func isVerbose(c *cobra.Command) bool {
	if c == nil {
		return false
	}
	f := c.Flags().Lookup("verbose")
	return f != nil && f.Value.String() == "true"
}

// oneLineUsage is the whole usage a flag error needs: this command, its
// positional shape, and the flags the call cannot omit. The full cobra block
// lists every optional flag and sibling command as well, which is why
// discovering the real flag names cost a round-trip to a live instance.
func oneLineUsage(c *cobra.Command) string {
	if c == nil {
		return "fj <command> [flags]"
	}
	if c.Runnable() {
		return useLine(c)
	}
	line := c.CommandPath()
	if c.HasAvailableSubCommands() {
		line += " [command]"
	}
	return line
}

// useLine composes cobra's own usage line with the required flags inserted
// before its [flags] suffix: `fj api repo get --owner <string> --repo <string>
// [flags]`. cobra's UseLine cannot carry them, which is why the listing and the
// usage line use this one composition.
func useLine(c *cobra.Command) string {
	line := c.CommandPath()
	if use := c.Use; use != "" && use != c.Name() {
		line += " " + strings.TrimPrefix(use, c.Name()+" ")
	}
	if req := requiredFlags(c); len(req) > 0 {
		line += " " + strings.Join(req, " ")
	}
	if c.HasAvailableFlags() && !c.DisableFlagsInUseLine && !strings.Contains(line, "[flags]") {
		line += " [flags]"
	}
	return line
}

// requiredFlags renders a command's required flags as they must be typed:
// --basehead <string>, --files. Bool flags take no value.
func requiredFlags(c *cobra.Command) []string {
	var out []string
	c.Flags().VisitAll(func(f *pflag.Flag) {
		if !isRequiredFlag(f) {
			return
		}
		if f.Value.Type() == "bool" {
			out = append(out, "--"+f.Name)
		} else {
			out = append(out, fmt.Sprintf("--%s <%s>", f.Name, f.Value.Type()))
		}
	})
	return out
}

// isRequiredFlag reads cobra's own required flagging — the annotation
// MarkFlagRequired writes and ValidateRequiredFlags reads. Listing, help, usage
// line and enforcement therefore cannot diverge.
func isRequiredFlag(f *pflag.Flag) bool {
	a := f.Annotations[cobra.BashCompOneRequiredFlag]
	return len(a) > 0 && a[0] == "true"
}

// reqInline is the usage-template view of requiredFlags: "[--owner <string>
// --repo <string>]" after the command, or nothing when it has none.
func reqInline(c *cobra.Command) string {
	req := requiredFlags(c)
	if len(req) == 0 {
		return ""
	}
	return "[" + strings.Join(req, " ") + "] "
}

// requiredFlagUsages / optionalFlagUsages split --help into the flags the call
// cannot omit and the ones it can. A required path param was previously
// indistinguishable from an optional query param in the same flat list, so the
// first wrong guess cost a live round-trip (#178).
func requiredFlagUsages(c *cobra.Command) string {
	return flagUsagesWhere(c, true)
}

func optionalFlagUsages(c *cobra.Command) string {
	return flagUsagesWhere(c, false)
}

// flagUsagesWhere renders the selected half of the command's own flags through
// pflag itself, so the grouped sections keep pflag's exact layout.
func flagUsagesWhere(c *cobra.Command, want bool) string {
	fs := pflag.NewFlagSet(c.DisplayName(), pflag.ContinueOnError)
	c.LocalFlags().VisitAll(func(f *pflag.Flag) {
		if !f.Hidden && isRequiredFlag(f) == want {
			fs.AddFlag(f)
		}
	})
	return fs.FlagUsages()
}

// adoptRepoFlag lets -r/--repo (owner/name) satisfy a generated command's owner
// and repo path params. The generated `fj api` tree carries its own
// --owner/--repo flags, so `-r tibrez/rhesadox` was rejected outright there
// while every polished command accepted it — the same input, two surfaces
// (#178).
//
// It only runs for a command that owns its own --repo flag. On a command that
// does not (the polished surface), the repo flag IS the persistent one and
// rewriting it would corrupt the owner/name value that resolveClient splits
// itself. Whether the value arrived as `-r x/y` or `--repo x/y` does not matter:
// a repo name never contains a slash, so a slash means owner/name was meant.
func adoptRepoFlag(c *cobra.Command) {
	local := c.LocalFlags().Lookup("repo")
	if local == nil {
		// upstream's alias spelling (v18 project paths): a command declaring
		// username/reponame instead of owner/repo is fed from the persistent
		// -r — there is no local flag to shadow it (a different name cannot
		// take the r shorthand), so the split happens here, before validation.
		if c.LocalFlags().Lookup("reponame") != nil {
			if owner, repo, ok := splitOwnerRepo(flagRepo); ok {
				if f := c.Flags().Lookup("username"); f != nil && !c.Flags().Changed("username") {
					_ = c.Flags().Set("username", owner)
				}
				_ = c.Flags().Set("reponame", repo)
			}
		}
		return
	}
	owner, repo, ok := splitOwnerRepo(local.Value.String())
	if !ok {
		return
	}
	if f := c.Flags().Lookup("owner"); f != nil && !c.Flags().Changed("owner") {
		_ = c.Flags().Set("owner", owner)
	}
	// The repo part always wins: a flag named repo holds a repo name, and the
	// value it was given was an owner/name pair.
	_ = c.Flags().Set("repo", repo)
}

func splitOwnerRepo(s string) (string, string, bool) {
	parts := strings.SplitN(s, "/", 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", "", false
	}
	return parts[0], parts[1], true
}
