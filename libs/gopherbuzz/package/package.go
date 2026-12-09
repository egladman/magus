package pack

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// APIVersion is the api_version a manifest must carry.
const APIVersion = "gopherbuzz.package/v1alpha1"

// ManifestName is the file name buzzpack reads when none is given.
const ManifestName = "buzzpack.yaml"

// App describes one Buzz application to package. Load reads it from a
// manifest; a Go caller may also fill it in and set Dir.
type App struct {
	APIVersion string `yaml:"api_version"`
	// Name is what a person sees: the .app's name and the menu entry.
	Name string `yaml:"name"`
	// Executable is the file name of the binary.
	Executable string `yaml:"executable"`
	// BundleID is the reverse-DNS identifier: the code signature's on darwin,
	// the desktop file's on linux.
	BundleID string `yaml:"bundle_id"`
	// Version is up to three dot-separated numbers.
	Version string `yaml:"version"`
	// Icon is a square PNG, at least 512 pixels a side.
	Icon string `yaml:"icon"`
	// Entry is the import path of the module whose main runs.
	Entry string `yaml:"entry"`
	// Launcher is the directory buzzpack writes the launcher to: the Go main
	// package that runs the program, and what it embeds. A build replaces it
	// whole.
	Launcher string   `yaml:"launcher"`
	Sources  []Tree   `yaml:"sources"`
	Natives  []Native `yaml:"natives"`
	Assets   []Tree   `yaml:"assets"`
	// Tags are the Go build tags the launcher is built with.
	Tags   []string `yaml:"tags"`
	Darwin Darwin   `yaml:"darwin"`
	Linux  Linux    `yaml:"linux"`

	// Dir is the directory every relative path resolves against: the
	// manifest's own.
	Dir string `yaml:"-"`
}

// Tree is a directory packaged whole. For sources, every .buzz file under Dir
// becomes a module whose import path is Prefix joined with the file's path,
// less the extension. For assets, every file is embedded at Prefix joined
// with its path.
type Tree struct {
	Dir    string `yaml:"dir"`
	Prefix string `yaml:"prefix"`
}

// Native names a Go function of type launch.NativeFunc. Package is its import
// path, resolved in the Go module that holds the manifest.
type Native struct {
	Package string `yaml:"package"`
	Func    string `yaml:"func"`
}

// Darwin is what only the .app needs.
type Darwin struct {
	// MinimumSystemVersion is Info.plist's LSMinimumSystemVersion.
	MinimumSystemVersion string `yaml:"minimum_system_version"`
	// SignIdentity is the codesign identity. Empty signs ad hoc.
	SignIdentity string `yaml:"sign_identity"`
	// Info adds keys to Info.plist. A value is a string or a bool.
	Info map[string]any `yaml:"info"`
}

// Linux is what only the desktop entry needs.
type Linux struct {
	Categories []string `yaml:"categories"`
	Comment    string   `yaml:"comment"`
}

// Refusal is one reason an App cannot be packaged. Field names the manifest
// key at fault, or the file.
type Refusal struct {
	Field  string
	Reason string
}

func (r Refusal) Error() string { return fmt.Sprintf("buzzpack: %s: %s", r.Field, r.Reason) }

// Refusals returns every Refusal err carries, in the order they were found.
func Refusals(err error) []Refusal {
	if err == nil {
		return nil
	}
	var joined interface{ Unwrap() []error }
	if errors.As(err, &joined) {
		var all []Refusal
		for _, e := range joined.Unwrap() {
			all = append(all, Refusals(e)...)
		}
		return all
	}
	var one Refusal
	if errors.As(err, &one) {
		return []Refusal{one}
	}
	return nil
}

type refusals []error

func (r *refusals) add(field, format string, args ...any) {
	*r = append(*r, Refusal{Field: field, Reason: fmt.Sprintf(format, args...)})
}

func (r refusals) err() error { return errors.Join(r...) }

