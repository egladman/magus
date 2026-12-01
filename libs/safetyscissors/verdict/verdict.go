package verdict

import (
	"fmt"
	"slices"
	"strings"

	"github.com/egladman/magus/libs/safetyscissors/internal/enum"
)

// Decision is what a rule or the judge answers about a call. None of them says yes: a
// defer is no objection, and the host's own permission flow decides the call. The zero
// value defers, so an empty Verdict{} is what a rule returns when it has nothing to say.
type Decision string

const (
	// Defer adds nothing to the built-in verdict and leaves the call to the host.
	Defer Decision = "defer"
	// Advise lets the call through with context for the caller.
	Advise Decision = "advise"
	// Ask blocks the call until the person approves it through the host's own prompt.
	Ask Decision = "ask"
	// Deny blocks the call.
	Deny Decision = "deny"
)

func decisions() enum.Set[Decision] { return enum.Set[Decision]{Defer, Advise, Ask, Deny} }

// Values lists the declared decisions, excluding the zero value.
func (d Decision) Values() []string { return decisions().Strings() }

// Valid reports whether d is a declared decision. Unset is not one: a caller that
// reads the zero value as a defer checks for it by name.
func (d Decision) Valid() bool { return d != "" && decisions().Valid(d) }

// String renders d for an error message: the value, or "unset" when empty.
func (d Decision) String() string { return enum.String(d) }

// MarshalText writes the name as given.
func (d Decision) MarshalText() ([]byte, error) { return []byte(d), nil }

// UnmarshalText sets d from a name, refusing one outside Values with an
// [*UnknownDecisionError]. An empty name leaves d unset.
func (d *Decision) UnmarshalText(text []byte) error {
	v := Decision(text)
	if v != "" && !v.Valid() {
		return &UnknownDecisionError{Decision: string(text)}
	}
	*d = v
	return nil
}

// UnknownDecisionError is a decision name outside [Decision.Values].
type UnknownDecisionError struct {
	Decision string
}

func (e *UnknownDecisionError) Error() string {
	return fmt.Sprintf("verdict: unknown guard decision %q (want one of %v)", e.Decision, Decision("").Values())
}

// rank orders decisions by strictness, so merging two verdicts keeps the stricter. An
// undeclared decision ranks as deny: a verdict nobody can read must not defer.
func (d Decision) rank() int {
	switch d {
	case "", Defer:
		return 0
	case Advise:
		return 1
	case Ask:
		return 2
	}
	return 3
}

// Verdict is what a rule returns. The zero value defers.
type Verdict struct {
	Decision Decision
	// Reason is shown to the caller: the refusal for a deny, the context for an advise.
	Reason string
	// Rule is the name the verdict reports under, so a trail, a repeated deny and a
	// report can tell one rule from another. "" reports under the seam that asked. See
	// ValidateRuleName.
	Rule string
	// Hint is the one sentence telling the caller how to clear a deny or an ask, or ""
	// when there is nothing to do.
	Hint string
}

// reservedRuleNames are the seams an unnamed verdict reports under; a rule named after
// one would read as an unnamed answer.
func reservedRuleNames() []string { return []string{"command", "spawn", "write", "stop", "step"} }

// isRuleName reports whether name is a rule's name as written: lowercase words of
// letters and digits joined by single hyphens. It is a label, never normalized, so
// "rule2" stands as written.
func isRuleName(name string) bool {
	for word := range strings.SplitSeq(name, "-") {
		if word == "" {
			return false
		}
		for i := 0; i < len(word); i++ {
			if c := word[i]; (c < 'a' || c > 'z') && (c < '0' || c > '9') {
				return false
			}
		}
	}
	return true
}

// RuleNameError is a rule name [ValidateRuleName] refuses. Suggestion is the kebab-case
// spelling when the name is not one, and Reserved is set when it names a seam.
type RuleNameError struct {
	Name       string
	Suggestion string
	Reserved   bool
}

func (e *RuleNameError) Error() string {
	switch {
	case e.Name == "":
		return "verdict: guard rule name is empty"
	case e.Reserved:
		return fmt.Sprintf("verdict: guard rule name %q is reserved: an unnamed %s rule reports under it", e.Name, e.Name)
	}
	return fmt.Sprintf("verdict: guard rule name %q is not lowercase letters and digits joined by single hyphens, as in %q", e.Name, e.Suggestion)
}

// ValidateRuleName refuses a Verdict rule name that is not lowercase words joined by
// hyphens, or that names a seam, with a [*RuleNameError]. The refusal suggests the
// kebab-case spelling.
func ValidateRuleName(name string) error {
	switch {
	case name == "":
		return &RuleNameError{}
	case !isRuleName(name):
		return &RuleNameError{Name: name, Suggestion: kebabCase(name)}
	case slices.Contains(reservedRuleNames(), name):
		return &RuleNameError{Name: name, Reserved: true}
	}
	return nil
}

// Stricter merges two verdicts on one call, keeping the stricter decision and its rule:
// deny over ask over advise over defer. On a tie both reasons and both hints are kept,
// once each, so two rules that agree still explain themselves. The merge reports under
// a's rule, or b's when a names none.
func Stricter(a, b Verdict) Verdict {
	switch {
	case a.Decision.rank() > b.Decision.rank():
		return a
	case b.Decision.rank() > a.Decision.rank():
		return b
	}
	rule := a.Rule
	if rule == "" {
		rule = b.Rule
	}
	return Verdict{Decision: a.Decision, Reason: joinOnce(a.Reason, b.Reason), Rule: rule, Hint: joinOnce(a.Hint, b.Hint)}
}

// joinOnce joins the non-blank texts among a and b, a repeated one once.
func joinOnce(a, b string) string {
	var kept []string
	for _, t := range []string{a, b} {
		if t = strings.TrimSpace(t); t != "" && !slices.Contains(kept, t) {
			kept = append(kept, t)
		}
	}
	return strings.Join(kept, "\n\n")
}

// kebabCase is the spelling a refused name suggests. It copies the word rule of magus's
// types.NameWords, which this module may not import, and keeps only ASCII letters and
// digits, since a rule name allows no others. A word starts at an uppercase letter that
// follows a lowercase one or precedes one, and never at a digit, so denyJsonv2Write is
// deny-jsonv2-write.
func kebabCase(s string) string {
	var b strings.Builder
	b.Grow(len(s) + len(s)/4)
	inWord := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !isLower(c) && !isUpper(c) && !isDigit(c) {
			inWord = false
			continue
		}
		if inWord && isUpper(c) && (isLower(s[i-1]) || startsWordAfterAcronym(s, i)) {
			inWord = false
		}
		if !inWord && b.Len() > 0 {
			b.WriteByte('-')
		}
		inWord = true
		if isUpper(c) {
			c += 'a' - 'A'
		}
		b.WriteByte(c)
	}
	return b.String()
}

// startsWordAfterAcronym reports whether the capital at i, not after a lowercase letter,
// starts the word that follows it: HTTPServer splits before S, and IPv6 stays whole.
func startsWordAfterAcronym(s string, i int) bool {
	if i+1 >= len(s) || !isLower(s[i+1]) {
		return false
	}
	versionMarker := i+2 < len(s) && isDigit(s[i+2])
	return !isUpper(s[i-1]) || !versionMarker
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }
func isLower(c byte) bool { return c >= 'a' && c <= 'z' }
func isUpper(c byte) bool { return c >= 'A' && c <= 'Z' }
