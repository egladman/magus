package jobs

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/egladman/magus/libs/testkit"
	"github.com/stretchr/testify/suite"
)

const rekeyBefore = `# policy
proofread:
  baseline:
    old.go: {banner: 2, provenance: 1}
    gone.go: {banner: 1}
    keep.go: {banner: 3}
exhaustive-switch:
  baseline:
    - {path: old.go, symbol: A}
`

type RekeySuite struct {
	suite.Suite
	fates fateOf
}

func TestRekeySuite(t *testing.T) { suite.Run(t, new(RekeySuite)) }

func (s *RekeySuite) SetupTest() {
	s.fates = func(p string) fate {
		switch p {
		case "old.go":
			return fate{Gone: true, To: "pkg/new.go"}
		case "gone.go":
			return fate{Gone: true}
		}
		return fate{}
	}
}

func (s *RekeySuite) TestAMoveMayRekeyItsRow() {
	after := strings.NewReplacer("    old.go: {banner", "    pkg/new.go: {banner", "{path: old.go,", "{path: pkg/new.go,").Replace(rekeyBefore)

	got := judgeRekey("analyzers.yaml", rekeyBefore, after, s.fates)

	s.True(got.Allowed, got.Refusal)
	s.Equal([]string{"old.go -> pkg/new.go", "gone.go (deleted)", "old.go -> pkg/new.go"}, got.May)
}

func (s *RekeySuite) TestADeletionMayDropItsRow() {
	after := strings.Replace(rekeyBefore, "    gone.go: {banner: 1}\n", "", 1)

	got := judgeRekey("analyzers.yaml", rekeyBefore, after, s.fates)

	s.True(got.Allowed, got.Refusal)
}

func (s *RekeySuite) TestAnUnrelatedRowStaysRefused() {
	after := strings.Replace(rekeyBefore, "    keep.go: {banner: 3}\n", "", 1)

	got := judgeRekey("analyzers.yaml", rekeyBefore, after, s.fates)

	s.False(got.Allowed)
	s.Contains(got.Refusal, "keep.go")
	s.Contains(got.Refusal, "old.go -> pkg/new.go", "the refusal names the rows the diff lets the job touch")
	s.Contains(got.Refusal, "gone.go (deleted)")
}

func (s *RekeySuite) refused(after string) bool {
	return !judgeRekey("analyzers.yaml", rekeyBefore, after, s.fates).Allowed
}

func (s *RekeySuite) TestAValueChangeStaysRefused() {
	s.True(s.refused(strings.Replace(rekeyBefore, "    old.go: {banner: 2, provenance: 1}", "    pkg/new.go: {banner: 5, provenance: 1}", 1)), "a count changed with the key")
	s.True(s.refused(strings.Replace(rekeyBefore, "    old.go: {banner: 2, provenance: 1}", "    other.go: {banner: 2, provenance: 1}", 1)), "a row keyed elsewhere")
	s.True(s.refused(rekeyBefore+"    - {path: new.go, symbol: B}\n"), "a row added")
	s.True(s.refused(strings.Replace(rekeyBefore, "# policy", "# policy changed", 1)), "a comment edited")
	s.True(s.refused(strings.Replace(rekeyBefore, "    - {path: old.go, symbol: A}\n", "", 1)+"extra:\n  baseline:\n    - {path: pkg/new.go, symbol: A}\n"), "a row moved to another analyzer")
}

func (s *RekeySuite) TestANestedProjectRowKeysFromItsRoot() {
	before := "proofread:\n  baseline:\n    x.go: {banner: 4}\n"
	fates := func(p string) fate {
		if p == "libs/p/x.go" {
			return fate{Gone: true, To: "libs/p/sub/y.go"}
		}
		return fate{}
	}

	s.True(judgeRekey("libs/p/analyzers.yaml", before, "proofread:\n  baseline:\n    sub/y.go: {banner: 4}\n", fates).Allowed)
	s.False(judgeRekey("analyzers.yaml", before, "proofread:\n  baseline:\n    sub/y.go: {banner: 4}\n", fates).Allowed,
		"the same text at the workspace root names other files")
}

func (s *RekeySuite) TestADiffReadsAMoveAndADeletion() {
	body := "package a\n\nfunc One() {}\nfunc Two() {}\nfunc Three() {}\n"
	repo := testkit.NewRepository(s.T(), map[string]string{"old.go": body, "gone.go": "package g\n", "analyzers.yaml": rekeyBefore})
	base := repo.Head()
	s.Require().NoError(os.Remove(filepath.Join(repo.Root(), "old.go")))
	s.Require().NoError(os.Remove(filepath.Join(repo.Root(), "gone.go")))
	after := strings.NewReplacer("    old.go: {banner", "    pkg/new.go: {banner", "{path: old.go,", "{path: pkg/new.go,", "    gone.go: {banner: 1}\n", "").Replace(rekeyBefore)
	repo.Commit("move", map[string]string{"pkg/new.go": body + "func Four() {}\n", "analyzers.yaml": after})
	driver, why := resolveDriver(s.T().Context(), repo.Root())
	s.Require().NotNil(driver, why)
	changed, err := driver.ChangedFiles(s.T().Context(), repo.Root(), base)
	s.Require().NoError(err)

	got := rekeyedFiles(s.T().Context(), driver, repo.Root(), base, changed)

	s.True(got["analyzers.yaml"].Allowed, got["analyzers.yaml"].Refusal)
	s.Equal([]string{"old.go -> pkg/new.go", "gone.go (deleted)", "old.go -> pkg/new.go"}, got["analyzers.yaml"].May)
}
