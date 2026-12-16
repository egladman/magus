package dry

import (
	"context"
	"slices"

	buzz "github.com/egladman/magus/libs/gopherbuzz"
	"github.com/egladman/magus/libs/gopherbuzz/vm"
	"github.com/egladman/magus/libs/result"
)

// Graph is the evaluated shape of a magusfile OR a spell buffer: its registered
// projects, discovered targets/ops, and the depends_on edges between them. Output is
// anything the buffer printed (including magus.info logs).
//
// Spell reports whether the buffer was a SPELL (ops discovered by calling
// mgs_listTargets) rather than a magusfile (targets are its exported funs). When
// true, Targets holds one entry per spell op; each op's kind and declared command
// are surfaced via Run, not the graph.
type Graph struct {
	OK       bool      `json:"ok"`
	Spell    bool      `json:"spell"`
	Projects []Project `json:"projects"`
	Targets  []Target  `json:"targets"`
	Edges    []Edge    `json:"edges"`
	Output   string    `json:"output"`
	Diag     *Diag     `json:"diag"`
}

// dryResult is the ordered plan for one target: the dependency closure in run
// order, then the host operations each target's body would perform.
type dryResult struct {
	OK     bool     `json:"ok"`
	Order  []string `json:"order"`
	Trace  []Op     `json:"trace"`
	Output string   `json:"output"`
	Diag   *Diag    `json:"diag"`
}

// targetInfo pairs a discovered target with its callable export value.
type targetInfo struct {
	key  string
	name string
	val  vm.Value
}

// evalAndProbe runs the buffer's top level, then probes it. For a magusfile it
// registers projects, discovers targets from exported functions, and probes each
// target body once under the tracing host to capture depends_on edges and host ops.
// For a SPELL buffer (one exporting mgs_listTargets) it instead resolves the spell's
// ops: the returned []spellOp is non-nil and []targetInfo is empty. Host effects
// are inert, so probing never cascades into running dependencies.
func evalAndProbe(ctx context.Context, src string, charms []string, spells map[string][]string) (tr *Tracer, targets []targetInfo, ops []spellOp, isSpellBuf bool, diag *Diag) {
	tr = newTracer()
	tr.charms = charms
	prelude, err := result.Prelude()
	if err != nil {
		return tr, nil, nil, false, toDiag(err)
	}
	sess := buzz.NewSession(ctx, buzz.WithEmbedded(), buzz.WithPrelude(prelude))
	defer sess.Close()
	if err := installHost(ctx, sess, tr, spells); err != nil {
		return tr, nil, nil, false, toDiag(err)
	}

	if err := sess.Exec(ctx, src); err != nil {
		return tr, nil, nil, false, toDiag(err)
	}

	// A SPELL buffer's targets are its ops, discovered by calling mgs_listTargets,
	// not the exported funs. Route it to the spell probe; the ward check runs there.
	if isSpell(sess) {
		return tr, nil, probeSpell(ctx, sess), true, nil
	}

	targets = discoverTargets(sess)
	// Publish the full target set before probing so a ctx.glob in a body
	// can expand its pattern against it.
	for _, t := range targets {
		tr.targetKeys = append(tr.targetKeys, t.key)
	}
	// The magus.Context every target receives as its first argument; its methods trace
	// onto tr exactly as the global magus.* members do.
	ctxVal := buildContext(tr)
	for _, t := range targets {
		tr.cur = t.key
		// A failing body still yields the ops traced up to the failure; the
		// graph stays useful, so probe errors are intentionally swallowed.
		_, _ = sess.CallValue(ctx, t.val, []vm.Value{ctxVal})
	}
	tr.cur = ""
	return tr, targets, nil, false, nil
}

// discoverTargets reads the session's exported functions as targets, keyed by
// their canonical kebab-case name, sorted for determinism.
func discoverTargets(sess *buzz.Session) []targetInfo {
	exports := sess.Exports()
	names := make([]string, 0, len(exports))
	for name := range exports {
		names = append(names, name)
	}
	slices.Sort(names)

	var out []targetInfo
	seen := map[string]bool{}
	for _, name := range names {
		v := exports[name]
		if !v.IsFun() {
			continue
		}
		key := normalizeTarget(name)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, targetInfo{key: key, name: name, val: v})
	}
	return out
}

