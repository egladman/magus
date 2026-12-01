package std

import (
	"context"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/samber/lo"

	"github.com/egladman/magus/libs/text/plural"
	"github.com/egladman/magus/types"
)

// Strings is the "strings" host module: what Buzz's string builtins lack.
// The re-casers break words where types.Normalize does, so a re-cased name
// resolves as the same target; they keep letters and digits of any script, and words
// splits where they do.
// compare exists because Buzz has no `<` on str. The rest read command
// output: trimming an affix, splitting lines or fields. No filesystem access.
var Strings = Module{
	Name: "strings",
	WASM: true,
	Doc:  "String helpers Buzz's builtins lack: case conversion, comparison, affix trimming, padding, and splitting into lines or fields.",
	Methods: []Method{
		{
			Name:    "camel_case",
			Doc:     "Convert s to camelCase.",
			Args:    []Arg{{Name: "s"}},
			Returns: []Ret{{}},
			Impl:    StringsCamelCase,
		},
		{
			Name:    "snake_case",
			Doc:     "Convert s to snake_case.",
			Args:    []Arg{{Name: "s"}},
			Returns: []Ret{{}},
			Impl:    StringsSnakeCase,
		},
		{
			Name:    "kebab_case",
			Doc:     "Convert s to kebab-case.",
			Args:    []Arg{{Name: "s"}},
			Returns: []Ret{{}},
			Impl:    StringsKebabCase,
		},
		{
			Name:    "pascal_case",
			Doc:     "Convert s to PascalCase.",
			Args:    []Arg{{Name: "s"}},
			Returns: []Ret{{}},
			Impl:    StringsPascalCase,
		},
		{
			Name:    "capitalize",
			Doc:     "Uppercase the first rune of s and lowercase the rest.",
			Args:    []Arg{{Name: "s"}},
			Returns: []Ret{{}},
			Impl:    StringsCapitalize,
		},
		{
			Name:    "words",
			Doc:     "Split s into the words the case converters join, as written: at separators and case changes, a digit staying in the word it follows.",
			Args:    []Arg{{Name: "s"}},
			Returns: []Ret{{}},
			Impl:    StringsWords,
		},
		{
			Name:    "ellipsis",
			Doc:     "Trim s to at most length runes, appending \"...\" when truncated.",
			Args:    []Arg{{Name: "s"}, {Name: "length"}},
			Returns: []Ret{{}},
			Impl:    StringsEllipsis,
		},
		{
			Name:    "upper_first",
			Doc:     "Uppercase the first rune of s, leaving the rest untouched. Unlike capitalize, which lowercases the remainder, this preserves interior casing - the form a label or breadcrumb built from an existing string needs.",
			Args:    []Arg{{Name: "s"}},
			Returns: []Ret{{}},
			Impl:    StringsUpperFirst,
		},
		{
			Name:    "compare",
			Doc:     "Compare a and b lexicographically by byte, returning -1, 0, or 1. Buzz has no < operator on str, so this is what a list.sort comparator over strings is built from.",
			Args:    []Arg{{Name: "a"}, {Name: "b"}},
			Returns: []Ret{{}},
			Impl:    StringsCompare,
		},
		{
			Name:    "contains",
			Doc:     "Report whether s contains substr.",
			Args:    []Arg{{Name: "s"}, {Name: "substr"}},
			Returns: []Ret{{}},
			Impl:    StringsContains,
		},
		{
			Name:    "trim_prefix",
			Doc:     "Remove prefix from the start of s if present, otherwise return s unchanged. Buzz's str.trim only strips whitespace, so there is no built-in way to drop a known affix.",
			Args:    []Arg{{Name: "s"}, {Name: "prefix"}},
			Returns: []Ret{{}},
			Impl:    StringsTrimPrefix,
		},
		{
			Name:    "trim_suffix",
			Doc:     "Remove suffix from the end of s if present, otherwise return s unchanged.",
			Args:    []Arg{{Name: "s"}, {Name: "suffix"}},
			Returns: []Ret{{}},
			Impl:    StringsTrimSuffix,
		},
		{
			Name: "pad_left",
			Doc:  "Left-pad s with pad until it is length runes wide; s is returned unchanged when already that wide or wider. pad defaults to a space. Zero-padding a number so it sorts lexically is the usual reason.",
			Args: []Arg{
				{Name: "s"},
				{Name: "length"},
				{Name: "pad", Optional: true, Default: " "},
			},
			Returns: []Ret{{}},
			Raises:  true,
			Impl:    StringsPadLeft,
		},
		{
			Name: "pad_right",
			Doc:  "Right-pad s with pad until it is length runes wide; s is returned unchanged when already that wide or wider. pad defaults to a space. Aligning a column of output is the usual reason.",
			Args: []Arg{
				{Name: "s"},
				{Name: "length"},
				{Name: "pad", Optional: true, Default: " "},
			},
			Returns: []Ret{{}},
			Raises:  true,
			Impl:    StringsPadRight,
		},
		{
			Name:    "lines",
			Doc:     "Split s into lines on \\n, tolerating \\r\\n endings and dropping the trailing empty element a final newline would produce. Reading a command's stdout line by line is what this is for; fs.read_lines is the same shape over a file.",
			Args:    []Arg{{Name: "s"}},
			Returns: []Ret{{}},
			Impl:    StringsLines,
		},
		{
			Name:    "fields",
			Doc:     "Split s around runs of whitespace, discarding empties. Picking a column out of a tool's version banner is what this is for; str.split(\" \") cannot, because it yields an empty element per extra space.",
			Args:    []Arg{{Name: "s"}},
			Returns: []Ret{{}},
			Impl:    StringsFields,
		},
		{
			Name:    "split_n",
			Doc:     "Split s on sep into at most n pieces, leaving any remaining separators in the final piece; n of -1 means no limit. Parsing a KEY=VALUE line whose value itself contains the separator needs this rather than str.split.",
			Args:    []Arg{{Name: "s"}, {Name: "sep"}, {Name: "n"}},
			Returns: []Ret{{}},
			Impl:    StringsSplitN,
		},
		{
			Name:    "collapse_ws",
			Doc:     "Fold every run of whitespace in s into a single space and trim the ends, so a multi-line value reads as one clean line.",
			Args:    []Arg{{Name: "s"}},
			Returns: []Ret{{}},
			Impl:    StringsCollapseWs,
		},
		{
			Name:    "plural",
			Doc:     "Return one when n is 1, else many; zero is plural. The caller spells both forms, so no rule derives \"es\" or \"ies\".",
			Args:    []Arg{{Name: "n"}, {Name: "one"}, {Name: "many"}},
			Returns: []Ret{{}},
			Impl:    StringsPlural,
		},
		{
			Name:    "plural_count",
			Doc:     "Return n and the matching form of one or many, as \"1 target\" or \"3 targets\".",
			Args:    []Arg{{Name: "n"}, {Name: "one"}, {Name: "many"}},
			Returns: []Ret{{}},
			Impl:    StringsPluralCount,
		},
	},
}

