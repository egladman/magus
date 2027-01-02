package buzz

import (
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/egladman/magus/libs/gopherbuzz/ast"
	"github.com/egladman/magus/libs/gopherbuzz/types"
)

// foreignWords maps a word other languages spell to what Buzz writes for it.
var foreignWords = map[string]string{
	"const": "write `final`", "let": "write `final`, or `var` for a name that changes",
	"nil": "write `null`", "None": "write `null`", "NULL": "write `null`", "undefined": "write `null`",
	"True": "write `true`", "False": "write `false`", "self": "write `this`",
}

// nearestName is the name in have that name most likely misspells, or "". The same letters
// in another case win. Otherwise it allows one edit, or two for a long name.
func nearestName(name string, have []string) string {
	best, limit := "", min(len(name)/3, 2)
	for _, h := range have {
		if strings.EqualFold(h, name) {
			return h
		}
		if d := editDistance(strings.ToLower(h), strings.ToLower(name)); d <= limit {
			best, limit = h, d-1
		}
	}
	return best
}

// editDistance counts the edits between a and b, in bytes. Two neighbors swapped are one.
func editDistance(a, b string) int {
	rows := make([][]int, len(a)+1)
	for i := range rows {
		rows[i] = make([]int, len(b)+1)
		rows[i][0] = i
	}
	for j := range rows[0] {
		rows[0][j] = j
	}
	for i := 1; i <= len(a); i++ {
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			rows[i][j] = min(rows[i-1][j]+1, rows[i][j-1]+1, rows[i-1][j-1]+cost)
			if i > 1 && j > 1 && a[i-1] == b[j-2] && a[i-2] == b[j-1] {
				rows[i][j] = min(rows[i][j], rows[i-2][j-2]+1)
			}
		}
	}
	return rows[len(a)][len(b)]
}

// membersHint ends a report that owner has no such name: the nearest it has, else all.
func membersHint(name string, have []string) string {
	have = slices.Sorted(slices.Values(have))
	if near := nearestName(name, have); near != "" {
		return fmt.Sprintf("; the nearest is %s", near)
	}
	if len(have) == 0 {
		return ""
	}
	return fmt.Sprintf("; it has %s", strings.Join(have, ", "))
}

// unknownModuleMember reports a name module does not export. The session adds
// which other module has the name, unless only its case is wrong.
func (c *checker) unknownModuleMember(v *ast.MemberExpr, module *types.ObjectType) {
	have := memberNames(module)
	what := fmt.Sprintf("module %s has no member %q", module.Name, v.Name)
	e := typeError{
		Line: v.Pos.Line, Col: v.Pos.Col, Code: UnknownMember,
		Msg: what + membersHint(v.Name, have), bare: what, namespace: module.Name,
	}
	if !strings.EqualFold(nearestName(v.Name, have), v.Name) {
		e.member = v.Name
	}
	c.errors = append(c.errors, e)
}

func memberNames(t *types.ObjectType) []string {
	return slices.AppendSeq(slices.Collect(maps.Keys(t.Fields)), maps.Keys(t.Methods))
}

// undefinedCall reports a call to name, which no scope binds.
func (c *checker) undefinedCall(p ast.Pos, name string, args []ast.Node) {
	if hint := undefinedCallHint(name, args); hint != "" {
		c.errorfc(p, UndefinedName, "undefined: %s%s", name, hint)
		return
	}
	c.undefinedName(p, name)
	if foreignWords[name] == "" {
		c.errors[len(c.errors)-1].member = name
	}
}

// undefinedName reports name, which no scope binds, with the nearest name one does.
func (c *checker) undefinedName(p ast.Pos, name string) {
	bare := fmt.Sprintf("undefined: %s", name)
	hint := ""
	if word := foreignWords[name]; word != "" {
		hint = "; " + word
	} else if near := nearestName(name, c.visibleNames()); near != "" {
		hint = fmt.Sprintf("; the nearest is %s", near)
	}
	c.errors = append(c.errors, typeError{
		Line: p.Line, Col: p.Col, Code: UndefinedName, Msg: bare + hint, bare: bare,
	})
}

func (c *checker) visibleNames() []string {
	seen := map[string]bool{}
	for _, scope := range c.scopes {
		for name := range scope {
			seen[name] = true
		}
	}
	if c.base != nil {
		for name := range c.base.scope {
			seen[name] = true
		}
	}
	return slices.Sorted(maps.Keys(seen))
}

// adviseMember points e at the native modules that have the member it could not find.
func (s *Session) adviseMember(e *typeError) {
	var homes []string
	for home, v := range s.nativeModules {
		if _, ok := v.MapGet(e.member); ok && path.Base(home) != e.namespace {
			homes = append(homes, home)
		}
	}
	slices.Sort(homes)
	switch len(homes) {
	case 0:
	case 1:
		e.Msg = fmt.Sprintf("%s; it is `%s\\%s`", e.bare, path.Base(homes[0]), e.member)
		if _, bound := s.env.Get(path.Base(homes[0])); !bound {
			e.Msg += fmt.Sprintf(" after `import %q;`", homes[0])
		}
	default:
		e.Msg = fmt.Sprintf("%s; these modules have it: %s", e.bare, strings.Join(homes, ", "))
	}
}

// importError is a failure of imp itself, at the import.
func importError(imp *ast.ImportStmt, cause error, what string) typeError {
	return typeError{
		Line: imp.Pos.Line, Col: imp.Pos.Col, Code: UnresolvedImport,
		Msg: fmt.Sprintf("import %q: %s", imp.Path, what), cause: bzz.Wrapf(UnresolvedImport, cause, "%s", what),
	}
}

func missingMember(imp *ast.ImportStmt, name string, have []string) typeError {
	what := fmt.Sprintf("module has no exported member %q", name)
	return importError(imp, errors.New(what), what+membersHint(name, have))
}

// missingModule reports an import that names nothing, and the import it likely meant.
func (s *Session) missingModule(imp *ast.ImportStmt, resolvePath string) typeError {
	missing := &MissingImportError{Path: imp.Path, Places: slices.Collect(s.importPlaces(resolvePath))}
	return importError(imp, missing, "module not found"+s.moduleHint(resolvePath, missing.Places))
}

func (s *Session) moduleHint(importPath string, places []string) string {
	modules := slices.AppendSeq(slices.Collect(maps.Keys(s.nativeModules)), maps.Keys(s.moduleDecls))
	slices.Sort(modules)
	modules = slices.Compact(modules)
	byBase := map[string][]string{}
	for _, m := range modules {
		byBase[path.Base(m)] = append(byBase[path.Base(m)], m)
	}
	near := byBase[path.Base(importPath)]
	if len(near) == 0 {
		if m := nearestName(importPath, modules); m != "" {
			near = []string{m}
		} else {
			near = byBase[nearestName(path.Base(importPath), slices.Sorted(maps.Keys(byBase)))]
		}
	}
	switch {
	case len(near) > 0:
		for i, m := range near {
			near[i] = fmt.Sprintf("`import %q;`", m)
		}
		return "; the nearest is " + strings.Join(near, " or ")
	case strings.Contains(importPath, "/"):
		if len(places) == 0 {
			return ""
		}
		return fmt.Sprintf("; there is no file %s", places[0])
	case len(modules) == 0:
		return ""
	}
	top := modules[:0]
	for _, m := range modules {
		if !strings.Contains(m, "/") {
			top = append(top, m)
		}
	}
	return fmt.Sprintf("; the modules are %s", strings.Join(top, ", "))
}