// Load reads the manifest at file. It refuses a key it does not know. It does
// not validate: Check and Build do.
func Load(file string) (*App, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, fmt.Errorf("buzzpack: %w", err)
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	var app App
	if err := dec.Decode(&app); err != nil {
		return nil, Refusal{Field: file, Reason: err.Error()}
	}
	abs, err := filepath.Abs(filepath.Dir(file))
	if err != nil {
		return nil, fmt.Errorf("buzzpack: %w", err)
	}
	app.Dir = abs
	return &app, nil
}

var (
	executablePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
	bundleIDPattern   = regexp.MustCompile(`^[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)+$`)
	versionPattern    = regexp.MustCompile(`^[0-9]+(\.[0-9]+){0,2}$`)
	importPathPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*(/[A-Za-z_][A-Za-z0-9_]*)*$`)
	goPackagePattern  = regexp.MustCompile(`^[A-Za-z0-9._~-]+(/[A-Za-z0-9._~-]+)*$`)
	goFuncPattern     = regexp.MustCompile(`^[A-Z][A-Za-z0-9_]*$`)
	tagPattern        = regexp.MustCompile(`^[A-Za-z0-9_.]+$`)
	categoryPattern   = regexp.MustCompile(`^[A-Za-z0-9-]+$`)
)

// reservedInfoKeys are the Info.plist keys buzzpack writes itself.
var reservedInfoKeys = []string{
	"CFBundleDisplayName",
	"CFBundleExecutable",
	"CFBundleIconFile",
	"CFBundleIdentifier",
	"CFBundleInfoDictionaryVersion",
	"CFBundleName",
	"CFBundlePackageType",
	"CFBundleShortVersionString",
	"CFBundleVersion",
	"LSMinimumSystemVersion",
	"NSHighResolutionCapable",
}

// Validate reports every Refusal the description alone earns for a build on
// goos, which is darwin or linux. It reads no file.
func (a *App) Validate(goos string) error {
	var r refusals
	if a.APIVersion != APIVersion {
		r.add("api_version", "is %q; this buzzpack reads %q", a.APIVersion, APIVersion)
	}
	if strings.TrimSpace(a.Name) == "" {
		r.add("name", "is empty")
	} else if strings.ContainsAny(a.Name, "/\\:\n\r") || strings.HasPrefix(a.Name, ".") {
		r.add("name", "%q cannot name a file: drop the separators and the leading dot", a.Name)
	}
	if !executablePattern.MatchString(a.Executable) {
		r.add("executable", "%q is not a file name of letters, digits, dot, dash and underscore", a.Executable)
	}
	if !bundleIDPattern.MatchString(a.BundleID) {
		r.add("bundle_id", "%q is not a reverse-DNS identifier such as io.github.you.app", a.BundleID)
	}
	if !versionPattern.MatchString(a.Version) {
		r.add("version", "%q is not one to three numbers joined by dots", a.Version)
	}
	if a.Icon == "" {
		r.add("icon", "is empty; name a square PNG")
	} else {
		if !local(a.Icon) {
			r.add("icon", "%q leaves the manifest's directory", a.Icon)
		}
		if strings.ToLower(path.Ext(a.Icon)) != ".png" {
			r.add("icon", "%q is not a .png", a.Icon)
		}
	}
	if !importPathPattern.MatchString(a.Entry) {
		r.add("entry", "%q is not an import path such as app or ui/app", a.Entry)
	}
	a.validateLauncher(&r)
	a.validateSources(&r)
	a.validateNatives(&r)
	a.validateAssets(&r)
	for i, tag := range a.Tags {
		if !tagPattern.MatchString(tag) {
			r.add(fmt.Sprintf("tags[%d]", i), "%q is not a Go build tag", tag)
		}
	}
	switch goos {
	case "darwin":
		a.validateDarwin(&r)
	case "linux":
		a.validateLinux(&r)
	default:
		r.add("target", "buzzpack packages for darwin and linux, not %s", goos)
	}
	return r.err()
}

func (a *App) validateLauncher(r *refusals) {
	switch {
	case a.Launcher == "":
		r.add("launcher", "is empty; name the directory buzzpack writes the launcher to, such as gen/launcher")
	case !local(a.Launcher):
		r.add("launcher", "%q leaves the manifest's directory", a.Launcher)
	case path.Clean(a.Launcher) == ".":
		r.add("launcher", "is the manifest's directory, which a build would replace; name one below it")
	}
}

func (a *App) validateSources(r *refusals) {
	if len(a.Sources) == 0 {
		r.add("sources", "is empty; list each directory of .buzz files")
	}
	var seen []string
	for i, tree := range a.Sources {
		field := fmt.Sprintf("sources[%d]", i)
		validateTreeDir(r, field, tree.Dir, &seen)
		if tree.Prefix != "" && !importPathPattern.MatchString(tree.Prefix) {
			r.add(field+".prefix", "%q is not an import path", tree.Prefix)
		}
	}
}

func (a *App) validateAssets(r *refusals) {
	var seen []string
	for i, tree := range a.Assets {
		field := fmt.Sprintf("assets[%d]", i)
		validateTreeDir(r, field, tree.Dir, &seen)
		if tree.Prefix != "" && (!local(tree.Prefix) || path.Clean(tree.Prefix) != tree.Prefix) {
			r.add(field+".prefix", "%q is not a clean relative path", tree.Prefix)
		}
	}
}

func validateTreeDir(r *refusals, field, dir string, seen *[]string) {
	switch {
	case dir == "":
		r.add(field+".dir", "is empty")
	case !local(dir):
		r.add(field+".dir", "%q leaves the manifest's directory", dir)
	case slices.Contains(*seen, path.Clean(dir)):
		r.add(field+".dir", "%q is listed twice", dir)
	default:
		*seen = append(*seen, path.Clean(dir))
	}
}

func (a *App) validateNatives(r *refusals) {
	var seen []Native
	for i, native := range a.Natives {
		field := fmt.Sprintf("natives[%d]", i)
		if !goPackagePattern.MatchString(native.Package) {
			r.add(field+".package", "%q is not a Go import path", native.Package)
		}
		if !goFuncPattern.MatchString(native.Func) {
			r.add(field+".func", "%q is not an exported Go function name", native.Func)
		}
		if slices.Contains(seen, native) {
			r.add(field, "%s.%s is listed twice", native.Package, native.Func)
		}
		seen = append(seen, native)
	}
}

func (a *App) validateDarwin(r *refusals) {
	if !versionPattern.MatchString(a.Darwin.MinimumSystemVersion) {
		r.add("darwin.minimum_system_version", "%q is not a macOS version such as 14.0", a.Darwin.MinimumSystemVersion)
	}
	if strings.ContainsAny(a.Darwin.SignIdentity, "\n\r") {
		r.add("darwin.sign_identity", "holds a line break")
	}
	for _, key := range sortedKeys(a.Darwin.Info) {
		field := "darwin.info." + key
		if slices.Contains(reservedInfoKeys, key) {
			r.add(field, "buzzpack writes this key itself; remove it")
		}
		switch a.Darwin.Info[key].(type) {
		case string, bool:
		default:
			r.add(field, "is neither a string nor a bool")
		}
	}
}

func (a *App) validateLinux(r *refusals) {
	for i, category := range a.Linux.Categories {
		if !categoryPattern.MatchString(category) {
			r.add(fmt.Sprintf("linux.categories[%d]", i), "%q is not a desktop menu category such as Office", category)
		}
	}
	if strings.ContainsAny(a.Linux.Comment, "\n\r") {
		r.add("linux.comment", "holds a line break")
	}
}

// local reports whether the slash-separated p stays under the directory it is
// read against.
func local(p string) bool {
	return filepath.IsLocal(filepath.FromSlash(p)) && !strings.Contains(p, `\`)
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
