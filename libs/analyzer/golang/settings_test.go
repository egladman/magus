package golang

import (
	"strings"
	"testing"
)

func TestSettings(t *testing.T) {
	for _, tc := range []struct {
		name string
		key  string
		want string
	}{
		{"testpair", "allow", "unknown field"},
		{"testpairing", "report-unix-suffix", "bool"},
		{"stringjoin", "min-operand", "unknown field"},
		{"missing", "hint", "unknown Go analyzer"},
	} {
		_, err := configured("example.com/p", map[string]map[string]any{tc.name: {tc.key: 3}})
		if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), tc.name) {
			t.Errorf("%s: got %v, want %s", tc.name, err, tc.want)
		}
	}
}

func TestDefaults(t *testing.T) {
	for name, key := range map[string]string{
		"testpairing":  "report-unix-suffix",
		"hostagnostic": "hosts",
		"filenames":    "suffixes",
		"namewords":    "short-forms",
	} {
		settings := defaults(name)
		delete(settings, key)
		if defaults(name)[key] == nil {
			t.Errorf("%s: missing or shared default for %s", name, key)
		}
	}
	_, err := configured("example.com/p", map[string]map[string]any{
		"hostagnostic": {"hosts": []string{}, "host-patterns": []string{}},
	})
	if err == nil || !strings.Contains(err.Error(), "both empty") {
		t.Errorf("empty lists should replace both host defaults, got %v", err)
	}
}
