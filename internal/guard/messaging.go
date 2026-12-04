package guard

import (
	"strings"

	"github.com/egladman/magus/libs/safetyscissors/verdict"
)

// adviseOnly lowers a refusal or a prompt on a message to advice that carries its
// reason. magus judges what a session does, never what it says: a receiver's own
// guard judges whatever the message leads it to do.
func adviseOnly(j verdict.Judgment) verdict.Judgment {
	if j.Decision != verdict.Deny && j.Decision != verdict.Ask {
		return j
	}
	parts := []string{j.Reason, j.Context}
	if j.Reason == "" || j.Context == "" {
		parts = []string{j.Reason + j.Context}
	}
	j.Decision, j.Reason, j.Context = verdict.Advise, "", strings.Join(parts, "\n\n")
	return j
}