// StringsCamelCase converts s to camelCase, breaking words where types.Normalize does.
func StringsCamelCase(_ context.Context, s string) (string, error) {
	words := nameWords(s)
	for i := 1; i < len(words); i++ {
		words[i] = upperFirst(words[i])
	}
	return strings.Join(words, ""), nil
}

// StringsSnakeCase converts s to snake_case, breaking words where types.Normalize does.
func StringsSnakeCase(_ context.Context, s string) (string, error) {
	return strings.Join(nameWords(s), "_"), nil
}

// StringsKebabCase converts s to kebab-case: types.Normalize, the form every
// target, charm, spell and op name resolves under.
func StringsKebabCase(_ context.Context, s string) (string, error) {
	return types.Normalize(s), nil
}

// StringsPascalCase converts s to PascalCase, breaking words where types.Normalize does.
func StringsPascalCase(_ context.Context, s string) (string, error) {
	words := nameWords(s)
	for i := range words {
		words[i] = upperFirst(words[i])
	}
	return strings.Join(words, ""), nil
}

// nameWords returns the lowercase words types.Normalize joins with '-', so a name
// re-cased in a script still resolves as the same target.
func nameWords(s string) []string {
	words := types.NameWords(s)
	for i, w := range words {
		words[i] = strings.ToLower(w)
	}
	return words
}

func upperFirst(w string) string {
	r, size := utf8.DecodeRuneInString(w)
	if size == 0 {
		return w
	}
	return string(unicode.ToUpper(r)) + w[size:]
}

