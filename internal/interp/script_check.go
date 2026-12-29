package interp

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/egladman/magus/internal/log/attr"
	"github.com/egladman/magus/libs/clikit/exit"
	buzz "github.com/egladman/magus/libs/gopherbuzz"
	"github.com/egladman/magus/std"
)

// Check parses and type-checks each named file WITHOUT running it, printing
// every diagnostic and failing on any of them, warnings included.
//
// Running a file is not a check of it. That is the gap this fills: a hook script
// whose whole job is a side effect (read the event on stdin, judge it, exec magus)
// cannot be validated by execution, so until this existed the only way to learn
// whether the shipped glue still compiled was a Go test that ran it. Buzz is also
// the one language where magus cannot defer to a spell-named tool, because magus is
// the toolchain; every other language pack names a checker that already exists.
//
// It takes several paths because the question is almost always asked about a set:
// the files just edited, or every glue script at once.
func (r *ScriptRunner) Check(ctx context.Context, files []string, embedded bool) error {
	return CheckScripts(ctx, files, embedded, r.CheckFile)
}

// CheckScripts reports diagnostics for every input resolved by check.
func CheckScripts(ctx context.Context, files []string, embedded bool, check func(context.Context, string, bool) ([]buzz.Diagnostic, error)) error {
	// Sessions are NOT shared across files. Session.Diagnostics mutates session state
	// (loadedPaths, env, importedTypes) and is documented as needing a fresh one, so a
	// reused session would report the second file against the first file's scope and
	// skip its imports as already-loaded.
	failed := 0
	for _, path := range files {
		diags, err := check(ctx, path, embedded)
		if err != nil {
			return err
		}
		for _, d := range diags {
			level := slog.LevelWarn
			if d.Severity != buzz.SeverityWarning {
				level = slog.LevelError
			}
			failed++
			slog.LogAttrs(ctx, level, d.String(), attr.Notice(""))
			if handle, ok := unresolvedSpellHandle(d); ok {
				if err := CheckSpellImports([]string{handle}); err != nil {
					slog.InfoContext(ctx, "unresolved spell import", attr.Hint(), attr.Error(err))
				}
			}
		}
	}
	if failed > 0 {
		// Reported: every diagnostic is already on stderr with its own position, so a
		// trailing "N errors" wrapper would be the only line without one.
		return exit.Reported(exit.Failure)
	}
	return nil
}

// CheckFile checks one path, returning its diagnostics with File set so each
// one renders as <file>:L:C, the position shape an editor can jump to. A diagnostic
// inside an imported file names that file, relative to the working directory when
// it sits beneath it.
func (r *ScriptRunner) CheckFile(ctx context.Context, path string, embedded bool) ([]buzz.Diagnostic, error) {
	resolved := resolveScriptFile(path)
	data, err := os.ReadFile(resolved)
	if err != nil {
		return nil, err
	}
	return r.CheckSource(ctx, resolved, data, embedded)
}

// CheckSource checks host-owned code with the same diagnostics as a file.
func (r *ScriptRunner) CheckSource(ctx context.Context, resolved string, data []byte, embedded bool) ([]buzz.Diagnostic, error) {
	code := string(data)
	sibling, err := testSibling(resolved, code)
	if err != nil {
		return nil, err
	}
	hostCode := code
	if sibling.path != "" {
		hostCode += "\n" + sibling.code
	}
	prelude, err := std.PreludeOption()
	if err != nil {
		return nil, err
	}
	opts := []buzz.Option{prelude}
	// A file importing a spell module is only ever loaded by the workspace loader,
	// which reads it embedded, so --check judges it by those rules and not upstream's.
	if embedded || ImportsSpell(code) || (sibling.path != "" && ImportsSpell(sibling.code)) {
		opts = append(opts, buzz.WithEmbedded())
	}
	sess := buzz.NewSession(ctx, opts...)
	std.DeclareResult(sess)
	defer func() { _ = sess.Close() }() // the diagnostics are already decided; a close error has no reader
	if dir := scriptImportDir(resolved); dir != "" {
		sess.SetIncludeDirs(append(scriptIncludeDirs(dir), sess.IncludeDirs()...))
	}
	// Script output goes to STDERR on this path, unlike a run. A check prints no
	// program output of its own, so anything reaching stdout here came from an
	// imported module's top level, which Diagnostics executes; that is incidental to
	// the answer and must not be mixed into stdout with it.
	addProfileObserver(ctx, sess)
	lateErr, err := r.installHost(ctx, sess, hostCode, os.Stderr)
	if err != nil {
		return nil, err
	}
	// The bindings a magusfile load gives `magus/spell/*`, so a magusfile or a
	// target definition checks as a standalone file. No workspace is open, so no
	// magus.yaml override applies: every import binds the spell this build ships.
	r.Host.RegisterSpellImports(sess)

	var diags []buzz.Diagnostic
	if sibling.path != "" {
		sibling.prepare(sess)
		diags = sess.Diagnostics(sibling.code)
		for i := range diags {
			if diags[i].File == "" {
				diags[i].File = sibling.path
			}
		}
		sibling.activate(sess)
	}
	if !slices.ContainsFunc(diags, func(d buzz.Diagnostic) bool { return d.Severity != buzz.SeverityWarning }) {
		diags = append(diags, sess.Diagnostics(code)...)
	}
	if err := lateErr(); err != nil {
		return nil, err
	}
	wd, _ := os.Getwd()
	for i := range diags {
		switch f := diags[i].File; {
		case f == "":
			diags[i].File = resolved
		case !filepath.IsAbs(f):
			diags[i].File = filepath.Clean(f)
		default:
			if rel, err := filepath.Rel(wd, f); err == nil && !strings.HasPrefix(rel, "..") {
				diags[i].File = rel
			}
		}
	}
	return diags, nil
}

// unresolvedSpellHandle returns the <handle> of an unresolved
// `import "magus/spell/<handle>"` d reports. Every spell this build ships is bound
// during a check, so such a diagnostic is a genuine miss, and the caller names the
// spells that do resolve.
//
// The code is matched in EITHER position, because an unresolved import arrives by two
// routes that disagree about where it lands. A checker error carries it in Code; an
// import that fails during resolution surfaces as a parse error, and that path
// (Session.Diagnostics) renders the whole thing into Msg and leaves Code empty.
func unresolvedSpellHandle(d buzz.Diagnostic) (string, bool) {
	if string(d.Code) != unresolvedImportCode && !strings.Contains(d.Msg, unresolvedImportCode) {
		return "", false
	}
	_, rest, ok := strings.Cut(d.Msg, `"`+spellModulePrefix)
	if !ok {
		return "", false
	}
	handle, _, ok := strings.Cut(rest, `"`)
	return handle, ok && handle != ""
}

const (
	// unresolvedImportCode is gopherbuzz's unresolved-import code, spelled here rather
	// than imported: the code is the stable published identifier.
	unresolvedImportCode = "BZZ2001"
	spellModulePrefix    = "magus/spell/"
)
