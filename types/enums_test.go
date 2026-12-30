package types

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestEnumPrecedentFamilyClosesItsSet(t *testing.T) {
	t.Parallel()

	assert.Equal(t,
		[]string{
			"dep-direction", "imported-packages", "err-sentinel-name", "test-package-name", "param-name-by-type",
			"param-order", "ctx-first", "error-last", "needs-direction",
		},
		PrecedentFamily("").Values())
	assert.Equal(t,
		map[PrecedentFamily]bool{"": true, PrecedentImportedPackages: true, "dep-fan-out": false},
		map[PrecedentFamily]bool{"": PrecedentFamily("").Valid(), PrecedentImportedPackages: PrecedentImportedPackages.Valid(), "dep-fan-out": PrecedentFamily("dep-fan-out").Valid()})
	assert.Equal(t, "unset", PrecedentFamily("").String())
}

func TestEnumSpliceSetsClose(t *testing.T) {
	t.Parallel()

	assert.Equal(t, []string{"create", "replace", "remove", "move", "rename", "patch", "fix", "json-patch"}, ChangeKind("").Values())
	assert.Equal(t, []string{"once", "every"}, ReplaceCount("").Values())
	assert.Equal(t, []string{"literal", "regex"}, MatchSyntax("").Values())
	assert.Equal(t, []string{"regular", "executable"}, FileMode("").Values())
	assert.Equal(t,
		[]bool{true, false, true, false, true, false, true, false},
		[]bool{
			ChangeJSONPatch.Valid(), ChangeKind("unknown").Valid(),
			ReplaceEvery.Valid(), ReplaceCount("all").Valid(),
			MatchRegex.Valid(), MatchSyntax("glob").Valid(),
			FileExecutable.Valid(), FileMode("0755").Valid(),
		})
	assert.True(t, ChangeFix.Valid())
	assert.Equal(t, "unset", ChangeKind("").String())
}

func TestEnumConformanceSetsClose(t *testing.T) {
	t.Parallel()

	assert.Equal(t,
		[]string{
			"file-lines", "func-lines", "type-methods", "file-symbols", "imported-packages", "clone-tokens", "export-scope",
			"call-sequence", "shared-body", "shared-reach", "caller-spread", "mode-knobs", "alias-share", "name-clash", "main-logic", "store-path-export", "file-split",
		},
		ConformanceMetric("").Values())
	assert.Equal(t, []string{"source", "main", "test"}, ConformancePopulation("").Values())
	assert.Equal(t,
		[]bool{true, false, true, false},
		[]bool{
			ConformanceCloneTokens.Valid(), ConformanceMetric("clones").Valid(),
			ConformancePopMain.Valid(), ConformancePopulation("vendor").Valid(),
		})
	assert.Equal(t, "unset", ConformanceMetric("").String())
}