// StringsCapitalize uppercases the first rune of s and lowercases the rest.
func StringsCapitalize(_ context.Context, s string) (string, error) {
	return lo.Capitalize(s), nil
}

// StringsWords splits s into the words the re-casers join, each as written.
func StringsWords(_ context.Context, s string) ([]string, error) {
	return types.NameWords(s), nil
}

// StringsEllipsis trims s to at most length runes, appending "..." when truncated.
func StringsEllipsis(_ context.Context, s string, length int) (string, error) {
	return lo.Ellipsis(s, length), nil
}

// StringsUpperFirst uppercases the first rune of s, leaving the rest untouched.
func StringsUpperFirst(_ context.Context, s string) (string, error) {
	if s == "" {
		return s, nil
	}
	r := []rune(s)
	r[0] = unicode.ToUpper(r[0])
	return string(r), nil
}

// StringsCompare compares a and b lexicographically by byte, returning -1, 0, or 1.
func StringsCompare(_ context.Context, a, b string) (int, error) {
	return strings.Compare(a, b), nil
}

// StringsContains reports whether s contains substr.
func StringsContains(_ context.Context, s, substr string) (bool, error) {
	return strings.Contains(s, substr), nil
}

// StringsTrimPrefix removes prefix from the start of s if present.
func StringsTrimPrefix(_ context.Context, s, prefix string) (string, error) {
	return strings.TrimPrefix(s, prefix), nil
}

// StringsTrimSuffix removes suffix from the end of s if present.
func StringsTrimSuffix(_ context.Context, s, suffix string) (string, error) {
	return strings.TrimSuffix(s, suffix), nil
}

// StringsPadLeft left-pads s with pad until it is length runes wide.
func StringsPadLeft(_ context.Context, s string, length int, pad string) (string, error) {
	fill, err := padding(s, length, pad)
	return fill + s, err
}

// StringsPadRight right-pads s with pad until it is length runes wide.
func StringsPadRight(_ context.Context, s string, length int, pad string) (string, error) {
	fill, err := padding(s, length, pad)
	return s + fill, err
}

// padding builds the fill that brings s up to length runes, truncated to land
// exactly on the boundary when pad is multi-rune. Width is counted in runes, not
// bytes, so padding a column of non-ASCII labels aligns as it reads. An empty pad
// is the one input with no sensible answer: repeating it can never reach length,
// so it raises rather than looping or silently returning s.
func padding(s string, length int, pad string) (string, error) {
	if pad == "" {
		return "", fmt.Errorf("strings.pad: pad must not be empty")
	}
	missing := length - len([]rune(s))
	if missing <= 0 {
		return "", nil
	}
	padRunes := []rune(pad)
	fill := make([]rune, 0, missing)
	for len(fill) < missing {
		fill = append(fill, padRunes...)
	}
	return string(fill[:missing]), nil
}

// StringsLines splits s into lines on \n, tolerating \r\n and dropping the
// trailing empty element a final newline produces.
func StringsLines(_ context.Context, s string) ([]string, error) {
	if s == "" {
		return []string{}, nil
	}
	s = strings.TrimSuffix(s, "\n")
	out := strings.Split(s, "\n")
	for i, l := range out {
		out[i] = strings.TrimSuffix(l, "\r")
	}
	return out, nil
}

// StringsFields splits s around runs of whitespace, discarding empties.
func StringsFields(_ context.Context, s string) ([]string, error) {
	f := strings.Fields(s)
	if f == nil {
		f = []string{}
	}
	return f, nil
}

// StringsSplitN splits s on sep into at most n pieces.
func StringsSplitN(_ context.Context, s, sep string, n int) ([]string, error) {
	out := strings.SplitN(s, sep, n)
	if out == nil {
		out = []string{}
	}
	return out, nil
}

// StringsCollapseWs folds every run of whitespace into a single space and trims.
func StringsCollapseWs(_ context.Context, s string) (string, error) {
	return strings.Join(strings.Fields(s), " "), nil
}

// StringsPlural returns one when n is 1, else many.
func StringsPlural(_ context.Context, n int, one, many string) (string, error) {
	return plural.Word(n, one, many), nil
}

// StringsPluralCount returns n and the matching form of one or many.
func StringsPluralCount(_ context.Context, n int, one, many string) (string, error) {
	return plural.Count(n, one, many), nil
}
