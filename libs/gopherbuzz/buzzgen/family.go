package buzzgen

import (
	"fmt"
	"go/ast"
	"go/token"
	"slices"
	"strings"
	"sync"
)

// family is one kind of Go the lowering handles as a unit: a construct, a
// type rule or a Go package. Its file holds what the core finds by key and
// the hooks the core calls by name.
type family struct {
	// name is the family's file, test suite and fan-out row.
	name string
	// gaps are the refusals the family still makes.
	gaps []Gap
	// calls lowers a call of a function the core has no source for, keyed
	// by GoName: strconv.Atoi.
	calls map[string]stdRule
	// methods lowers a method call on a type the core has no source for,
	// keyed by the type's GoName: strings.Builder.
	methods map[string]methodRule
	// multi lowers an assignment of several values from one call, keyed by
	// the callee's GoName: strings.Cut.
	multi map[string]multiRule
	// rewrites are the calls one Buzz expression answers. They join Base.
	rewrites CallTable
	// members are the package-level variables one Buzz expression answers,
	// keyed by GoName: os.Args.
	members CallTable
	// types are the named types that cross as a Buzz type. They join Base.
	types TypeTable
	// packages are the Go packages the family owns and does not lower yet.
	packages map[string]packageGap
	// support is the Buzz the family's lowering calls. The support module
	// holds it when a lowered module uses it.
	support string
	// imports are the Buzz modules support names, other than std.
	imports []string
	// needs are the families whose support this one's support calls.
	needs []string
}

// stdRule lowers one call of a function outside the lowered packages.
type stdRule func(f *fn, x *ast.CallExpr) (callText, error)

// methodRule lowers one call of method on recv, whose type is outside the
// lowered packages.
type methodRule func(f *fn, x *ast.CallExpr, recv ast.Expr, method string) (callText, error)

// multiRule lowers lhs := call for a call that returns several values.
type multiRule func(f *fn, lhs []ast.Expr, x *ast.CallExpr, define bool) error

// packageGap says why calls into a Go package are refused.
type packageGap struct {
	// lacks is LackLibrary or LackBuzz.
	lacks Lack
	why   string
}

func library(why string) packageGap { return packageGap{lacks: LackLibrary, why: why} }

func language(why string) packageGap { return packageGap{lacks: LackBuzz, why: why} }

// familyList names every family. A new family adds its file and its line
// here.
func familyList() []family {
	return []family{
		bytesFamily(),
		collectionsFamily(),
		concurrencyFamily(),
		deferFamily(),
		embeddingFamily(),
		enumconvFamily(),
		errorsFamily(),
		filesFamily(),
		fmtFamily(),
		funcvaluesFamily(),
		genericsFamily(),
		hostedFamily(),
		httpFamily(),
		initFamily(),
		integersFamily(),
		interfacesFamily(),
		jsonFamily(),
		labelsFamily(),
		localTypesFamily(),
		loopsFamily(),
		mapkeysFamily(),
		mathFamily(),
		nilFamily(),
		operatorsFamily(),
		pointersFamily(),
		resultsFamily(),
		runesFamily(),
		slicesFamily(),
		strconvFamily(),
		stringsFamily(),
		urlsFamily(),
		utf8Family(),
		uuidFamily(),
		valuesFamily(),
		variadicFamily(),
		viewsFamily(),
	}
}

// registry is filled on first use. A package-level table would be an
// initialization cycle, since a family's rules reach the lookups.
var registry struct {
	once   sync.Once
	byName map[string]*family
}

func families() map[string]*family {
	registry.once.Do(func() { registry.byName = indexFamilies(familyList()) })
	return registry.byName
}

