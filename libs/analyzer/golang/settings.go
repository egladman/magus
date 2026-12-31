package golang

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"

	"golang.org/x/tools/go/analysis"
)

func configure[T any](build func(T) (*analysis.Analyzer, error)) constructor {
	return func(module string, settings map[string]any) (*analysis.Analyzer, error) {
		var opts T
		if _, ok := reflect.TypeFor[T]().FieldByName("Module"); ok {
			if _, supplied := settings["module"]; !supplied {
				optsMap := make(map[string]any, len(settings)+1)
				maps.Copy(optsMap, settings)
				optsMap["module"] = module
				settings = optsMap
			}
		}
		data, err := json.Marshal(settings)
		if err != nil {
			return nil, err
		}
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&opts); err != nil {
			return nil, err
		}
		return build(opts)
	}
}

func configured(module string, passes map[string]map[string]any) ([]*analysis.Analyzer, error) {
	builders := registry()
	var analyzers []*analysis.Analyzer
	for _, name := range slices.Sorted(maps.Keys(passes)) {
		build, ok := builders[name]
		if !ok {
			return nil, fmt.Errorf("unknown Go analyzer %q", name)
		}
		settings := defaults(name)
		maps.Copy(settings, passes[name])
		// These keys belong to the rule's typed project policy reader.
		switch name {
		case "clikitmain", "accessorclone":
			delete(settings, "hint")
		case "namewords":
			delete(settings, "foreign-generators")
		}
		a, err := build(module, settings)
		if err != nil {
			return nil, fmt.Errorf("%s settings: %w", name, err)
		}
		// The filenames analyzer appends a vocabulary digest to its name.
		// Findings need the stable policy key.
		clone := *a
		clone.Name = name
		analyzers = append(analyzers, &clone)
	}
	return analyzers, nil
}

// defaults returns fresh settings so an explicit false or empty list replaces
// the default without changing another project's policy.
func defaults(name string) map[string]any {
	switch name {
	case "testpairing":
		return map[string]any{"report-unix-suffix": true}
	case "hostagnostic":
		return map[string]any{
			"hosts": []string{"claude", "opencode", "codex", "aider", "windsurf"},
			// Cursor also names a terminal position or a pagination token.
			"host-patterns": []string{
				`\(Cursor\)`,
				`(?i)\bcursor (hooks?|ide|editor|rules)\b`,
				`(?i)[!=]=\s*"cursor"`,
			},
		}
	case "filenames":
		return map[string]any{
			"suffixes": []string{"test", "linux", "darwin", "windows", "unix", "other",
				"amd64", "arm64", "js", "wasm", "freebsd", "openbsd", "netbsd"},
		}
	case "namewords":
		return map[string]any{
			"short-forms": []string{"Src", "Dst", "Cfg", "Msg", "Idx", "Tmp", "Ptr", "Req",
				"Resp", "Rsp", "Buf", "Fn", "Opts", "Str", "Strs", "Cmd", "Cwd", "Impl"},
		}
	}
	return map[string]any{}
}
