package buzzgen

import (
	"context"
	"testing"

	buzz "github.com/egladman/magus/libs/gopherbuzz"
	"github.com/stretchr/testify/suite"
)

// agreeSuite is the gate the timings rest on: every side of a workload
// computes the same answer, and the precompiled side compiles nothing.
type agreeSuite struct {
	suite.Suite
	sources map[string]string
}

func TestAgreeSuite(t *testing.T) { suite.Run(t, new(agreeSuite)) }

func (s *agreeSuite) SetupSuite() {
	found, err := sources()
	s.Require().NoError(err)
	s.sources = found
}

func (s *agreeSuite) workload(name string) workload {
	for _, w := range workloads {
		if w.name == name {
			return w
		}
	}
	s.Require().Failf("no workload", "%s is not in the table", name)
	return workload{}
}

// agrees runs every side of the named workload once, the warm side twice.
func (s *agreeSuite) agrees(name string) {
	ctx := context.Background()
	w := s.workload(name)
	s.Equal(w.want, w.natural.prepare()(), "Go, natural")
	if w.bent != nil {
		s.Equal(w.want, w.bent.prepare()(), "Go, bent")
	}
	for _, lowered := range w.variants() {
		if !lowered.lowered(s.sources) {
			continue
		}
		fromSource, err := start(ctx, lowered, s.sources, nil, nil)
		s.Require().NoError(err)
		got, err := fromSource.call(ctx)
		s.Require().NoError(err)
		s.Equal(w.want, got, "Buzz, compiled from source: %s", lowered.module)
		s.Require().NoError(fromSource.close())
	}

	v, chunks, err := w.precompiled(ctx, s.sources, s.T().TempDir())
	s.Require().NoError(err)
	var missed []string
	store, err := buzz.OpenPrecompiledStore(chunks, func(key string, _ error) { missed = append(missed, key) })
	s.Require().NoError(err)
	compiled := &compiles{}
	warm, err := start(ctx, v, s.sources, store, compiled)
	s.Require().NoError(err)
	defer func() { s.NoError(warm.close()) }()
	for range 2 {
		got, err := warm.call(ctx)
		s.Require().NoError(err)
		s.Equal(w.want, got, "Buzz, precompiled")
	}
	s.Zero(compiled.phases, "a session over precompiled chunks compiled a source")
	s.Empty(missed, "a precompiled chunk was missing")
}

func (s *agreeSuite) TestLedgerAgrees()     { s.agrees("Ledger") }
func (s *agreeSuite) TestGapBufferAgrees()  { s.agrees("GapBuffer") }
func (s *agreeSuite) TestPieceTableAgrees() { s.agrees("PieceTable") }
func (s *agreeSuite) TestLinesAgrees()      { s.agrees("Lines") }
func (s *agreeSuite) TestFuzzyAgrees()      { s.agrees("Fuzzy") }
func (s *agreeSuite) TestReplaceAgrees()    { s.agrees("Replace") }
func (s *agreeSuite) TestSearchAgrees()     { s.agrees("Search") }
func (s *agreeSuite) TestTokenizerAgrees()  { s.agrees("Tokenizer") }

// TestTheTwoBuffersHoldTheSameText checks the buffers against each other:
// both apply one edit script to one text.
func (s *agreeSuite) TestTheTwoBuffersHoldTheSameText() {
	s.Equal(s.workload("GapBuffer").want, s.workload("PieceTable").want)
}

// BenchmarkBuzzgen times each workload as Workload/Protocol/Side.
//
// Warm calls run over an input prepared once, Buzz in one session loaded from
// precompiled chunks. Fresh prepares and runs once per iteration, Buzz in a new
// session. Source is Fresh compiled from source. Load and LoadSource import
// the module and run nothing. GoNatural is the Go that buzzgen refuses.
func BenchmarkBuzzgen(b *testing.B) {
	ctx := context.Background()
	found, err := sources()
	if err != nil {
		b.Fatal(err)
	}
	for _, w := range workloads {
		b.Run(w.name, func(b *testing.B) {
			v, chunks, err := w.precompiled(ctx, found, b.TempDir())
			if err != nil {
				b.Fatal(err)
			}
			store, err := buzz.OpenPrecompiledStore(chunks, func(key string, err error) {
				b.Fatalf("%s: precompiled chunk %s unused: %v", w.name, key, err)
			})
			if err != nil {
				b.Fatal(err)
			}
			b.Run("Warm", func(b *testing.B) {
				b.Run("Go", func(b *testing.B) { warmGo(b, w, v) })
				if v.module != w.natural.module {
					b.Run("GoNatural", func(b *testing.B) { warmGo(b, w, w.natural) })
				}
				b.Run("Buzz", func(b *testing.B) {
					inst, err := start(ctx, v, found, store, nil)
					if err != nil {
						b.Fatal(err)
					}
					defer func() { _ = inst.close() }()
					b.ReportAllocs()
					b.ResetTimer()
					for b.Loop() {
						checked(b, w, inst)
					}
				})
			})
			b.Run("Fresh", func(b *testing.B) {
				b.Run("Go", func(b *testing.B) {
					b.ReportAllocs()
					for b.Loop() {
						if got := v.prepare()(); got != w.want {
							b.Fatalf("%s: got %d, want %d", w.name, got, w.want)
						}
					}
				})
				b.Run("Buzz", func(b *testing.B) { freshBuzz(b, w, v, found, store) })
			})
			b.Run("Source", func(b *testing.B) {
				b.Run("Buzz", func(b *testing.B) { freshBuzz(b, w, v, found, nil) })
			})
			b.Run("Load", func(b *testing.B) {
				b.Run("Buzz", func(b *testing.B) { loadBuzz(b, v, found, store) })
			})
			b.Run("LoadSource", func(b *testing.B) {
				b.Run("Buzz", func(b *testing.B) { loadBuzz(b, v, found, nil) })
			})
		})
	}
}

func warmGo(b *testing.B, w workload, v variant) {
	run := v.prepare()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if got := run(); got != w.want {
			b.Fatalf("%s: got %d, want %d", w.name, got, w.want)
		}
	}
}

// freshBuzz loads a new session per iteration. A nil store compiles.
func freshBuzz(b *testing.B, w workload, v variant, sources map[string]string, store buzz.BytecodeStore) {
	ctx := context.Background()
	b.ReportAllocs()
	for b.Loop() {
		inst, err := start(ctx, v, sources, store, nil)
		if err != nil {
			b.Fatal(err)
		}
		checked(b, w, inst)
		if err := inst.close(); err != nil {
			b.Fatal(err)
		}
	}
}

// loadBuzz imports the module in a new session per iteration and runs
// nothing of it. A nil store compiles.
func loadBuzz(b *testing.B, v variant, sources map[string]string, store buzz.BytecodeStore) {
	ctx := context.Background()
	b.ReportAllocs()
	for b.Loop() {
		sess, err := load(ctx, v.loadEntry(), sources, store, nil)
		if err != nil {
			b.Fatal(err)
		}
		if err := sess.Close(); err != nil {
			b.Fatal(err)
		}
	}
}

func checked(b *testing.B, w workload, inst *instance) {
	got, err := inst.call(context.Background())
	if err != nil {
		b.Fatal(err)
	}
	if got != w.want {
		b.Fatalf("%s: got %d, want %d", w.name, got, w.want)
	}
}
