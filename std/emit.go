//go:build !wasm

package std

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/egladman/magus/spells"
	emit "github.com/egladman/magus/template"
	"github.com/egladman/magus/types"
)

// The template half of the splice module: a template is a value with
// typed interpolations, rendered for the path it is written to.

// SpliceTemplate is splice\template.
func SpliceTemplate(ctx context.Context, path string, values map[string]any) (types.Result[types.Template], error) {
	src, err := FsReadFile(ctx, path)
	if err != nil {
		return types.Fail[types.Template](errorDiagnostic(err)), nil
	}
	bindings := make(map[string]any, len(values))
	for name, value := range values {
		bindings[name] = valueFromBuzz(value)
	}
	t, problems := emit.Load(path, []byte(src), bindings)
	if len(problems) > 0 {
		return types.Fail[types.Template](types.Diagnostic{
			Code:    string(problems[0].Code),
			Message: strings.Join(problems.Lines(path), "\n"),
			URL:     types.CodeURL(problems[0].Code),
			Hint:    "fix each problem in the template or in values, then load again",
		}), nil
	}
	return types.Ok(t), nil
}

// SpliceTemplateText is splice\templateText.
func SpliceTemplateText(_ context.Context, text string) (types.Template, error) {
	return types.Template{Strings: []string{text}}, nil
}

// SpliceTemplateValue is splice\templateValue.
func SpliceTemplateValue(_ context.Context, value any, encoding, expression string) (types.Template, error) {
	h := types.Interpolation{Value: value, Expression: expression, Encoding: encoding}
	switch value.(type) {
	case bool, int, int64, float64:
		h.Conversion = "s"
	}
	return types.Template{Strings: []string{"", ""}, Interpolations: []types.Interpolation{h}}, nil
}

// SpliceTemplateJoin is splice\templateJoin.
func SpliceTemplateJoin(_ context.Context, parts []types.Template, sep string) (types.Template, error) {
	return emit.Join(parts, sep), nil
}

// SpliceRender is splice\render.
func SpliceRender(ctx context.Context, t types.Template, path string) (types.Result[string], error) {
	index, missing := encodingIndex(ctx)
	if missing != nil {
		return types.Fail[string](*missing), nil
	}
	out, problems := emit.Render(fromBuzz(t), path, index)
	if len(problems) > 0 {
		return types.Fail[string](types.Diagnostic{
			Code:    string(problems[0].Code),
			Message: strings.Join(problems.Lines(templateName(t)), "\n"),
			URL:     types.CodeURL(problems[0].Code),
			Hint:    "fix each problem in the template or its values, then render again",
		}), nil
	}
	return types.Ok(out), nil
}

// carried marks t as a change's template: a change reads a template
// with no strings as none, and the empty template is one empty string.
func carried(t types.Template) types.Template {
	if len(t.Strings) == 0 {
		t.Strings = []string{""}
	}
	return t
}

func templated(c types.SpliceChange) bool { return len(c.Template.Strings) > 0 }

// renderTemplates renders each templated creation and replacement to
// literal text for its path, and drops the ones it refuses. A path
// created twice and a missing final newline are refused here.
func renderTemplates(ctx context.Context, changes []types.SpliceChange) ([]types.SpliceChange, []types.Refusal) {
	if !slices.ContainsFunc(changes, templated) {
		return changes, nil
	}
	index, missing := encodingIndex(ctx)
	var refused []types.Refusal
	out := make([]types.SpliceChange, 0, len(changes))
	first := map[string]int{}
	for i, c := range changes {
		creates := c.Kind == types.ChangeCreate
		switch {
		case !templated(c), !creates && c.Kind != types.ChangeReplace:
			// A template on any other kind is the planner's to refuse.
			out = append(out, c)
			continue
		case missing != nil:
			refused = append(refused, types.Refusal{Path: c.Path, Rule: missing.Code, Reason: fmt.Sprintf("%s; %s", missing.Message, missing.Hint)})
			continue
		}
		if creates {
			// Cleaned, so ./gen/a.go and gen/a.go are one path, as the planner reports it.
			abs := filepath.Clean(resolvePath(ctx, c.Path))
			if j, seen := first[abs]; seen {
				refused = append(refused, types.Refusal{Path: c.Path, Rule: string(types.EmitDuplicatePath),
					Reason: fmt.Sprintf("is created twice (changes %d and %d); keep one creation per path", j+1, i+1)})
				continue
			}
			first[abs] = i
		}
		text, issues := renderedText(ctx, c, index)
		if len(issues) > 0 {
			refused = append(refused, issues...)
			continue
		}
		if creates && text != "" && !strings.HasSuffix(text, "\n") {
			refused = append(refused, types.Refusal{Path: c.Path, Rule: string(types.EmitNoFinalNewline),
				Reason: fmt.Sprintf("does not end in a line feed; end %s with a newline", templateName(c.Template))})
			continue
		}
		c.New, c.Template = text, types.Template{}
		out = append(out, c)
	}
	return out, refused
}

