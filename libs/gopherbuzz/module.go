package buzz

import (
	"context"
	"fmt"
	"io"
)

// Module describes one importable Buzz module for registration on a session: the
// bare name a program imports, free-form Labels that classify it (provenance,
// WASM-safety, ...), and a Bind hook that wires it onto a session -- installing a
// fresh module, or merging onto one an earlier Module provided under the same name.
//
// It is the single shape gopherbuzz's stdlib and a host embedder (e.g. magus's
// os/vcs/http modules) both use to describe a module, so a session's whole set of
// imports is one ordered, labeled list: Session.Provide applies it, and a caller
// filters by label to derive a subset (the WASM playground, a strict-conformance
// run, a docs index).
//
// This is the *registration* descriptor -- how to install a module -- and is
// distinct from a host's richer *API* descriptor (magus/std.Module carries a
// module's methods and fields for documentation and binding codegen). A given
// module may have both: one says how to install it, the other what it exposes.
type Module struct {
	// Name is the bare string a program imports, e.g. "os" in `import "os"`.
	Name string
	// Labels classify the module for filtering. See the Label* constants for the
	// vocabulary gopherbuzz applies to its own stdlib; a host adds its own
	// (e.g. "host", "wasm").
	Labels []string
	// Bind wires the module onto sess. It may install a fresh module (via
	// Session.SetNativeModule / SetModuleDecls / SetModuleTypes) or read back and
	// extend one an earlier Module already provided under Name (host methods over
	// the stdlib).
	Bind func(sess *Session, env ModuleEnv) error
}

// ModuleEnv carries what a Bind hook may need beyond the session itself: the
// context a host module captures, and where std's `print` writes. A Module ignores
// the fields it does not use.
type ModuleEnv struct {
	Ctx context.Context
	// Out is the one writer print targets for the session's lifetime.
	Out io.Writer
	// OutFunc picks print's writer on each call from the context that call runs
	// under, so one session can route output per caller. Set Out or OutFunc, not
	// both; std's Bind refuses both. A nil writer from OutFunc fails that print.
	OutFunc func(context.Context) io.Writer
	// StdoutFunc and StderrFunc pick, per call, the writer io.stdout.write and
	// io.stderr.write reach. A host running several programs in one process routes each
	// program's streams to its own caller with them. Nil, or a nil writer, is the
	// process's own stream, which is what upstream Buzz writes.
	StdoutFunc func(context.Context) io.Writer
	StderrFunc func(context.Context) io.Writer
}

// Well-known module labels, classifying a module by origin. Labels are free-form
// strings; these are the vocabulary gopherbuzz applies to its own stdlib, and a
// host defines additional labels as needed (e.g. "host", "wasm").
const (
	// LabelUpstream marks a module that tracks upstream Buzz's standard library: a
	// clean-room reimplementation whose names, signatures, and semantics match it.
	LabelUpstream = "upstream"
	// LabelGopherbuzz marks a module that originates in gopherbuzz, with no
	// counterpart in upstream Buzz.
	LabelGopherbuzz = "gopherbuzz"
)

// HasLabel reports whether m carries label.
func (m Module) HasLabel(label string) bool {
	for _, l := range m.Labels {
		if l == label {
			return true
		}
	}
	return false
}

// Provide binds each module onto the session in order. Order is significant: a
// later module may merge onto an earlier one that shares its Name (a host layering
// methods onto the stdlib), so lower-precedence modules come first. Provide stops
// at the first Bind error and returns it.
func (s *Session) Provide(env ModuleEnv, mods ...Module) error {
	for _, m := range mods {
		if m.Bind == nil {
			continue
		}
		if err := m.Bind(s, env); err != nil {
			return fmt.Errorf("buzz: provide module %q: %w", m.Name, err)
		}
	}
	return nil
}
