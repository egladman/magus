package proofread

import "strings"

// DraftRequest builds one editable line from supplied fragments alone.
// An empty action leaves a blank. Empty event and reason clauses disappear.
// Keep requirements in the action.
func DraftRequest(action, before, reason string) string {
	action = strings.TrimSpace(action)
	if action == "" {
		action = "[action]"
	}

	line := "Could you " + action
	if event := strings.TrimSpace(before); event != "" {
		line += " before " + event
	}

	line += "?"
	if why := strings.TrimSpace(reason); why != "" {
		line += " (I'm asking because " + why + ".)"
	}

	return line
}
