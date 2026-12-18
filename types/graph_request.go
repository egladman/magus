package types

import (
	"slices"
	"strings"
)

// GraphRequest says which knowledge graph a caller needs. The zero value is the warm,
// symbol-free graph every default read answers from.
type GraphRequest struct {
	// Refresh rebuilds the graph instead of reusing a cached build.
	Refresh bool
	// Symbols picks which of the lazily loaded @symbols shards the graph includes.
	Symbols SymbolScope
}

// SymbolScope names the @symbols shards a graph request loads. The symbol set can be
// huge, so a request that includes any of it gets a fresh graph rather than the shared
// warm one. Compare scopes with ==.
type SymbolScope struct {
	all bool
	ref string
	// projects holds the sorted project paths joined by newlines, so a scope stays comparable.
	projects string
}

var (
	// NoSymbols loads no symbol shards.
	NoSymbols = SymbolScope{}
	// AllSymbols loads every symbol shard.
	AllSymbols = SymbolScope{all: true}
)

// SymbolsMentioning loads the shards that mention ref when it is an exact symbol ID or a name
// defined in the workspace, and every shard for a fuzzy name. An empty ref is AllSymbols.
// It suits a one-shot lookup.
func SymbolsMentioning(ref string) SymbolScope {
	if ref == "" {
		return AllSymbols
	}
	return SymbolScope{ref: ref}
}

// SymbolsOfProjects loads the shards of the projects at paths, workspace-relative: each one's
// own, and those holding symbols defined in its directories whichever index wrote them.
// Duplicates collapse and order does not matter. No paths is NoSymbols; a caller wanting
// every shard asks for AllSymbols.
func SymbolsOfProjects(paths []string) SymbolScope {
	if len(paths) == 0 {
		return NoSymbols
	}
	return SymbolScope{projects: strings.Join(slices.Compact(slices.Sorted(slices.Values(paths))), "\n")}
}

// Loaded reports whether the scope includes any symbol shards.
func (s SymbolScope) Loaded() bool { return s.all || s.ref != "" || s.projects != "" }

// OwningProject is the project path among projects that owns the workspace path rel. That is
// rel itself when it is a project, else the deepest project holding it, else the root.
func OwningProject(projects []string, rel string) string {
	if slices.Contains(projects, rel) {
		return rel
	}
	if owner := NestedOwner(rel, projects); owner != "" {
		return owner
	}
	return "."
}

// Projects are the sorted project paths a SymbolsOfProjects scope loads, or nil for any other.
func (s SymbolScope) Projects() []string {
	if s.projects == "" {
		return nil
	}
	return strings.Split(s.projects, "\n")
}

// Ref is the symbol the scope targets, or empty for NoSymbols and AllSymbols.
func (s SymbolScope) Ref() string { return s.ref }
