package spells

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/egladman/magus/libs/codec/json/patch"
	"github.com/egladman/magus/libs/text/identifier"
)

func ApplyPatch(argv []string, ops []PatchOp) ([]string, error) {
	out := slices.Clone(argv)
	for i, op := range ops {
		next, err := applyOp(out, op)
		if err != nil {
			return nil, fmt.Errorf("magus/spell: patch op %d (%s %s): %w", i, op.Op, op.Path, err)
		}
		out = next
	}
	return out, nil
}

func ApplyCharms(argv []string, charms map[string]Charm, activeNames []string) ([]string, error) {
	if len(charms) == 0 || len(activeNames) == 0 {
		return slices.Clone(argv), nil
	}
	on := make(map[string]bool, len(activeNames))
	for _, name := range activeNames {
		on[name] = true
	}
	names := make([]string, 0, len(charms))
	for name := range charms {
		if on[name] {
			names = append(names, name)
		}
	}
	slices.Sort(names)

	var ops []PatchOp
	for _, name := range names {
		ops = append(ops, charms[name].Ops...)
	}
	if len(ops) == 0 {
		return slices.Clone(argv), nil
	}
	return ApplyPatch(argv, ops)
}

// PreviewArgs returns the arguments of a run with no caller arguments.
// Source globs remain placeholders until the runner has a project directory.
func (cmd Command) PreviewArgs(charms []string) ([]string, error) {
	args, err := ApplyCharms(cmd.Args, cmd.Charms, cmd.activeCharms(charms))
	if err != nil {
		return nil, err
	}
	return append(cmd.BareArgs(args), cmd.SourcesPlaceholder()...), nil
}

func (cmd Command) activeCharms(names []string) []string {
	if len(names) == 0 || len(cmd.Charms) == 0 {
		return nil
	}
	set := make(map[string]bool, len(names))
	for _, name := range names {
		set[identifier.Kebab(name)] = true
	}
	var active []string
	for name := range cmd.Charms {
		if set[identifier.Kebab(name)] {
			active = append(active, name)
		}
	}
	return active
}

func (cmd Command) BareArgs(patched []string) []string {
	return JoinFlags(slices.Concat(patched, cmd.DefaultArgs, cmd.TrailingArgs), cmd.Joins, cmd.Groups)
}

func JoinFlags(argv []string, joins map[string]string, groups []string) []string {
	out := slices.Clone(argv)
	for _, flag := range slices.Sorted(maps.Keys(joins)) {
		out = joinFlag(out, flag, joins[flag], slices.Contains(groups, flag))
	}
	return out
}

func joinFlag(argv []string, flag, sep string, group bool) []string {
	var values []string
	first, spelling, inline, count := -1, "", false, 0
	kept := make([]string, 0, len(argv))
	end := passThrough(argv)
	for i := 0; i < end; i++ {
		name, value, eq, ok := flagValue(argv[:end], i, flag)
		if !ok {
			kept = append(kept, argv[i])
			continue
		}
		count++
		if first < 0 {
			first, spelling, inline = len(kept), name, eq
		}
		if !eq {
			i++
		}
		if value != "" && !slices.Contains(values, value) {
			values = append(values, value)
		}
	}
	if count < 2 {
		return argv
	}
	if group && len(values) > 1 {
		for i, v := range values {
			values[i] = fmt.Sprintf("(%s)", v)
		}
	}
	joined := strings.Join(values, sep)
	kept = append(kept, argv[end:]...)
	if inline {
		return slices.Insert(kept, first, fmt.Sprintf("%s=%s", spelling, joined))
	}
	return slices.Insert(kept, first, spelling, joined)
}

func passThrough(argv []string) int {
	for i, a := range argv {
		if a == "--" || a == "-args" || a == "--args" {
			return i
		}
	}
	return len(argv)
}

func flagValue(argv []string, i int, flag string) (name, value string, inline, ok bool) {
	for _, spelling := range flagSpellings(flag) {
		if v, found := strings.CutPrefix(argv[i], spelling+"="); found {
			return spelling, v, true, true
		}
		if argv[i] == spelling && i+1 < len(argv) {
			return spelling, argv[i+1], false, true
		}
	}
	return "", "", false, false
}

func flagSpellings(flag string) []string {
	if len(flag) > 2 && flag[0] == '-' && flag[1] != '-' {
		return []string{flag, "-" + flag}
	}
	return []string{flag}
}

