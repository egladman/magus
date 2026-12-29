package proofread

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func termsOn() Option {
	return WithDecisions(map[Rule]Decision{RuleTerms: DecisionDeny})
}

func TestSuggestFix(t *testing.T) {
	const path = "docs/page.md"
	const text = "# Title\r\n\r\nCafé sub-agent.\r\nSub-agents work.\r\n"

	fix, err := SuggestFix(path, text, KindReference, termsOn())
	if err != nil {
		t.Fatal(err)
	}

	digest := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(text)))
	want := []Edit{
		{path, digest, Position{3, 7}, Position{3, 16}, "sub-agent", "subagent"},
		{path, digest, Position{4, 1}, Position{4, 11}, "Sub-agents", "Subagents"},
	}
	if fix.APIVersion != "magus.splice/v1alpha1" || !slices.Equal(fix.Edits, want) {
		t.Fatalf("got %+v, want %+v", fix, want)
	}
}

func TestSuggestFixRefusesUnsafeChanges(t *testing.T) {
	for _, text := range []string{
		"No changes.", "sub-agent\xff", "sub-agent\x00", "sub-agent sub-agent",
		"`sub-agent` and sub-agent", "Start a sub-agent.\n\nWhen I ran the sub-agent, it stopped.",
		"\x60\x60\x60\nsub-agent\n\x60\x60\x60", "[sub-agent](target)",
	} {
		if fix, err := SuggestFix("a.md", text, KindReference, termsOn()); err == nil || len(fix.Edits) != 0 {
			t.Errorf("%q: got %+v, %v", text, fix, err)
		}
	}

	for _, path := range []string{"", ".", "/a.md", "../a.md", "a/../b", "a\\b", "C:/a.md", "a\x00b"} {
		if _, err := SuggestFix(path, "sub-agent", KindReference, termsOn()); err == nil {
			t.Errorf("accepted %q", path)
		}
	}
}

func TestSuggestFixDeclaredTerms(t *testing.T) {
	for _, tc := range []struct {
		terms map[string]string
		ok    bool
	}{
		{map[string]string{"old": ""}, true},
		{map[string]string{"old": "new", "Old": "other"}, false},
		{map[string]string{"old": "old"}, false},
	} {
		kinds, err := DeclareKinds(map[string]KindDecl{"manual": {Extends: KindReference, Terms: tc.terms}})
		if err != nil {
			t.Fatal(err)
		}

		fix, err := SuggestFix("a.md", "An old page.", "manual", WithKinds(kinds...))
		if (err == nil) != tc.ok {
			t.Fatalf("%v: got %+v, %v", tc.terms, fix, err)
		}

		if tc.ok {
			data, err := json.Marshal(fix)
			if err != nil || !strings.Contains(string(data), `"expected":"old","replacement":""`) {
				t.Fatalf("deletion: %s, %v", data, err)
			}
		}
	}
}
