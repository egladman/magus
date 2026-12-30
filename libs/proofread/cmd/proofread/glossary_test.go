package main

import (
	"encoding/json"
	"testing"
)

func TestGlossaryCodeComment(t *testing.T) {
	const input = `{"documents":{"design.md":"Architecture Review Council Team (ARCT) approves."},"kind":"code-comment","text":"package p\nfunc f() {\n// Ask ARCT for approval.\n}\n"`

	for _, suffix := range []string{`}`, `,"language":"unknown"}`} {
		if code, _, _ := runVoiceArgs(t, input+suffix, "glossary", "--stdin"); code != exitError {
			t.Errorf("accepted invalid language in %s", suffix)
		}
	}

	code, out, stderr := runVoiceArgs(t, input+`,"language":"go"}`, "glossary", "--stdin")
	var report termReport
	if code != exitOK || json.Unmarshal([]byte(out), &report) != nil || len(report.Matches) != 1 ||
		report.Matches[0].Term != "ARCT" || report.Findings[report.Matches[0].Index].Rule != "comment-caps" {
		t.Fatalf("got %d %s %s", code, out, stderr)
	}
}

func TestGlossaryCommand(t *testing.T) {
	const request = `{"documents":{"guide.md":"basically means a helper."},"kind":"reference","text":"It basically works."}`

	code, out, stderr := runVoiceArgs(t, request, "glossary", "--stdin")
	var report termReport
	if code != exitOK || json.Unmarshal([]byte(out), &report) != nil || len(report.Matches) == 0 ||
		report.Matches[0].Term != "basically" || report.Findings[report.Matches[0].Index].Rule != "filler" || report.SymbolsAvailable {
		t.Fatalf("got %d %s %s", code, out, stderr)
	}

	for _, input := range []string{"{}", request + request, `{"kind":"unknown","text":"test","documents":{"a":"b"}}`} {
		if code, _, _ := runVoiceArgs(t, input, "glossary", "--stdin"); code != exitError {
			t.Errorf("accepted %q", input)
		}
	}
}
