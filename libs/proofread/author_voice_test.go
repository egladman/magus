package proofread

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
)

var authorSentences = []string{
	"Let's merge it after the build.", "I can't see a problem.", "It's close.", "We'll see.", "I'd keep it.",
	"That's fine by me, honestly.", "I'll fix the typo in the docs.", "It's already idempotent.",
	"Can you share the log?", "I'll split it into two commits.", "I don't think it matters for now.",
	"We can drop this once the server is gone.", "Good catch.", "I think the test is flaky, not the code.",
}

// authorReplies are n short replies in an invented author's voice: first
// person, contracted, no markup, about 20 words each.
func authorReplies(n int) []string {
	out := make([]string, n)

	for i := range out {
		picked := []string{fmt.Sprintf("I think this works for case %d.", i)}
		for j := 1; j <= 3; j++ {
			picked = append(picked, authorSentences[(i*j+j*5)%len(authorSentences)])
		}

		out[i] = strings.Join(picked, " ")
	}

	return out
}

func authorVoice(t *testing.T) *Voice {
	t.Helper()

	v, err := BuildVoice(map[Kind][]string{KindReviewReply: authorReplies(60)})
	if err != nil {
		t.Fatal(err)
	}

	if v.Kinds[KindChangeDescription].Windows == nil {
		t.Fatalf("authorVoice has no windows: %+v", v.Kinds[KindChangeDescription])
	}

	return v
}

func drifts(text string, kind Kind, opts ...Option) []Finding {
	var out []Finding

	for _, f := range JudgeText(text, kind, opts...) {
		if f.Rule == RuleVoiceDrift {
			out = append(out, f)
		}
	}

	return out
}

func TestBuildVoiceKeepsAggregatesAlone(t *testing.T) {
	texts := authorReplies(60)
	texts[3] = "Zanzibar ships the quokka build."

	v, err := BuildVoice(map[Kind][]string{KindReviewReply: texts})
	if err != nil {
		t.Fatal(err)
	}

	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}

	for _, word := range []string{"zanzibar", "quokka", "merge", "think"} {
		if strings.Contains(strings.ToLower(string(data)), word) {
			t.Errorf("the voice file holds the word %q:\n%s", word, data)
		}
	}

	k := v.Kinds[KindChangeDescription]
	if v.APIVersion != VoiceSchema || k.Texts != 60 || k.Words < MinVoiceWords {
		t.Fatalf("BuildVoice = %+v, want schema %s, 60 texts and %d words or more", v, VoiceSchema, MinVoiceWords)
	}

	if len(k.Windows) < 5 || k.SubjectP95 != 0 {
		t.Fatalf("pooled voice = %+v, want 5 windows or more and no subject length", k)
	}

	for i, w := range k.Windows {
		if _, ok := w["function_words.i"]; !ok || len(w) < minVoiceFeatures {
			t.Errorf("window %d = %v, want the rate of I among %d features or more", i, w, minVoiceFeatures)
		}
	}
}

func TestBuildVoiceSkipsAKindUnderMinVoiceWords(t *testing.T) {
	v, err := BuildVoice(map[Kind][]string{KindReviewReply: authorReplies(10)})
	if err != nil {
		t.Fatal(err)
	}

	if k := v.Kinds[KindChangeDescription]; k.Windows != nil || k.Texts != 10 || k.Words >= MinVoiceWords {
		t.Errorf("kind = %+v, want its counts and no windows", k)
	}

	if got := drifts(agentDraft, KindReviewReply, WithVoice(v)); got != nil {
		t.Errorf("voice-drift with no reference = %v, want none", got)
	}
}

