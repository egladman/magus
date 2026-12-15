package magus

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/egladman/magus/internal/proc/spawn"
	"github.com/egladman/magus/internal/sandbox"
	"github.com/egladman/magus/libs/spell"
	"github.com/egladman/magus/project"
	"github.com/egladman/magus/types"
)

// withEnvSupplier makes each spell op p runs under ctx start with the variables its spell
// supplies. It runs no command itself; the first op of a supplying spell does.
func withEnvSupplier(ctx context.Context, p *types.Project) context.Context {
	return spawn.WithEnvSupplier(ctx, func(ctx context.Context, spell string) (context.Context, error) {
		env := suppliedEnv(p, spell)
		if len(env) == 0 || types.Tracing(ctx) {
			return ctx, nil
		}
		values := make(map[string]string, len(env))
		for name := range env {
			values[name] = ""
		}
		unset := maps.Clone(values)
		// The step gate asks a person about the op's commands, not about this one.
		ask := spawn.WithStepGate(sandbox.ScopeToSpell(sandbox.WithSuppliedEnv(ctx, unset), spell), nil)
		ask = spawn.WithSuppliedEnv(ask, unset)
		for _, name := range slices.Sorted(maps.Keys(env)) {
			value, err := askSuppliedEnv(ask, p, spell, name, env[name])
			if err != nil {
				return ctx, err
			}
			values[name] = value
		}
		return spawn.WithSuppliedEnv(sandbox.WithSuppliedEnv(ctx, values), values), nil
	})
}

// suppliedEnv is what the named spell supplies. A magusfile can call an op of a spell its
// project does not bind, so the registry answers for those.
func suppliedEnv(p *types.Project, spell string) map[string]spell.Command {
	for _, s := range p.ResolvedSpells {
		if s.Name() == spell {
			return s.SuppliedEnv()
		}
	}
	if s, ok := project.DefaultSpellRegistry().Lookup(spell); ok {
		return s.SuppliedEnv()
	}
	return nil
}

// suppliedAnswers holds each answer for the life of the process.
var suppliedAnswers = struct {
	mu    sync.Mutex
	byKey map[suppliedAnswerKey]*suppliedAnswer
}{byKey: map[suppliedAnswerKey]*suppliedAnswer{}}

// suppliedAnswerKey names one question. inputs is the probe cache key when there is one,
// so a server asks again after a toolchain upgrade.
type suppliedAnswerKey struct{ dir, spell, name, command, inputs string }

// suppliedAnswer is locked while its command runs, so concurrent ops ask once. A failure
// is not kept.
type suppliedAnswer struct {
	mu    sync.Mutex
	value string
}

func keptAnswer(key suppliedAnswerKey) *suppliedAnswer {
	suppliedAnswers.mu.Lock()
	defer suppliedAnswers.mu.Unlock()
	answer, ok := suppliedAnswers.byKey[key]
	if !ok {
		answer = &suppliedAnswer{}
		suppliedAnswers.byKey[key] = answer
	}
	return answer
}

// askSuppliedEnv is the output of cmd, run in p's directory under ctx's sandbox.
func askSuppliedEnv(ctx context.Context, p *types.Project, spell, name string, cmd spell.Command) (string, error) {
	command := strings.Join(append([]string{cmd.Bin}, cmd.Args...), " ")
	inputs, _ := probeCacheKey(ctx, cmd, p.Dir)
	answer := keptAnswer(suppliedAnswerKey{p.Dir, spell, name, command, inputs})
	answer.mu.Lock()
	defer answer.mu.Unlock()
	if answer.value != "" {
		return answer.value, nil
	}
	res, err := spawn.Exec(ctx, cmd.Bin, cmd.Args, spawn.ExecOptions{Dir: p.Dir, Capture: true, Quiet: true})
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	said := strings.TrimSpace(res.Stderr)
	if err != nil {
		return "", types.WrapDiagnostic(types.SuppliedEnvFailed, err, "spell %s sets %s from `%s`, which failed in %s: %s",
			spell, name, command, p.Path, cmp.Or(said, err.Error()))
	}
	value := strings.TrimSpace(res.Stdout)
	if value == "" {
		return "", types.DiagnosticErrorf(types.SuppliedEnvFailed, "spell %s sets %s from `%s`, which printed nothing in %s: %s",
			spell, name, command, p.Path, cmp.Or(said, fmt.Sprintf("exit status %d", res.Code)))
	}
	answer.value = value
	return value, nil
}
