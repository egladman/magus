package proofread

import (
	"slices"
	"strings"
	"testing"
)

var (
	authorNames       = WithAuthorNames("Eli Gladman", "Eli")
	authorDesignators = WithAuthorDesignators("the person", "the user")
)

func thirdPersonMatches(text string, kind Kind, opts ...Option) []string {
	return matches(JudgeText(text, kind, append([]Option{houseOn}, opts...)...), RuleThirdPerson)
}

func assertThirdPerson(t *testing.T, got []string, want ...string) {
	t.Helper()

	if !slices.Equal(got, want) {
		t.Errorf("third-person findings:\n got %q\nwant %q", got, want)
	}
}

const signedLead = "Pin the cache key so a rebuild reuses the last build.\n\n"

func TestThirdPersonReportsTheAuthorsNameAnywhere(t *testing.T) {
	got := thirdPersonMatches(signedLead+"- Keeps Eli's key stable.\n", KindChangeDescription, authorNames)
	assertThirdPerson(t, got, "3:Eli")
}

func TestThirdPersonReportsTheFullNameOnce(t *testing.T) {
	got := thirdPersonMatches(signedLead+"- Eli Gladman asked for it.\n", KindChangeDescription, authorNames)
	assertThirdPerson(t, got, "3:Eli Gladman")
}

func TestThirdPersonReportsALowercaseNameInACommitSubject(t *testing.T) {
	got := thirdPersonMatches("tell eli about the lease\n", KindCommitMessage, authorNames)
	assertThirdPerson(t, got, "1:eli")
}

func TestThirdPersonPassesAnotherPersonsName(t *testing.T) {
	got := thirdPersonMatches(signedLead+"- Thanks Alex for the picks; Elias agrees.\n", KindChangeDescription, authorNames)
	assertThirdPerson(t, got)
}

func TestThirdPersonPassesTheFirstPerson(t *testing.T) {
	got := thirdPersonMatches(signedLead+"- I ruled the other cache out: it misses on every rebuild.\n",
		KindChangeDescription, authorNames, authorDesignators)
	assertThirdPerson(t, got)
}

func TestThirdPersonReportsTheReportedSentences(t *testing.T) {
	text := signedLead + "- The person ruled the old key out on 12-23.\n" +
		"- It drops a gamble the person ruled out.\n" +
		"- The user has already decided the name.\n"
	got := thirdPersonMatches(text, KindChangeDescription, authorDesignators)
	assertThirdPerson(t, got, "3:The person ruled", "4:the person ruled", "5:The user has already decided")
}

func TestThirdPersonReportsAPassiveAgentOfAStrongVerb(t *testing.T) {
	got := thirdPersonMatches(signedLead+"- The other cache was ruled out by the person.\n", KindChangeDescription, authorDesignators)
	assertThirdPerson(t, got, "3:ruled out by the person")
}

func TestThirdPersonReportsAGenitiveRuling(t *testing.T) {
	got := thirdPersonMatches(signedLead+"- It follows the person's ruling.\n", KindChangeDescription, authorDesignators)
	assertThirdPerson(t, got, "3:the person's ruling")
}

func TestThirdPersonReportsPerTheDesignator(t *testing.T) {
	got := thirdPersonMatches(signedLead+"- Per the person, the key stays.\n", KindChangeDescription, authorDesignators)
	assertThirdPerson(t, got, "3:Per the person")
}

func TestThirdPersonReportsASayingVerbInADatedSentence(t *testing.T) {
	got := thirdPersonMatches(signedLead+"- The key stays, as the person asked yesterday.\n", KindChangeDescription, authorDesignators)
	assertThirdPerson(t, got, "3:the person asked")
}

func TestThirdPersonPassesASayingVerbInAnUndatedSentence(t *testing.T) {
	text := signedLead + "- The user asked for JSON and got text.\n" +
		"- The key stays, as the person asked.\n"
	got := thirdPersonMatches(text, KindChangeDescription, authorDesignators)
	assertThirdPerson(t, got)
}

func TestThirdPersonPassesAWeakGenitiveInAnUndatedSentence(t *testing.T) {
	got := thirdPersonMatches(signedLead+"- The user's choice of model is kept.\n", KindChangeDescription, authorDesignators)
	assertThirdPerson(t, got)
}

func TestThirdPersonJudgesAChangelogEntry(t *testing.T) {
	text := "## Unreleased\n\n### Fixed\n\n- The person ruled the old key out on 12-23.\n" +
		"- The user asked for JSON and got text.\n"
	got := thirdPersonMatches(text, KindChangelog, authorDesignators)
	assertThirdPerson(t, got, "5:The person ruled")
}

