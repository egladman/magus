package buzz

import (
	"cmp"
	"slices"

	"github.com/egladman/magus/libs/gopherbuzz/ast"
	"github.com/egladman/magus/libs/gopherbuzz/types"
)

// use records what the program does with a name.
type use uint8

const (
	useRead use = 1 << iota
	useAssigned
)

// scopeEntry is one name in scope.
type scopeEntry struct {
	typ     types.Type
	isConst bool
	// varDecl marks a local `var`, which something must write to.
	varDecl bool
	// tracked marks a local that something must use.
	tracked bool
	uses    use
	// optional and nonOptional record what the declaration says about null, which
	// types erase. Neither is set when the declaration proves nothing.
	optional    bool
	nonOptional bool
	// immutableObj marks a final bound to an object literal without `mut`.
	immutableObj bool
	// module marks a module's import, whose members take a backslash.
	module bool
	pos    ast.Pos
	name   string
}

func (c *checker) pushScope() { c.scopes = append(c.scopes, map[string]scopeEntry{}) }

// popScope closes the innermost scope and reports the locals nothing needed.
func (c *checker) popScope() {
	c.reportLocals("local %q is declared `var` but is never assigned; declare it `final`", func(e scopeEntry) bool {
		return e.varDecl && e.uses&useAssigned == 0
	})
	// Upstream accepts a local that is written and never read.
	c.reportLocals("local %q is never used; remove it or rename it with a leading underscore", func(e scopeEntry) bool {
		return e.tracked && e.uses == 0
	})
	c.dropScope()
}

// dropScope closes the innermost scope and reports nothing.
func (c *checker) dropScope() { c.scopes = c.scopes[:len(c.scopes)-1] }

// reportLocals reports the innermost scope's entries that fail, in source order.
func (c *checker) reportLocals(format string, fails func(scopeEntry) bool) {
	var found []scopeEntry
	for _, e := range c.scopes[len(c.scopes)-1] {
		if fails(e) {
			found = append(found, e)
		}
	}
	slices.SortFunc(found, func(a, b scopeEntry) int {
		return cmp.Or(cmp.Compare(a.pos.Line, b.pos.Line), cmp.Compare(a.pos.Col, b.pos.Col))
	})
	for _, e := range found {
		c.errorf(e.pos, format, e.name)
	}
}

func (c *checker) define(name string, typ types.Type, isConst bool) {
	c.bind(name, scopeEntry{typ: typ, isConst: isConst})
}

func (c *checker) bind(name string, e scopeEntry) { c.scopes[len(c.scopes)-1][name] = e }

// atTopLevel reports whether the innermost scope is the global one.
func (c *checker) atTopLevel() bool { return len(c.scopes) == 1 }

func (c *checker) lookup(name string) (scopeEntry, bool) {
	for i := len(c.scopes) - 1; i >= 0; i-- {
		if e, ok := c.scopes[i][name]; ok {
			return e, true
		}
	}
	return c.baseEntry(name)
}

// mark records a use of name. A builtin or imported name needs no record.
func (c *checker) mark(name string, u use) {
	for i := len(c.scopes) - 1; i >= 0; i-- {
		e, ok := c.scopes[i][name]
		if !ok {
			continue
		}
		if e.uses&u == 0 {
			e.uses |= u
			c.scopes[i][name] = e
		}
		return
	}
}

// checkShadowing reports a local that reuses the name of one in an enclosing
// block. A global or an outer function's local may be shadowed, as upstream allows.
func (c *checker) checkShadowing(v *ast.DeclStmt) {
	for i := len(c.scopes) - 2; i >= max(1, c.fun.scopeBase); i-- {
		if _, exists := c.scopes[i][v.Name]; exists {
			c.errorf(v.Pos, "a local named %q already exists in an enclosing scope", v.Name)
			return
		}
	}
}

// loopEntry is one enclosing loop. scope is the first scope index a pass
// starts over. A for body shares its clause's scope, so clause names the
// bindings in it that the clause made once.
type loopEntry struct {
	scope  int
	clause map[string]bool
}

func (c *checker) enterLoop() {
	c.loops = append(c.loops, loopEntry{scope: len(c.scopes)})
}

// enterForLoop enters a for loop whose clause scope is the innermost one.
func (c *checker) enterForLoop() {
	inner := len(c.scopes) - 1
	clause := make(map[string]bool, len(c.scopes[inner]))
	for name := range c.scopes[inner] {
		clause[name] = true
	}
	c.loops = append(c.loops, loopEntry{scope: inner, clause: clause})
}

func (c *checker) leaveLoop() { c.loops = c.loops[:len(c.loops)-1] }

// declaredOutsideLoop reports whether name binds outside the innermost loop
// body, so every pass of that loop sees the value the last one left.
func (c *checker) declaredOutsideLoop(name string) bool {
	loop := c.loops[len(c.loops)-1]
	for i := len(c.scopes) - 1; i >= 0; i-- {
		if _, ok := c.scopes[i][name]; ok {
			return i < loop.scope || (i == loop.scope && loop.clause[name])
		}
	}
	return true
}
