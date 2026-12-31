package main

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/egladman/magus/libs/pine/internal/mirror"
)

// main writes the Buzz copy of package draw. It runs in libs/pine.
func main() {
	if err := run(filepath.Join("draw", "gen", "draw.buzz")); err != nil {
		fmt.Fprintln(os.Stderr, "drawgen:", err)
		os.Exit(1)
	}
}

func run(path string) error {
	text, err := mirror.Render()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, text, 0o644)
}
