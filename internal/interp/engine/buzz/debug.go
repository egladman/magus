package buzz

// This file plugs the Buzz interpreter core's debug seam (core.Session's
// Frames/Locals/Upvalues/CallDepth and step hooks, in core types) into
// the generic engine.DebugReader / engine.Stepper / engine.DriversProvider /
// engine.ReplDriver interfaces the shared REPL and magus.pry() drive against.

import (
	"path/filepath"

	"github.com/egladman/magus/internal/interp/engine"
	core "github.com/egladman/magus/libs/gopherbuzz"
	"github.com/egladman/magus/libs/gopherbuzz/vm"
)

// Wrap adapts a live core.Session to the generic engine.Session (plus the
// optional REPL/debug interfaces). magus.pry() uses it to hand the session that
// is running a magusfile.buzz to the shared Pry REPL.
func Wrap(c *core.Session) engine.Session { return &session{core: c} } //nolint:ireturn // the engine implementation is chosen by the interpreter at runtime

// Drivers implements engine.DriversProvider: Buzz speaks one language.
func (s *session) Drivers() []engine.ReplDriver {
	return []engine.ReplDriver{&buzzReplDriver{core: s.core}}
}

func (s *session) Frames() []engine.Frame {
	cf := s.core.Frames()
	if len(cf) == 0 {
		return nil
	}
	out := make([]engine.Frame, len(cf))
	for i, f := range cf {
		out[i] = toEngineFrame(f)
	}
	return out
}

// toEngineFrame keeps the whole path in Source, which .whereami opens, and
// shortens only the display name. A frame with no file keeps its label in both.
func toEngineFrame(f vm.DebugFrame) engine.Frame {
	short := f.Source
	if f.SourceFile != "" {
		short = filepath.Base(f.SourceFile)
	}
	return engine.Frame{
		Source:      f.Source,
		ShortSrc:    short,
		CurrentLine: f.Line,
		Name:        f.Name,
		What:        "buzz",
	}
}

func (s *session) Locals(level int) map[string]engine.Value {
	return toEngineMap(s.core.Locals(level))
}

func (s *session) Upvalues(level int) map[string]engine.Value {
	return toEngineMap(s.core.Upvalues(level))
}

func (s *session) CallDepth() int { return s.core.CallDepth() }

func (s *session) SetStepHook(mask engine.StepMask, cb func(engine.StepEvent, engine.Frame)) {
	if cb == nil {
		s.core.ClearStepHook()
		return
	}
	s.core.SetStepHook(fromEngineMask(mask), func(ev vm.StepEvent, f vm.DebugFrame) {
		cb(toEngineEvent(ev), toEngineFrame(f))
	})
}

func toEngineMap(m map[string]vm.Value) map[string]engine.Value {
	if len(m) == 0 {
		return map[string]engine.Value{}
	}
	out := make(map[string]engine.Value, len(m))
	for k, v := range m {
		out[k] = toEngine(v)
	}
	return out
}

func fromEngineMask(m engine.StepMask) vm.StepMask {
	var out vm.StepMask
	if m&engine.MaskLine != 0 {
		out |= vm.MaskLine
	}
	if m&engine.MaskCall != 0 {
		out |= vm.MaskCall
	}
	if m&engine.MaskReturn != 0 {
		out |= vm.MaskReturn
	}
	return out
}

func toEngineEvent(ev vm.StepEvent) engine.StepEvent {
	switch ev {
	case vm.StepCall:
		return engine.StepCall
	case vm.StepReturn:
		return engine.StepReturn
	case vm.StepLine:
	}
	return engine.StepLine
}
