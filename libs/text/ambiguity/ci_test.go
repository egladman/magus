package ambiguity

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestAsksAmbiguousCIWord(t *testing.T) {
	t.Parallel()
	for _, prompt := range []string{
		"get ci passing",
		"is ci red?",
		"fix CI",
		"why did ci fail",
		"make sure ci is green before you push",
	} {
		assert.GreaterOrEqualf(t, CI(prompt), 0, "%q leaves the word ci ambiguous", prompt)
	}
}

func TestAsksAmbiguousCIWordIgnoresClarified(t *testing.T) {
	t.Parallel()
	for _, prompt := range []string{
		`we need to get "affected ci" passing`,
		"run magus affected ci",
		"the ci target is failing",
		"github actions is red",
		"check the GHA run",
		"gitlab ci failed on main",
		"is the host CI broken?",
		"CI/CD is green",
		"continuous integration failed",
		"look at the PR checks",
		"fix the flaky cache test",
		"this is important: run the gate",
	} {
		assert.Equalf(t, -1, CI(prompt), "%q is not an ambiguous ci word", prompt)
	}
	assert.True(t, ClarifiesCI("run the gate"), "the gate is the magus target")
	assert.True(t, ClarifiesCI("github actions is red"), "github actions is the host CI/CD")
}
