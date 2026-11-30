package template

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/egladman/magus/spells"
	"github.com/egladman/magus/types"
)

const (
	encodingBlock = "block"
	encodingRaw   = "raw"
)

// kindName names a value's kind the way a Buzz author does.
func kindName(v any) string {
	switch v.(type) {
	case nil:
		return "null"
	case types.Template, *types.Template:
		return "a template"
	case string:
		return "a str"
	case bool:
		return "a bool"
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
		return "an int"
	case float32, float64:
		return "a double"
	case []any, []string:
		return "a list"
	case map[string]any:
		return "a map"
	}
	return fmt.Sprintf("a %T", v)
}

func stringForm(v any) (string, bool) {
	switch n := v.(type) {
	case string:
		return n, true
	case bool:
		return strconv.FormatBool(n), true
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
		return fmt.Sprint(n), true
	case float32:
		return strconv.FormatFloat(float64(n), 'g', -1, 64), true
	case float64:
		return strconv.FormatFloat(n, 'g', -1, 64), true
	}
	return "", false
}

type encoder struct {
	patterns map[string]*regexp.Regexp
}

func newEncoder() *encoder {
	return &encoder{patterns: map[string]*regexp.Regexp{}}
}

func (e *encoder) pattern(src string) (*regexp.Regexp, error) {
	if re, ok := e.patterns[src]; ok {
		return re, nil
	}
	re, err := regexp.Compile(fmt.Sprintf("^(?:%s)$", src))
	if err != nil {
		return nil, err
	}
	e.patterns[src] = re
	return re, nil
}

// encode writes v as a token of the encoding's kind. A non-empty message is the
// refusal, under the code returned beside it.
func (e *encoder) encode(enc spells.Encoding, v string) (string, types.DiagnosticCode, string) {
	if !utf8.ValidString(v) {
		return "", types.EmitRefusedValue, fmt.Sprintf("the value is not valid UTF-8, so :%s refuses it", enc.Name)
	}
	if enc.Pattern != "" {
		re, err := e.pattern(enc.Pattern)
		if err != nil {
			return "", types.EmitUnknownEncoding, fmt.Sprintf("encoding %q declares a pattern that does not compile: %v", enc.Name, err)
		}
		if !re.MatchString(v) {
			return "", types.EmitRefusedValue, fmt.Sprintf("%q does not match what :%s accepts (%s)", v, enc.Name, enc.Pattern)
		}
	}
	for _, r := range enc.Reserved {
		if v == r {
			return "", types.EmitRefusedValue, fmt.Sprintf("%q is reserved, so :%s refuses it", v, enc.Name)
		}
	}
	var b strings.Builder
	b.WriteString(enc.Open)
	for i := 0; i < len(v); {
		if esc, ok := matchEscape(enc.Escapes, v[i:]); ok {
			b.WriteString(esc.To)
			i += len(esc.Text)
			continue
		}
		r, size := utf8.DecodeRuneInString(v[i:])
		if r < 0x20 || r == 0x7f {
			if enc.Control == "" {
				return "", types.EmitRefusedValue, fmt.Sprintf("the value holds control character U+%04X, which :%s cannot write", r, enc.Name)
			}
			b.WriteString(controlText(enc.Control, byte(r)))
		} else {
			b.WriteString(v[i : i+size])
		}
		i += size
	}
	b.WriteString(enc.Close)
	return b.String(), "", ""
}

func matchEscape(escapes []spells.Escape, rest string) (spells.Escape, bool) {
	for _, esc := range escapes {
		if esc.Text != "" && strings.HasPrefix(rest, esc.Text) {
			return esc, true
		}
	}
	return spells.Escape{}, false
}

// controlText fills the one placeholder an Encoding.Control holds with c's digits.
func controlText(control string, c byte) string {
	for _, p := range []struct{ holder, format string }{
		{"{hex2}", "%02x"}, {"{hex4}", "%04x"}, {"{oct3}", "%03o"},
	} {
		if strings.Contains(control, p.holder) {
			return strings.Replace(control, p.holder, fmt.Sprintf(p.format, c), 1)
		}
	}
	return control
}
