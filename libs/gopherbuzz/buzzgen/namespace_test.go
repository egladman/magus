package buzzgen

import (
	"os"
	"path/filepath"
	"testing"

	buzz "github.com/egladman/magus/libs/gopherbuzz"
	buzzstd "github.com/egladman/magus/libs/gopherbuzz/std"
)

func BenchmarkNamespaces(b *testing.B) {
	dir := b.TempDir()
	for path, src := range map[string]string{
		"go.mod":   "module example.com/m\n\ngo 1.24\n",
		"one/a.go": "package one\nfunc Count(n int) int { return len(make([]bool, n)) }",
		"two/b.go": "package two\nfunc Count(n int) int { return len(make([]int, n)) }",
	} {
		file := filepath.Join(dir, path)
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			b.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(src), 0o644); err != nil {
			b.Fatal(err)
		}
	}
	paths := []string{"example.com/m/one", "example.com/m/two"}
	shared := "catalog"
	for label, ns := range map[string]*string{"separate": nil, "shared": &shared} {
		program, err := Load(dir, Config{Namespace: ns}, paths...)
		if err != nil {
			b.Fatal(err)
		}
		modules, err := program.Generate(paths, Base())
		if err != nil {
			b.Fatal(err)
		}
		start := func(b *testing.B) *buzz.Session {
			ctx := b.Context()
			s := buzz.NewSession(ctx, buzz.WithoutFileImports(), buzz.WithoutFFI())
			if err := s.Provide(buzz.ModuleEnv{Ctx: ctx}, buzzstd.Modules...); err != nil {
				b.Fatal(err)
			}
			for _, m := range modules {
				s.SetModuleDecls(m.Path, m.Source)
			}
			if err := s.Exec(ctx, `import "one/gen/one" as left;
import "two/gen/two" as right;
export fun run() > int { return left\Count(2) + right\Count(3); }`); err != nil {
				b.Fatal(err)
			}
			return s
		}
		b.Run(label+"/open", func(b *testing.B) {
			for b.Loop() {
				if err := start(b).Close(); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run(label+"/call", func(b *testing.B) {
			s := start(b)
			defer s.Close()
			run := s.Exports()["run"]
			for b.Loop() {
				v, err := s.CallValue(b.Context(), run, nil)
				if err != nil || v.AsInt() != 5 {
					b.Fatalf("got %v, %v", v, err)
				}
			}
		})
	}
}
