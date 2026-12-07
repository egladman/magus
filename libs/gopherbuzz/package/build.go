package pack

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// Options says where a build writes and what its tools inherit.
type Options struct {
	// OutDir receives the packaged application. Build creates it.
	OutDir string
	// Env is appended to the process environment for go and the signing tools.
	Env []string
	// Log receives each tool's command line. Nil discards them.
	Log io.Writer
}

// Result names what a build wrote.
type Result struct {
	// Executable is the file to run. On darwin it lies inside Bundle.
	Executable string
	// Bundle is the signed .app, on darwin only.
	Bundle string
	// Desktop is the desktop entry, on linux only.
	Desktop string
	// Icon is the .icns inside Bundle, or the PNG beside Desktop.
	Icon string
}

// Build packages app for the platform it runs on. It checks app and writes
// the launcher to app.Launcher. With the go on PATH, inside the
// application's Go module, it precompiles the sources and builds the launcher.
// Then it lays out the platform's files in opts.OutDir. A refusal is a
// Refusal; a failed tool carries its output.
func Build(ctx context.Context, app *App, opts Options) (Result, error) {
	c, err := app.check(runtime.GOOS)
	if err != nil {
		return Result{}, err
	}
	if opts.OutDir == "" {
		return Result{}, Refusal{Field: "out", Reason: "is empty; name the directory to write the application to"}
	}
	outDir, err := filepath.Abs(opts.OutDir)
	if err != nil {
		return Result{}, fmt.Errorf("buzzpack: %w", err)
	}
	if within(c.stage, outDir) {
		return Result{}, Refusal{Field: "out", Reason: "lies inside the launcher's directory, which a build replaces"}
	}
	if err := app.writeStage(c); err != nil {
		return Result{}, err
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return Result{}, fmt.Errorf("buzzpack: %w", err)
	}
	t := tools{env: append(os.Environ(), opts.Env...), log: opts.Log}
	built := filepath.Join(outDir, "."+app.Executable+".buzzpack")
	defer func() { _ = os.Remove(built) }()
	if err := app.precompile(ctx, t, c); err != nil {
		return Result{}, err
	}
	if err := app.buildLauncher(ctx, t, c, built); err != nil {
		return Result{}, err
	}
	return app.writeOutput(ctx, t, c, built, outDir)
}

// precompile runs the staged precompile program, which writes the chunks the
// launcher embeds. A source that does not type-check fails the build here.
func (a *App) precompile(ctx context.Context, t tools, c *contents) error {
	rel, err := filepath.Rel(c.moduleRoot, filepath.Join(c.stage, filepath.Dir(filepath.FromSlash(precompileMain))))
	if err != nil {
		return fmt.Errorf("buzzpack: %w", err)
	}
	args := []string{"run"}
	if len(a.Tags) > 0 {
		args = append(args, "-tags", strings.Join(a.Tags, ","))
	}
	args = append(args, "./"+filepath.ToSlash(rel), filepath.Join(c.stage, embedRoot))
	return t.run(ctx, c.moduleRoot, "go", args...)
}

// buildLauncher compiles the staged main package to built.
func (a *App) buildLauncher(ctx context.Context, t tools, c *contents, built string) error {
	rel, err := filepath.Rel(c.moduleRoot, c.stage)
	if err != nil {
		return fmt.Errorf("buzzpack: %w", err)
	}
	args := []string{"build", "-trimpath"}
	if len(a.Tags) > 0 {
		args = append(args, "-tags", strings.Join(a.Tags, ","))
	}
	args = append(args, "-o", built, "./"+filepath.ToSlash(rel))
	return t.run(ctx, c.moduleRoot, "go", args...)
}

// tools runs the programs a build shells out to.
type tools struct {
	env []string
	log io.Writer
}

// run executes name in dir. A missing program is a Refusal; a failing one
// returns its combined output.
func (t tools) run(ctx context.Context, dir, name string, args ...string) error {
	bin, err := exec.LookPath(name)
	if err != nil {
		return Refusal{Field: name, Reason: "is not on PATH; a build on this platform needs it"}
	}
	if t.log != nil {
		fmt.Fprintf(t.log, "%s %s\n", name, strings.Join(args, " "))
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = dir
	cmd.Env = t.env
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("buzzpack: %s %s: %w\n%s", name, strings.Join(args, " "), err, bytes.TrimSpace(out.Bytes()))
	}
	return nil
}

// install moves the built executable to dest, replacing what is there.
func install(built, dest string) error {
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return fmt.Errorf("buzzpack: %w", err)
	}
	if err := os.Rename(built, dest); err != nil {
		return fmt.Errorf("buzzpack: %w", err)
	}
	if err := os.Chmod(dest, 0o755); err != nil {
		return fmt.Errorf("buzzpack: %w", err)
	}
	return nil
}