func ExplainCharms(argv []string, charms map[string]Charm, activeNames []string) ([]CharmTraceStep, error) {
	on := make(map[string]bool, len(activeNames))
	for _, name := range activeNames {
		on[name] = true
	}
	names := make([]string, 0, len(charms))
	for name := range charms {
		if on[name] && len(charms[name].Ops) > 0 {
			names = append(names, name)
		}
	}
	slices.Sort(names)

	var steps []CharmTraceStep
	cur := slices.Clone(argv)
	for _, name := range names {
		next, err := ApplyPatch(cur, charms[name].Ops)
		if err != nil {
			return nil, fmt.Errorf("charm %q: %w", name, err)
		}
		cur = next
		steps = append(steps, CharmTraceStep{Charm: name, Command: slices.Clone(cur)})
	}
	return steps, nil
}

func CharmConflicts(argv []string, charms map[string]Charm, activeNames []string) ([]CharmConflict, error) {
	seen := map[string]bool{}
	var active []string
	for _, name := range activeNames {
		if _, ok := charms[name]; ok && !seen[name] {
			seen[name] = true
			active = append(active, name)
		}
	}
	if len(active) < 2 {
		return nil, nil // one charm cannot be overridden by another
	}

	canonical, err := ApplyCharms(argv, charms, active)
	if err != nil {
		return nil, err
	}

	var out []CharmConflict
	for _, name := range active {
		alone, err := ApplyCharms(argv, charms, []string{name})
		if err != nil {
			return nil, err
		}
		if slices.Equal(alone, argv) {
			continue // no-op in isolation; not a conflict
		}
		rest := make([]string, 0, len(active)-1)
		for _, n := range active {
			if n != name {
				rest = append(rest, n)
			}
		}
		without, err := ApplyCharms(argv, charms, rest)
		if err != nil {
			return nil, err
		}
		if slices.Equal(without, canonical) {
			out = append(out, CharmConflict{Name: name, OverriddenBy: overrider(argv, charms, name, active)})
		}
	}
	return out, nil
}

func overrider(argv []string, charms map[string]Charm, name string, active []string) string {
	others := make([]string, 0, len(active)-1)
	for _, n := range active {
		if n != name {
			others = append(others, n)
		}
	}
	slices.Sort(others)
	for _, other := range others {
		pair, err := ApplyCharms(argv, charms, []string{name, other})
		if err != nil {
			continue
		}
		solo, err := ApplyCharms(argv, charms, []string{other})
		if err != nil {
			continue
		}
		if slices.Equal(pair, solo) {
			return other
		}
	}
	return ""
}

func applyOp(argv []string, op PatchOp) ([]string, error) {
	switch op.Op {
	case patch.OpAdd:
		i, err := argvIndex(op.Path, len(argv), true)
		if err != nil {
			return nil, err
		}
		return slices.Insert(argv, i, op.Value), nil
	case patch.OpRemove:
		i, err := argvIndex(op.Path, len(argv), false)
		if err != nil {
			return nil, err
		}
		return slices.Delete(argv, i, i+1), nil
	case patch.OpReplace:
		i, err := argvIndex(op.Path, len(argv), false)
		if err != nil {
			return nil, err
		}
		argv[i] = op.Value
		return argv, nil
	case patch.OpTest:
		i, err := argvIndex(op.Path, len(argv), false)
		if err != nil {
			return nil, err
		}
		if argv[i] != op.Value {
			return nil, fmt.Errorf("test failed: %q != %q", argv[i], op.Value)
		}
		return argv, nil
	case patch.OpMove:
		from, err := argvIndex(op.From, len(argv), false)
		if err != nil {
			return nil, err
		}
		v := argv[from]
		argv = slices.Delete(argv, from, from+1)
		i, err := argvIndex(op.Path, len(argv), true)
		if err != nil {
			return nil, err
		}
		return slices.Insert(argv, i, v), nil
	case patch.OpCopy:
		from, err := argvIndex(op.From, len(argv), false)
		if err != nil {
			return nil, err
		}
		v := argv[from]
		i, err := argvIndex(op.Path, len(argv), true)
		if err != nil {
			return nil, err
		}
		return slices.Insert(argv, i, v), nil
	case patch.OpNone:
	}
	return nil, fmt.Errorf("unknown JSON Patch op %q", op.Op)
}

func argvIndex(path string, length int, allowDash bool) (int, error) {
	if len(path) < 2 || path[0] != '/' {
		return 0, fmt.Errorf("invalid pointer %q", path)
	}
	tok := path[1:]
	if tok == "-" {
		if !allowDash {
			return 0, fmt.Errorf("pointer %q (end-of-array) is only valid for add/move/copy targets", path)
		}
		return length, nil
	}
	if len(tok) > 1 && tok[0] == '0' {
		return 0, fmt.Errorf("invalid array index %q (leading zero)", tok)
	}
	n, err := strconv.Atoi(tok)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("invalid array index %q", tok)
	}
	hi := length
	if !allowDash {
		hi = length - 1
	}
	if n > hi {
		return 0, fmt.Errorf("index %d out of range for argv length %d", n, length)
	}
	return n, nil
}
