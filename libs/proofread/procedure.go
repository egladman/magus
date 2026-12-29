package proofread

import (
	"regexp"
	"strings"
)

// Match an imperative and its complement together. A number alone can
// be a count, a version, a ratio or a setting with no unit.
var (
	unitsMissing = regexp.MustCompile(`(?i)^(?:(?:bake|cook|simmer|boil|roast|wait|pause|sleep|monitor|observe)(?: [\pL -]+)? for |` +
		`(?:heat|preheat|bake|roast)(?: [\pL -]+)? (?:to|at) |(?:add|measure|mix) )([0-9]+(?:[.,][0-9]+)?)(?: of [\pL -]+)?[.!]?$`)
	noObject    = regexp.MustCompile(`(?i)^(?:open|close|select|start|stop|add|remove|mix|restart|deploy|roll back|delete|increase|decrease|reduce|enable|disable|adjust) (it|them|something|the appropriate one)[.!]?$`)
	vagueAmount = regexp.MustCompile(`(?i)^(?:add|pour|mix in|send|route|direct|divert|increase|decrease|reduce|adjust|scale|raise|lower|roll out) ` +
		`(?:[\pL -]+? )?(a bit|a little|some|a few|slightly|a small amount|as needed|as appropriate)(?: of)?(?: [\pL-]+){0,3}(?: (?:into|to|from|over) (?:the |a )?[\pL-]+(?: [\pL-]+)?)?[.!]?$`)
	pairedObjects = regexp.MustCompile(`(?i)^(?:open|close|start|stop|select|load|install|enable|disable|connect|check) the [\pL-]+(?: [\pL-]+)? and the [\pL-]+(?: [\pL-]+)?[.!]$`)
	noStop        = regexp.MustCompile(`(?i)^(?:wait|monitor|observe|watch|cook|bake|stir|mix|heat|repeat|retry|continue)(?: [\pL -]+)? ` +
		`(for a while|for some time|briefly|until (?:it is |it looks |it's |they are |things (?:are |look ))?(?:done|ready|good|fine|right|better|stable|enough))[.!]?$`)
)

func procedure(_, previous, step localSentence) (localSentence, string) {
	for _, test := range []struct {
		pattern *regexp.Regexp
		hint    string
	}{
		{unitsMissing, "Give the unit or name what to count."},
		{noObject, "Name the object of this step."},
		{vagueAmount, "Give an amount, a range or a way to judge how much."},
		{noStop, "Give a duration or an observable stopping condition."},
	} {
		if test.pattern == noObject && previous.text != "" &&
			(!strings.HasSuffix(strings.TrimRight(step.text, ".!"), " it") || !pairedObjects.MatchString(previous.text)) {
			continue
		}

		if m := test.pattern.FindStringSubmatchIndex(step.text); m != nil {
			fragment := step.text[m[2]:m[3]]
			if strings.EqualFold(fragment, "a bit") {
				tail := strings.TrimRight(step.text[m[3]:], ".!")
				if tail != "" && !strings.HasPrefix(tail, " of ") {
					continue
				}
			}

			return localSentence{fragment, step.start + m[2]}, test.hint + " Check the wording around “" + fragment + "”."
		}
	}

	return localSentence{}, ""
}
