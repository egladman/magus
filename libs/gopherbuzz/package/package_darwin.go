package pack

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
)

// iconSides are the point sizes an iconset holds, each at 1x and 2x.
var iconSides = []int{16, 32, 128, 256, 512}

// adHoc is the codesign identity that signs with no certificate.
const adHoc = "-"

// writeOutput lays out <Name>.app in outDir and signs it: Info.plist, the
// executable under MacOS and the icon under Resources.
func (a *App) writeOutput(ctx context.Context, t tools, c *contents, built, outDir string) (Result, error) {
	bundle := filepath.Join(outDir, a.Name+".app")
	if err := os.RemoveAll(bundle); err != nil {
		return Result{}, fmt.Errorf("buzzpack: %w", err)
	}
	inside := filepath.Join(bundle, "Contents")
	res := Result{
		Bundle:     bundle,
		Executable: filepath.Join(inside, "MacOS", a.Executable),
		Icon:       filepath.Join(inside, "Resources", a.Executable+".icns"),
	}
	plist, err := a.InfoPlist()
	if err != nil {
		return Result{}, err
	}
	if err := os.MkdirAll(filepath.Dir(res.Icon), 0o755); err != nil {
		return Result{}, fmt.Errorf("buzzpack: %w", err)
	}
	if err := os.WriteFile(filepath.Join(inside, "Info.plist"), plist, 0o644); err != nil {
		return Result{}, fmt.Errorf("buzzpack: %w", err)
	}
	if err := install(built, res.Executable); err != nil {
		return Result{}, err
	}
	if err := writeIcns(ctx, t, c.icon, res.Icon); err != nil {
		return Result{}, err
	}
	identity := a.Darwin.SignIdentity
	if identity == "" {
		identity = adHoc
	}
	// Signing comes last: it seals every file already in the bundle.
	if err := t.run(ctx, outDir, "codesign", "--force", "--sign", identity, "--identifier", a.BundleID, bundle); err != nil {
		return Result{}, err
	}
	return res, nil
}

// writeIcns scales png into an iconset with sips and packs it with iconutil.
func writeIcns(ctx context.Context, t tools, png, icns string) error {
	tmp, err := os.MkdirTemp("", "buzzpack-icon-")
	if err != nil {
		return fmt.Errorf("buzzpack: %w", err)
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	iconset := filepath.Join(tmp, "app.iconset")
	if err := os.Mkdir(iconset, 0o755); err != nil {
		return fmt.Errorf("buzzpack: %w", err)
	}
	for _, side := range iconSides {
		for scale, suffix := range map[int]string{1: "", 2: "@2x"} {
			px := strconv.Itoa(side * scale)
			name := fmt.Sprintf("icon_%dx%d%s.png", side, side, suffix)
			if err := t.run(ctx, tmp, "sips", "-z", px, px, png, "--out", filepath.Join(iconset, name)); err != nil {
				return err
			}
		}
	}
	return t.run(ctx, tmp, "iconutil", "-c", "icns", iconset, "-o", icns)
}
