package buzzgen

import (
	"fmt"
	"reflect"
	"strconv"
	"strings"
)

// Literal renders a typed declaration using the same field names as ObjectDecl.
// Omitted fields follow the declaration's omitempty tags. An allocated empty
// collection stays explicit, even if the field allows omission.
func Literal(value any, indent int) (string, error) {
	if indent < 0 {
		return "", fmt.Errorf("negative indentation %d", indent)
	}
	return literalValue(reflect.ValueOf(value), indent, make(map[any]bool))
}

func literalValue(v reflect.Value, indent int, visiting map[any]bool) (string, error) {
	switch v.Kind() {
	case reflect.Invalid:
		return "null", nil
	case reflect.Pointer:
		if v.IsNil() {
			return "null", nil
		}
		ptr := v.Interface()
		if visiting[ptr] {
			return "", fmt.Errorf("cycle through %s", v.Type())
		}
		visiting[ptr] = true
		defer delete(visiting, ptr)
		return literalValue(v.Elem(), indent, visiting)
	case reflect.String:
		return quote(v.String()), nil
	case reflect.Bool:
		return strconv.FormatBool(v.Bool()), nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return strconv.FormatInt(v.Int(), 10), nil
	case reflect.Struct:
		t := v.Type()
		if t.Name() == "" {
			return "", fmt.Errorf("unnamed literal type %s", t)
		}
		fields := make([]string, 0, t.NumField())
		for i := range t.NumField() {
			f, field := t.Field(i), v.Field(i)
			if !f.IsExported() || f.Tag.Get("json") == "-" {
				continue
			}
			if field.IsZero() && strings.Contains(f.Tag.Get("json"), ",omitempty") {
				continue
			}
			text, err := literalValue(field, indent+4, visiting)
			if err != nil {
				return "", fmt.Errorf("%s.%s: %w", t.Name(), f.Name, err)
			}
			fields = append(fields, memberName(f)+" = "+text)
		}
		return literalGroup(t.Name()+"{", fields, "}", indent), nil
	case reflect.Slice, reflect.Array:
		if v.Kind() == reflect.Slice && v.IsNil() {
			return "null", nil
		}
		items := make([]string, v.Len())
		for i := range items {
			text, err := literalValue(v.Index(i), indent+4, visiting)
			if err != nil {
				return "", fmt.Errorf("element %d: %w", i, err)
			}
			items[i] = text
		}
		return literalGroup("[", items, "]", indent), nil
	default:
		return "", fmt.Errorf("cannot emit a Buzz literal for %s", v.Type())
	}
}

func literalGroup(open string, parts []string, close string, indent int) string {
	flat := open + strings.Join(parts, ", ") + close
	if len(flat)+indent <= 96 && !strings.Contains(flat, "\n") {
		return flat
	}
	pad := strings.Repeat(" ", indent)
	line := "\n" + pad + "    "
	return open + line + strings.Join(parts, ","+line) + ",\n" + pad + close
}