func TestVoiceCoversOnlyAKindItHoldsAReferenceFor(t *testing.T) {
	v := authorVoice(t)

	for _, kind := range VoiceSources(KindChangeDescription) {
		if err := v.Covers(*spec(kind)); err != nil {
			t.Errorf("Covers(%s) = %v, want nil: it pools into change-description", kind, err)
		}
	}

	if err := v.Covers(*spec(KindGuide)); err != nil {
		t.Errorf("Covers(guide) = %v, want nil: a guide is judged against no voice", err)
	}

	want := "it holds no commit-message texts, which commit-message is judged against"
	if err := v.Covers(*spec(KindCommitMessage)); err == nil || err.Error() != want {
		t.Errorf("Covers(commit-message) = %v, want %q", err, want)
	}

	short, err := BuildVoice(map[Kind][]string{KindReviewReply: authorReplies(10)})
	if err != nil {
		t.Fatal(err)
	}

	want = fmt.Sprintf("it holds %d words of change-description, under 1000, so review-reply has no reference to be judged against",
		short.Kinds[KindChangeDescription].Words)
	if err := short.Covers(*spec(KindReviewReply)); err == nil || err.Error() != want {
		t.Errorf("Covers on a short voice = %v, want %q", err, want)
	}
}

func TestVoiceKindsAndTheirSources(t *testing.T) {
	if got, want := VoiceKinds(), []Kind{KindChangeDescription, KindCommitMessage}; !slices.Equal(slices.Sorted(slices.Values(got)), want) {
		t.Errorf("VoiceKinds() = %v, want %v", got, want)
	}

	if got := VoiceSources(KindCommitMessage); !slices.Equal(got, []Kind{KindCommitMessage}) {
		t.Errorf("VoiceSources(commit-message) = %v", got)
	}

	if got := VoiceSources(KindChangeDescription); !slices.Contains(got, KindChangeDescription) || !slices.Contains(got, KindReviewReply) {
		t.Errorf("VoiceSources(change-description) = %v, want descriptions and review replies among them", got)
	}

	if got := VoiceSources(KindGuide); got != nil {
		t.Errorf("VoiceSources(guide) = %v, want none", got)
	}
}

func TestBuildVoiceMeasuresThePooledVoiceOnEveryFeature(t *testing.T) {
	long := make([]string, 8)
	for i := range long {
		long[i] = strings.Join(authorReplies(12), " ")
	}

	v, err := BuildVoice(map[Kind][]string{KindIssue: long, KindReviewReply: long, KindChangeDescription: long})
	if err != nil {
		t.Fatal(err)
	}

	w := v.Kinds[KindChangeDescription].Windows
	if w == nil {
		t.Fatal("change-description has no windows")
	}

	for _, f := range []Feature{"template_rate", "tag_compression", "punctuation.colon"} {
		if _, ok := sortedValues(w)[f]; !ok {
			t.Errorf("the pooled windows lack %s; a draft's own kind leaves it out, not the voice", f)
		}
	}
}

