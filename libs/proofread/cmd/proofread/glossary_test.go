package main

import (
	"encoding/json"
	"testing"
)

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
