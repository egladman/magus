// Package ambiguity identifies wording with multiple meanings in Magus.
package ambiguity

import "regexp"

// ciWord is the bare token that collides: magus's reserved target name, and the
// everyday shorthand for a host's continuous-integration run. A name that only holds
// it (`ci-1a-cache`, `feat/ci-1a`, `ci.yml`) is not the word.
var ciWord = regexp.MustCompile(`(?i)(?:^|[^\w/.-])(ci)(?:$|[^\w/.-]|\.(?:\W|$))`)

// ciMeansMagus is phrasing that picks the magus target. Any match resolves the ambiguity.
var ciMeansMagus = regexp.MustCompile(`(?i)\b(?:` +
	`affected\s+ci` +
	`|(?:magus\s+)?(?:run|affected)\s+ci` +
	`|ci\s+target` +
	`|target\s+(?:named\s+)?ci` +
	`|magus(?:'s|\s+)?\s*ci` +
	`|the\s+gate` +
	`)\b`)

// ciMeansHost is phrasing that picks the host's CI/CD. Any match resolves the ambiguity.
var ciMeansHost = regexp.MustCompile(`(?i)\b(?:` +
	`github\s+actions?` +
	`|gha` +
	`|gitlab\s+ci` +
	`|circle\s*ci` +
	`|buildkite` +
	`|jenkins` +
	`|travis` +
	`|azure\s+pipelines?` +
	`|ci/?cd` +
	`|continuous\s+integration` +
	`|workflow\s+run` +
	`|actions?\s+run` +
	`|pr\s+checks?` +
	`|pull[- ]request\s+checks?` +
	`|(?:github|gitlab|hosted|remote)\s+ci` +
	`|host\s+ci` +
	`|platform\s+ci` +
	`)\b`)

// CI returns the byte offset of the first unresolved CI token, or -1.
// The caller chooses the context, such as one sentence or one message.
func CI(text string) int {
	at := ciWord.FindStringSubmatchIndex(text)
	if at == nil || ClarifiesCI(text) {
		return -1
	}

	return at[2]
}

// ClarifiesCI reports whether text names the Magus target or host checks.
func ClarifiesCI(text string) bool {
	return ciMeansMagus.MatchString(text) || ciMeansHost.MatchString(text)
}