func TestBuildVoiceRefusesWhatItCannotMeasure(t *testing.T) {
	cases := map[string]struct {
		texts map[Kind][]string
		want  string
	}{
		"a kind with no voice": {map[Kind][]string{KindGuide: {"Run it."}},
			"a voice measures change-description, review-summary, review-inline, review-reply, commit-message and issue, not guide"},
		"no prose word": {map[Kind][]string{KindReviewReply: {"", "```\ncode\n```"}}, "no text has a prose word to measure"},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := BuildVoice(tc.texts); err == nil || err.Error() != tc.want {
				t.Errorf("BuildVoice error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestVoiceDriftIsOffWithoutAVoice(t *testing.T) {
	if got := drifts(agentDraft, KindReviewReply); got != nil {
		t.Errorf("voice-drift with no voice = %v, want none", got)
	}

	if got := drifts(agentDraft, KindReviewReply, WithOnly(RuleVoiceDrift)); got != nil {
		t.Errorf("voice-drift named by -only with no voice = %v, want none", got)
	}
}

func TestAVoiceRelaxesTenseOnChangeDescriptionsAlone(t *testing.T) {
	writesI := &Voice{APIVersion: VoiceSchema, Kinds: map[Kind]VoiceStats{
		KindChangeDescription: {Texts: MinVoiceTexts, Words: 600, Future: 4},
	}}
	tooFew := &Voice{APIVersion: VoiceSchema, Kinds: map[Kind]VoiceStats{
		KindChangeDescription: {Texts: MinVoiceTexts - 1, Words: 600, Future: 4},
	}}
	noFuture := &Voice{APIVersion: VoiceSchema, Kinds: map[Kind]VoiceStats{
		KindChangeDescription: {Texts: MinVoiceTexts, Words: 600, Future: 1},
	}}
	deny := WithDecisions(map[Rule]Decision{RuleTense: DecisionDeny})

	cases := []struct {
		name  string
		kind  Kind
		voice *Voice
		want  Decision
	}{
		{"no voice", KindChangeDescription, nil, DecisionDeny},
		{"a voice that writes will", KindChangeDescription, writesI, DecisionAdvise},
		{"the same voice on an issue", KindIssue, writesI, DecisionDeny},
		{"too few descriptions", KindChangeDescription, tooFew, DecisionDeny},
		{"no future tense", KindChangeDescription, noFuture, DecisionDeny},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			found := JudgeText("keep the cache key stable\n\nI will sort the inputs before hashing.", tc.kind,
				deny, WithOnly(RuleTense), WithVoice(tc.voice))
			if len(found) == 0 {
				t.Fatal("tense found nothing")
			}

			for _, f := range found {
				if f.Decision != tc.want {
					t.Errorf("tense on %q = %s, want %s", f.Match, f.Decision, tc.want)
				}
			}
		})
	}
}

func TestBuildVoiceMeasuresTheRatesThatRelaxTense(t *testing.T) {
	texts := make([]string, MinVoiceTexts)
	for i := range texts {
		texts[i] = fmt.Sprintf("fix the build %d\n\nI will add the missing flag, and I will test it on my machine.", i)
	}

	v, err := BuildVoice(map[Kind][]string{KindChangeDescription: texts})
	if err != nil {
		t.Fatal(err)
	}

	if !v.RelaxesTense() {
		t.Errorf("RelaxesTense = false for %+v, want true", v.Kinds[KindChangeDescription])
	}

	if (*Voice)(nil).RelaxesTense() {
		t.Error("a nil voice relaxes tense")
	}
}

func TestReadVoiceRoundTripsAndRefusesBadFiles(t *testing.T) {
	data, err := json.Marshal(authorVoice(t))
	if err != nil {
		t.Fatal(err)
	}

	v, err := ReadVoice(strings.NewReader(string(data)))
	if err != nil || v.Kinds[KindChangeDescription].Texts != 60 || v.Kinds[KindChangeDescription].Windows == nil {
		t.Fatalf("ReadVoice = %+v, %v, want the voice back", v, err)
	}

	signed := func(body string) string {
		return `{"api_version":"proofread.voice/v1alpha1","kinds":{"change-description":` + body + `}}`
	}
	rebuild := func(schema string) string {
		return "voice file is from an earlier proofread: schema " + schema + ": rerun `proofread voice build` to rebuild the voice file"
	}

	cases := map[string]struct{ body, want string }{
		"the first version": {`{"schema":"proofread-voice/1","kinds":{"issue":{"ranges":{}}}}`,
			rebuild(`"proofread-voice/1"`)},
		"one cut for every window": {
			`{"schema":"proofread-voice/2","kinds":{"issue":{"windows":{"count":1,"values":{},"cut":1}}}}`,
			rebuild(`"proofread-voice/2"`),
		},
		"windows without ranges":   {`{"schema":"proofread-voice/3","kinds":{}}`, rebuild(`"proofread-voice/3"`)},
		"the last numbered schema": {`{"schema":"proofread-voice/4","kinds":{}}`, rebuild(`"proofread-voice/4"`)},
		"another schema":           {`{"api_version":"proofread.voice/v9","kinds":{}}`, `api_version "proofread.voice/v9" is not proofread.voice/v1alpha1`},
		"an unknown kind": {`{"api_version":"proofread.voice/v1alpha1","kinds":{"guide":{}}}`,
			"a voice measures change-description and commit-message, not guide"},
		"a kind pooled into another": {`{"api_version":"proofread.voice/v1alpha1","kinds":{"issue":{}}}`,
			"a voice measures change-description and commit-message, not issue"},
		"an unknown feature": {signed(`{"windows":[{"punctuation.comma":1,"typos":1}]}`),
			`change-description: unknown feature "typos"`},
		"a window of one feature": {signed(`{"windows":[{"punctuation.comma":1,"punctuation.paren":0},{"punctuation.comma":1}]}`),
			"change-description: window 1 has 1 features, want 2 or more"},
		"a subject length off commits": {signed(`{"subject_chars_p95":40}`),
			"change-description: only commit messages keep a subject length"},
		"windows on commits": {`{"api_version":"proofread.voice/v1alpha1","kinds":{"commit-message":{"windows":[{}]}}}`,
			"commit-message: commit messages keep no windows"},
		"an unknown field": {`{"api_version":"proofread.voice/v1alpha1","text":"hi"}`, `voice file: json: unknown field "text"`},
		"a range of an unknown feature": {signed(`{"ranges":{"typos":{"p5":0,"p95":1,"windows":9}}}`),
			`change-description: no range is kept of feature "typos"`},
		"a range from too few windows": {signed(`{"ranges":{"triads_per_1000":{"p5":0,"p95":1,"windows":4}}}`),
			"change-description: range of triads_per_1000 comes from 4 windows, want 5 or more"},
		"a range turned over": {signed(`{"ranges":{"triads_per_1000":{"p5":2,"p95":1,"windows":9}}}`),
			"change-description: range of triads_per_1000 has p5 2 over p95 1"},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := ReadVoice(strings.NewReader(tc.body)); err == nil || err.Error() != tc.want {
				t.Errorf("ReadVoice error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestBuildVoicePoolsSignedProseIntoOneVoice(t *testing.T) {
	v, err := BuildVoice(map[Kind][]string{
		KindReviewSummary: authorReplies(20), KindReviewInline: authorReplies(20), KindIssue: authorReplies(10),
		KindChangeDescription: authorReplies(10),
	})
	if err != nil {
		t.Fatal(err)
	}

	if k := v.Kinds[KindChangeDescription]; k.Texts != 60 || k.Windows == nil {
		t.Errorf("change-description = %+v, want the 60 reviews, issues and descriptions with windows", k)
	}

	if len(v.Kinds) != 1 {
		t.Errorf("BuildVoice kept a kind apart: %+v", v.Kinds)
	}
}

func TestAPooledVoiceKeepsEachKindsFeatureExclusions(t *testing.T) {
	ranks := func(f Feature, kinds ...Kind) bool {
		return slices.ContainsFunc(rankedFeatures(kinds...), func(r voiceFeature) bool { return r.name == f })
	}

	for _, kind := range []Kind{KindReviewSummary, KindReviewInline, KindReviewReply} {
		if ranks("template_rate", kind) || ranks("tag_compression", kind) {
			t.Errorf("%s ranks template_rate or tag_compression, want neither", kind)
		}
	}

	if ranks("punctuation.colon", KindIssue) {
		t.Error("issue ranks colons, want them off")
	}

	if !ranks("template_rate", KindChangeDescription) || !ranks("punctuation.colon", KindChangeDescription) {
		t.Error("change-description lost a feature")
	}

	if ranks("template_rate", "my-review", KindReviewReply) {
		t.Error("a kind extending review-reply ranks template_rate, want it off")
	}
}

func TestAVoiceRelaxesTenseWithNoFirstPersonRate(t *testing.T) {
	texts := make([]string, MinVoiceTexts)
	for i := range texts {
		texts[i] = fmt.Sprintf("fix the build %d\n\nThe flag will land with the next release, and the cache will hold.", i)
	}

	v, err := BuildVoice(map[Kind][]string{KindChangeDescription: texts})
	if err != nil {
		t.Fatal(err)
	}

	if !v.RelaxesTense() {
		t.Errorf("RelaxesTense = false for %+v, want true from the future tense alone", v.Kinds[KindChangeDescription])
	}
}