func TestThirdPersonCountsACommonWordNameOnlyInTitleCase(t *testing.T) {
	text := signedLead + "- Will keeps the key.\n- The key will stay.\n- Mark asked; mark the key as kept.\n"
	got := thirdPersonMatches(text, KindChangeDescription, WithAuthorNames("will", "Mark"))
	assertThirdPerson(t, got, "3:Will", "5:Mark")
}

func TestThirdPersonReportsAWeakVerbInADatedSentence(t *testing.T) {
	got := thirdPersonMatches(signedLead+"- It keeps the name the person picked earlier.\n", KindChangeDescription, authorDesignators)
	assertThirdPerson(t, got, "3:the person picked")
}

func TestThirdPersonPassesAProductBehaviorWithAWeakVerb(t *testing.T) {
	text := signedLead + "- Spawn keeps the model the person picked.\n" +
		"- Before this, the user chose a tier and spawn ignored it.\n" +
		"- A job waits until the person approves.\n"
	got := thirdPersonMatches(text, KindChangeDescription, authorDesignators)
	assertThirdPerson(t, got)
}

func TestThirdPersonPassesAPersonWhoActs(t *testing.T) {
	text := signedLead + "- A person who ruled the cache out reads the log.\n" +
		"- The person who runs the session sees it.\n" +
		"- The person running the session decided nothing.\n"
	got := thirdPersonMatches(text, KindChangeDescription, authorDesignators)
	assertThirdPerson(t, got)
}

func TestThirdPersonPassesAPossessiveAfterPer(t *testing.T) {
	got := thirdPersonMatches(signedLead+"- One cache per the user's workspace.\n", KindChangeDescription, authorDesignators)
	assertThirdPerson(t, got)
}

func TestThirdPersonPassesCodeSpansAndQuotes(t *testing.T) {
	text := signedLead + "- The rule refuses \"the person ruled\" and `Eli`.\n"
	got := thirdPersonMatches(text, KindChangeDescription, authorNames, authorDesignators)
	assertThirdPerson(t, got)
}

func TestThirdPersonPassesABlockQuote(t *testing.T) {
	text := signedLead + "> The person ruled it out, Eli says.\n\nThe quote is the issue's.\n"
	got := thirdPersonMatches(text, KindChangeDescription, authorNames, authorDesignators)
	assertThirdPerson(t, got)
}

func TestThirdPersonPassesURLsMentionsAndSignedTrailers(t *testing.T) {
	text := signedLead + "- See https://example.com/eli/cache and @eli.\n\nSigned-off-by: Eli Gladman <eli@example.com>\n"
	got := thirdPersonMatches(text, KindChangeDescription, authorNames)
	assertThirdPerson(t, got)
}

func TestThirdPersonJudgesNothingWithoutAnAuthor(t *testing.T) {
	got := thirdPersonMatches(signedLead+"- Eli ruled it out; the person ruled it out.\n", KindChangeDescription)
	assertThirdPerson(t, got)
}

func TestThirdPersonLeavesPagesAndAgentDirectivesAlone(t *testing.T) {
	text := "The person ruled it out on 12-23, Eli says.\n"
	for _, kind := range []Kind{KindReference, KindGuide, KindAgentBrief, KindAgentReply, KindPrinciple} {
		assertThirdPerson(t, thirdPersonMatches(text, kind, authorNames, authorDesignators))
	}
}

func TestThirdPersonJudgesEverySignedKind(t *testing.T) {
	var judged []Kind

	for i := range builtinKinds {
		if builtinKinds[i].judges(RuleThirdPerson) {
			judged = append(judged, builtinKinds[i].Name)
		}
	}

	want := []Kind{KindChangeDescription, KindReviewSummary, KindReviewInline, KindReviewReply, KindCommitMessage, KindIssue, KindChangelog}
	if !slices.Equal(judged, want) {
		t.Errorf("kinds judging third-person = %q, want %q", judged, want)
	}
}

func TestThirdPersonFixLineGivesTheReasonOrTheRecord(t *testing.T) {
	for _, f := range JudgeText(signedLead+"- Eli ruled it; the person ruled it out.\n", KindChangeDescription, houseOn,
		authorNames, authorDesignators) {
		if f.Rule == RuleThirdPerson && !strings.HasSuffix(f.Message, "state the reason itself, or link the decision record.") {
			t.Errorf("%s: message %q names no fix", f.Match, f.Message)
		}
	}
}