func refusedPlan(changes []types.SpliceChange, refused []types.Refusal) types.Plan {
	if changes == nil {
		changes = []types.SpliceChange{}
	}
	return types.Plan{
		Changes: changes,
		Files:   []types.EditedFile{},
		Spans:   []types.EditSpan{},
		Refused: refused,
	}
}

// renderRefusals places each problem in the template file when it came from one,
// and on the output path when the template was built in Buzz.
func renderRefusals(path string, t types.Template, problems emit.Problems) []types.Refusal {
	out := make([]types.Refusal, len(problems))
	for i, p := range problems {
		r := types.Refusal{Path: path, Rule: string(p.Code), Reason: p.Message}
		if t.Source != "" {
			r = types.Refusal{Path: t.Source, Line: p.Line, Column: p.Column, Rule: string(p.Code),
				Reason: fmt.Sprintf("%s (writing %s)", p.Message, path)}
		}
		out[i] = r
	}
	return out
}

func templateName(t types.Template) string {
	if t.Source != "" {
		return t.Source
	}
	return "a template built in Buzz"
}

func errorDiagnostic(err error) types.Diagnostic {
	var coded *types.DiagnosticError
	if errors.As(err, &coded) {
		return types.Diagnostic{Code: string(coded.Code), Message: coded.Msg, URL: coded.URL(), Hint: coded.Hint}
	}
	return types.Diagnostic{Message: err.Error()}
}

// encodingIndex routes each extension to the first language claiming it, as
// spells.EncodingIndex does. It is a copy because the run carries languages, not
// the spells EncodingIndex reads, so the spell's name is not known here.
func encodingIndex(ctx context.Context) (map[string]spells.LanguageEncodings, *types.Diagnostic) {
	langs, ok := LanguagesFromContext(ctx)
	if !ok {
		return nil, &types.Diagnostic{
			Code:    string(types.EmitUnknownEncoding),
			Message: "this run carries no spell languages, so no interpolation's encoding can be resolved",
			URL:     types.CodeURL(types.EmitUnknownEncoding),
			Hint:    "run the script with magus buzz, from a target or through the MCP Buzz tool, which carry the workspace's languages",
		}
	}
	out := map[string]spells.LanguageEncodings{}
	for _, l := range langs {
		var encs []spells.Encoding
		if l.Syntax != nil {
			encs = l.Syntax.Encodings
		}
		for _, ext := range l.Extensions {
			if _, taken := out[ext]; !taken {
				out[ext] = spells.LanguageEncodings{Language: l.Name, Encodings: encs}
			}
		}
	}
	return out, nil
}

// templateKeys are the members a Template object crosses from Buzz with. An interpolation's
// value crosses as plain data, so a nested template arrives as a map of these keys.
var templateKeys = []string{"interpolations", "source", "strings"}

// fromBuzz turns every template-shaped map among t's interpolation values into a
// types.Template, at any depth, so the renderer sees nesting as Go built it.
func fromBuzz(t types.Template) types.Template {
	out := t
	out.Interpolations = slices.Clone(t.Interpolations)
	for i, h := range out.Interpolations {
		out.Interpolations[i].Value = valueFromBuzz(h.Value)
	}
	return out
}

func valueFromBuzz(v any) any {
	switch x := v.(type) {
	case types.Template:
		return fromBuzz(x)
	case map[string]any:
		if t, ok := templateFromMap(x); ok {
			return fromBuzz(t)
		}
	}
	return v
}

// templateFromMap reads m as a Template when its keys are exactly a Template's and
// each member has a Template's shape. Anything else stays a map, which the
// renderer refuses with its kind.
func templateFromMap(m map[string]any) (types.Template, bool) {
	if len(m) != len(templateKeys) {
		return types.Template{}, false
	}
	for _, k := range templateKeys {
		if _, ok := m[k]; !ok {
			return types.Template{}, false
		}
	}
	source, isStr := m["source"].(string)
	strs, isList := m["strings"].([]any)
	interpolations, isInterpolations := m["interpolations"].([]any)
	if !isStr || !isList || !isInterpolations {
		return types.Template{}, false
	}
	t := types.Template{Source: source, Strings: make([]string, len(strs))}
	for i, s := range strs {
		str, ok := s.(string)
		if !ok {
			return types.Template{}, false
		}
		t.Strings[i] = str
	}
	for _, h := range interpolations {
		hm, isMap := h.(map[string]any)
		if !isMap {
			return types.Template{}, false
		}
		expr, _ := hm["expression"].(string)
		conv, _ := hm["conversion"].(string)
		encoding, _ := hm["encoding"].(string)
		t.Interpolations = append(t.Interpolations, types.Interpolation{
			Value: hm["value"], Expression: expr, Conversion: conv, Encoding: encoding,
		})
	}
	return t, true
}