// LoadMagusfile evaluates src to its project/target/edge graph, handling both a
// magusfile and a SPELL buffer: a spell's ops become the Targets and Graph.Spell is
// set. Charms are off (empty) for a structural load: the graph is charm-independent.
// A ward on a spell op (e.g. MGS5002) is NOT a load diagnostic: the op still lists
// here, and the ward surfaces via Run.
func LoadMagusfile(ctx context.Context, src string) Graph {
	tr, targets, ops, isSpellBuf, diag := evalAndProbe(ctx, src, nil, builtinCatalog{}.BuiltinOps())
	if diag != nil {
		return Graph{Output: tr.out.String(), Diag: diag}
	}
	if isSpellBuf {
		ts := make([]Target, len(ops))
		for i, o := range ops {
			ts[i] = Target{Key: o.name, Name: o.name}
		}
		return Graph{OK: true, Spell: true, Targets: ts, Output: tr.out.String()}
	}
	ts := make([]Target, len(targets))
	for i, t := range targets {
		ts[i] = Target{Key: t.key, Name: t.name}
	}
	return Graph{
		OK:       true,
		Projects: tr.projects,
		Targets:  ts,
		Edges:    tr.edges,
		Output:   tr.out.String(),
	}
}

// Execs evaluates src as a magusfile and returns the proc\exec calls each target body
// makes when probed once, grouped by target in name order. Only the branches the
// probe takes are seen. A spell buffer yields none; diag is non-nil when src fails
// to evaluate.
func Execs(ctx context.Context, src string) (execs []Op, diag *Diag) {
	tr, targets, _, _, diag := evalAndProbe(ctx, src, nil, builtinCatalog{}.BuiltinOps())
	if diag != nil {
		return nil, diag
	}
	for _, t := range targets {
		for _, op := range tr.opsByTarget[t.key] {
			if op.Kind == "exec" {
				execs = append(execs, op)
			}
		}
	}
	return execs, nil
}

// Diagnostics type-checks src as a magusfile and returns every diagnostic to
// surface in the editor: a single parse error, or otherwise every type error the
// checker found, sorted by position. It reuses LoadMagusfile's browser-safe host
// setup so a magusfile's spell and module imports resolve and don't read as
// spurious "undefined". Resolving those imports executes the imported modules'
// top-level code (so their globals and types reach the checker); a fresh session is
// created per call, so that execution never leaks across keystrokes. This is the
// live-linting counterpart to LoadMagusfile's structural load.
func Diagnostics(ctx context.Context, src string) []Diag {
	prelude, err := result.Prelude()
	if err != nil {
		return []Diag{*toDiag(err)}
	}
	sess := buzz.NewSession(ctx, buzz.WithEmbedded(), buzz.WithPrelude(prelude))
	defer sess.Close()
	if err := installHost(ctx, sess, newTracer(), builtinCatalog{}.BuiltinOps()); err != nil {
		return []Diag{*toDiag(err)}
	}

	ds := sess.Diagnostics(src)
	out := make([]Diag, len(ds))
	for i, d := range ds {
		out[i] = Diag{Msg: d.Msg, Line: d.Line, Col: d.Col}
	}
	slices.SortFunc(out, func(a, b Diag) int {
		if a.Line != b.Line {
			return a.Line - b.Line
		}
		return a.Col - b.Col
	})
	return out
}

// Run evaluates src, then returns the ordered execution plan for targetKey:
// its dependency closure in run order, followed by the concatenated host-op
// trace of each target in that order. charms is the active charm set (from a
// `run t:charm` invocation), so charm-gated branches (has_charm) resolve.
func Run(ctx context.Context, src, targetKey string, charms []string) dryResult {
	tr, targets, ops, isSpellBuf, diag := evalAndProbe(ctx, src, charms, builtinCatalog{}.BuiltinOps())
	if diag != nil {
		return dryResult{Output: tr.out.String(), Diag: diag}
	}
	if isSpellBuf {
		return dryRunSpell(ops, targetKey, tr.out.String(), charms)
	}
	// Normalize the requested name the same way registration does, so any casing or
	// separator resolves: `run goBuild`, `run go_build`, and `run go-build` all hit
	// the go-build target.
	targetKey = normalizeTarget(targetKey)
	known := map[string]bool{}
	for _, t := range targets {
		known[t.key] = true
	}
	if !known[targetKey] {
		return dryResult{Output: tr.out.String(), Diag: &Diag{Msg: "unknown target: " + targetKey}}
	}

	order := tr.topoOrder(targetKey)
	var trace []Op
	for _, t := range order {
		trace = append(trace, tr.opsByTarget[t]...)
	}
	return dryResult{OK: true, Order: order, Trace: trace, Output: tr.out.String()}
}
