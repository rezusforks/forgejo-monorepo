package main

// Dotted column bindings (`Parent.Child`) cross a $ref parent, which the SDK
// renders as a pointer. Upstream v18 made PullReviewComment.Resolver nil for
// open conversations — the bare `it.Resolver.Login` printf argument panicked
// the whole `fj review comments` command. The generator now rewrites every
// dotted binding into a nil-guarded local; this test pins that rewrite so no
// future dotted column can render a bare deref again.

import (
	"regexp"
	"strings"
	"testing"
)

var (
	// a two-hop field access in printf-argument position — the shape that
	// panicked before the guard existed
	bareDottedRe = regexp.MustCompile(`fmt\.Printf\([^)]*(?:it|res)\.[A-Z]\w*\.[A-Z]\w*`)
	// the guarded-local prelude the generator must emit instead
	guardedLocalRe = regexp.MustCompile(`v[A-Z]\w+ := func\(\) (?:string|int64|bool) \{ if (?:it|res)\.[A-Z]\w+ != nil \{ return (?:int64\()?(?:it|res)\.[A-Z]\w+\.[A-Z]\w+\)? \}`)
)

func TestDottedBindingsRenderNilGuarded(t *testing.T) {
	spec := loadSpec(t)
	pd := loadPolishDescriptorForTest(t)
	src := genPolished(spec, pd.Groups)

	dotted := 0
	for _, g := range pd.Groups {
		for ci := range g.Commands {
				c := &g.Commands[ci]
			for _, col := range dottedColumns(c) {
				dotted++
				if !strings.Contains(src, col) {
					t.Errorf("dotted binding %q: declared in the descriptor but absent from the rendered layer", col)
				}
			}
		}
	}
	if dotted == 0 {
		t.Fatal("the descriptor declares no dotted bindings — this test proves nothing")
	}

	guards := len(guardedLocalRe.FindAllString(src, -1))
	if guards < dotted {
		t.Errorf("%d dotted bindings declared, %d nil-guarded locals rendered — a dotted column would panic on a nil parent (live: v18 review comments with an open conversation)", dotted, guards)
	}

	for _, line := range strings.Split(src, "\n") {
		if bareDottedRe.MatchString(line) {
			t.Errorf("bare two-hop deref survived in %q — printf arguments must use the guarded local", strings.TrimSpace(line))
		}
	}
}

// dottedColumns lists the `Parent.Child` bindings the descriptor's row/lines/
// entries render, as the generator receives them.
func dottedColumns(c *PolishCommand) []string {
	var out []string
	collect := func(cols []string) {
		for _, col := range cols {
			if strings.Contains(col, ".") {
				out = append(out, col)
			}
		}
	}
	if c.Row != nil {
		collect(c.Row.Columns)
	}
	if c.Entries != nil {
		collect(c.Entries.Columns)
	}
	for _, ln := range c.Lines {
		collect(ln.Columns)
	}
	return out
}
