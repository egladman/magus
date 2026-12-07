package pack

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
)

// writeOutput puts the executable in outDir, with the desktop entry and the
// icon beside it, both named after the bundle id.
func (a *App) writeOutput(_ context.Context, _ tools, c *contents, built, outDir string) (Result, error) {
	res := Result{
		Executable: filepath.Join(outDir, a.Executable),
		Desktop:    filepath.Join(outDir, a.BundleID+".desktop"),
		Icon:       filepath.Join(outDir, a.BundleID+".png"),
	}
	if err := install(built, res.Executable); err != nil {
		return Result{}, err
	}
	if err := os.WriteFile(res.Desktop, a.DesktopEntry(), 0o644); err != nil {
		return Result{}, fmt.Errorf("buzzpack: %w", err)
	}
	icon, err := os.ReadFile(c.icon)
	if err != nil {
		return Result{}, fmt.Errorf("buzzpack: %w", err)
	}
	if err := os.WriteFile(res.Icon, icon, 0o644); err != nil {
		return Result{}, fmt.Errorf("buzzpack: %w", err)
	}
	return res, nil
}
