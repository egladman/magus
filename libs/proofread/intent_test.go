package proofread

import "testing"

func TestVoiceIntentIndependent(t *testing.T) {
	m := testVoiceModel(t)
	p := VoicePair{"en", "chat", "Check 2 boxes before noon unless it rains.", ""}
	for _, alt := range []string{
		"Please check 20 boxes before noon unless it rains.",
		"Please check 2 boxes after noon unless it rains.",
		"Please check 2 boxes before noon.",
		"Please do not check 2 boxes before noon unless it rains.",
		"Please check 2 boxes (before noon unless it rains).",
		"Please note 2 boxes before noon unless it rains.",
		"Please check 2 boxes before noon if it rains.",
	} {
		p.B = alt
		out, err := m.Compare(p, "more")
		if err != nil || out.ProbabilityA == nil || *out.ProbabilityA >= 0.3 || out.SuggestB || out.IntentRisk == "" {
			t.Errorf("%q: %+v %v", alt, out, err)
		}
	}

	for _, pair := range [][2]string{
		{"If it fails, stop.", "Run it (stop if it fails)."},
		{"Stop if it fails.", "It fails."},
		{"You forgot the key.", "I can't find the key."},
		{"Can you send €42?", "Could you send €24?"},
		{"Check Foo.", "Please check foo."},
		{"Check page 3.", "Could you check page 3 or 4?"},
	} {
		p.A, p.B = pair[0], pair[1]
		if CheckVoiceIntent(p) == "" {
			t.Errorf("missed change %+v", p)
		}
	}

	p.A, p.B = "Check 2 boxes.", "Could you please check 2 boxes?"
	if risk := CheckVoiceIntent(p); risk != "" {
		t.Errorf("request preserved: %s", risk)
	}
}

func TestVoiceQuotedAndUnicode(t *testing.T) {
	model := testVoiceModel(t)
	for _, quote := range []string{"“Please”", "\"Please\"", "'Please'", "\x60Please\x60", "> Please\n"} {
		s := "Été. " + quote + " A"
		if quote[0] == '>' {
			s = quote + "Été."
		}
		p := VoicePair{"en", "chat", s, "Été. Please look."}
		out, err := model.Compare(p, "score")
		if err != nil || len(out.Cues) != 1 {
			t.Fatalf("%q: %+v %v", quote, out, err)
		}

		c := out.Cues[0]
		if c.Side != "B" || p.B[c.Start:c.End] != "Please" {
			t.Fatalf("bad witness %+v", c)
		}
	}
}

func TestDraftRequest(t *testing.T) {
	if got := DraftRequest("", "", ""); got != "Could you [action]?" {
		t.Fatal(got)
	}

	got := DraftRequest("check 3 boxes", "noon", "the gate shuts at 1")
	if got != "Could you check 3 boxes before noon? (I'm asking because the gate shuts at 1.)" {
		t.Fatal(got)
	}
}
