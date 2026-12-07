package buzzgen

import (
	"fmt"
	"go/types"
	"strings"
)

// TypeMapper names the Buzz type a Go named type crosses as. It is asked
// about a type the core has no source to lower: one a Buzz module already
// declares, such as a host's own object.
type TypeMapper interface {
	MapType(t *types.TypeName) (BuzzType, bool)
}

// CallMapper lowers a call of a Go function or method whose body the core
// does not lower: one a Buzz module already provides.
type CallMapper interface {
	MapCall(fn *types.Func) (Call, bool)
}

// Declarer adds Buzz declarations to the module generated for pkg. The core
// writes them after its own.
type Declarer interface {
	Declare(pkg *types.Package) string
}

// Placer names the file a package's module is written to. The core puts
// the file in a gen folder beside the package; a Placer picks the base name
// only, with no folder and no extension.
type Placer interface {
	FileName(pkg *types.Package) string
}

// Call is the Buzz a mapped Go call lowers to.
type Call struct {
	// Expr is the Buzz expression. $1 is the first argument, $2 the second;
	// in a method call $0 is the receiver.
	Expr string
	// Import is the module Expr names, empty when it names none.
	Import string
}

// GoName is the key the tables name a Go declaration by: strings.ToLower
// for a function, net/url.URL for a type, net/url.URL.String for a method.
func GoName(obj types.Object) string {
	name := obj.Name()
	if fn, ok := obj.(*types.Func); ok {
		if recv := fn.Signature().Recv(); recv != nil {
			name = recvTypeName(recv.Type()) + "." + name
		}
	}
	if obj.Pkg() == nil {
		return name
	}
	return obj.Pkg().Path() + "." + name
}

// TypeTable is a TypeMapper over a fixed set of types, keyed by GoName.
type TypeTable map[string]BuzzType

func (t TypeTable) MapType(obj *types.TypeName) (BuzzType, bool) {
	bt, ok := t[GoName(obj)]
	return bt, ok
}

// CallTable is a CallMapper over a fixed set of functions, keyed by GoName.
type CallTable map[string]Call

func (t CallTable) MapCall(fn *types.Func) (Call, bool) {
	c, ok := t[GoName(fn.Origin())]
	return c, ok
}

// Registry is what a lowering knows beyond the Go source it reads. It holds
// the Buzz that already exists for a Go type or function, and where output
// goes. Within Types and Calls the first mapper to answer wins.
type Registry struct {
	Types     []TypeMapper
	Calls     []CallMapper
	Declarers []Declarer
	// Placer names each module's file. Nil names it for its package.
	Placer Placer
}

// Base is the registry of gopherbuzz itself: the Go standard library calls
// that Buzz's built-in methods answer, and the types every host crosses as
// text.
func Base() Registry {
	return Registry{Types: []TypeMapper{baseTypes}, Calls: []CallMapper{baseCalls}}
}

// Extend returns r with more's entries asked first, so a host's mapping
// overrides the base one. more's Placer replaces r's when it is set.
func (r Registry) Extend(more Registry) Registry {
	out := Registry{
		Types:     append(append([]TypeMapper{}, more.Types...), r.Types...),
		Calls:     append(append([]CallMapper{}, more.Calls...), r.Calls...),
		Declarers: append(append([]Declarer{}, r.Declarers...), more.Declarers...),
		Placer:    r.Placer,
	}
	if more.Placer != nil {
		out.Placer = more.Placer
	}
	return out
}

func (r Registry) mapType(obj *types.TypeName) (BuzzType, bool) {
	for _, m := range r.Types {
		if bt, ok := m.MapType(obj); ok {
			return bt, true
		}
	}
	return BuzzType{}, false
}

func (r Registry) mapCall(fn *types.Func) (Call, bool) {
	for _, m := range r.Calls {
		if c, ok := m.MapCall(fn); ok {
			return c, true
		}
	}
	return Call{}, false
}

// genFolder holds every generated module, beside the package it came from.
const genFolder = "gen"

// fileName is the base name r places pkg's module under.
func (r Registry) fileName(pkg *types.Package) (string, error) {
	if r.Placer == nil {
		return pkg.Name(), nil
	}
	name := r.Placer.FileName(pkg)
	if name == "" || strings.ContainsAny(name, `/\.`) {
		return "", fmt.Errorf("buzzgen: %s: file name %q must be a bare name: output stays in %s beside the package", pkg.Path(), name, genFolder)
	}
	return name, nil
}

// A timestamp and a duration cross as their text, as the data mirror has
// them, so the unit travels with the value. A strings.Builder is the str it
// builds.
var baseTypes = TypeTable{
	"time.Time":       {Name: "str", Zero: `""`},
	"time.Duration":   {Name: "str", Zero: `""`},
	"strings.Builder": {Name: "str", Zero: `""`},
}

// baseCalls are the standard library calls one Buzz built-in method answers.
// A call that needs more than a rewrite is lowered by the core's own rules.
var baseCalls = CallTable{
	"strings.ToLower":    {Expr: "$1.lower()"},
	"strings.ToUpper":    {Expr: "$1.upper()"},
	"strings.TrimSpace":  {Expr: "$1.trim()"},
	"strings.HasPrefix":  {Expr: "$1.startsWith($2)"},
	"strings.HasSuffix":  {Expr: "$1.endsWith($2)"},
	"strings.Repeat":     {Expr: "$1.repeat($2)"},
	"strings.Contains":   {Expr: "($1.indexOf($2) != null)"},
	"strings.Index":      {Expr: "($1.indexOf($2) ?? -1)"},
	"strings.ReplaceAll": {Expr: "$1.replace($2, with: $3)"},
	"strings.Split":      {Expr: "$1.split($2).cloneMutable()"},
	"strings.Join":       {Expr: "$1.join($2)"},
	"strings.EqualFold":  {Expr: "($1.lower() == $2.lower())"},
	"slices.Contains":    {Expr: "($1.indexOf($2) != null)"},
	"slices.Index":       {Expr: "($1.indexOf($2) ?? -1)"},
}