// indexFamilies keys list by name. Two families that claim one key are two
// files in collision, so it panics.
func indexFamilies(list []family) map[string]*family {
	byName := map[string]*family{}
	for i := range list {
		fam := &list[i]
		if fam.name == "" {
			panic("buzzgen: a family needs a name")
		}
		if _, dup := byName[fam.name]; dup {
			panic("buzzgen: family " + fam.name + " is listed twice")
		}
		for _, other := range byName {
			for _, clash := range []string{
				sharedKey(fam.calls, other.calls),
				sharedKey(fam.methods, other.methods),
				sharedKey(fam.multi, other.multi),
				sharedKey(fam.rewrites, other.rewrites),
				sharedKey(fam.members, other.members),
				sharedKey(fam.types, other.types),
				sharedKey(fam.packages, other.packages),
			} {
				if clash != "" {
					panic(fmt.Sprintf("buzzgen: families %s and %s both claim %s", fam.name, other.name, clash))
				}
			}
		}
		byName[fam.name] = fam
	}
	return byName
}

func sharedKey[V any](a, b map[string]V) string {
	for key := range a {
		if _, both := b[key]; both {
			return key
		}
	}
	return ""
}

// familyNames is the order every output that depends on the families is
// written in.
func familyNames() []string {
	names := make([]string, 0, len(families()))
	for name := range families() {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

func lookup[V any](key string, pick func(*family) map[string]V) (V, bool) {
	for _, fam := range families() {
		if v, ok := pick(fam)[key]; ok {
			return v, true
		}
	}
	var none V
	return none, false
}

func callRule(name string) (stdRule, bool) {
	return lookup(name, func(fam *family) map[string]stdRule { return fam.calls })
}

func findMethodRule(typeName string) (methodRule, bool) {
	return lookup(typeName, func(fam *family) map[string]methodRule { return fam.methods })
}

func findMultiRule(name string) (multiRule, bool) {
	return lookup(name, func(fam *family) map[string]multiRule { return fam.multi })
}

func findMember(name string) (Call, bool) {
	return lookup(name, func(fam *family) map[string]Call { return fam.members })
}

func familyTypes() TypeTable {
	out := TypeTable{}
	for _, fam := range families() {
		for name, bt := range fam.types {
			out[name] = bt
		}
	}
	return out
}

func familyCalls() CallTable {
	out := CallTable{}
	for _, fam := range families() {
		for name, call := range fam.rewrites {
			out[name] = call
		}
	}
	return out
}

// foreign refuses a use of a package buzzgen does not lower.
func foreign(pos token.Pos, pkg, name string) error {
	if gap, ok := lookup(pkg, func(fam *family) map[string]packageGap { return fam.packages }); ok {
		named := libraryGap(pkg)
		if gap.lacks == LackBuzz {
			named = languageGap(pkg)
		}
		return refuseAt(pos, named, "%s.%s: %s", pkg, name, gap.why)
	}
	if first, _, _ := strings.Cut(pkg, "/"); strings.Contains(first, ".") {
		return refuseAt(pos, libraryGap(pkg), "%s.%s: %s is not lowered and has no Buzz library", pkg, name, pkg)
	}
	return refuseAt(pos, stdGap(pkg), "%s.%s: buzzgen has no rule for this call yet", pkg, name)
}

// supportSource writes the support module: the Buzz of each family in
// used and of the families those need, in name order.
func supportSource(used map[string]bool) string {
	all := families()
	wanted := map[string]bool{}
	var want func(name string)
	want = func(name string) {
		fam, ok := all[name]
		if !ok || wanted[name] {
			return
		}
		wanted[name] = true
		for _, need := range fam.needs {
			want(need)
		}
	}
	for name := range used {
		want(name)
	}
	imports := map[string]bool{}
	var body strings.Builder
	for _, name := range familyNames() {
		fam := all[name]
		if !wanted[name] || fam.support == "" {
			continue
		}
		for _, path := range fam.imports {
			imports[path] = true
		}
		body.WriteString("\n" + strings.Trim(fam.support, "\n") + "\n")
	}
	var b strings.Builder
	b.WriteString("// Code generated by buzzgen. DO NOT EDIT.\n")
	if strings.Contains(body.String(), "std\\") {
		imports["std"] = true
	}
	if len(imports) != 0 {
		b.WriteByte('\n')
	}
	paths := make([]string, 0, len(imports))
	for path := range imports {
		paths = append(paths, path)
	}
	slices.Sort(paths)
	for _, path := range paths {
		fmt.Fprintf(&b, "import %q;\n", path)
	}
	b.WriteString(body.String())
	return b.String()
}
