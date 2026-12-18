package journal

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"
)

type RefKindSuite struct{ suite.Suite }

func TestRefKindSuite(t *testing.T) { suite.Run(t, new(RefKindSuite)) }

func (s *RefKindSuite) TestEveryPrefixHoldsALetterOutsideHex() {
	for _, k := range RefKinds() {
		s.True(k.Prefix.Valid(), "prefix %q", k.Prefix)
	}
}

func (s *RefKindSuite) TestFedIsRefusedAsAPrefix() {
	s.False(RefPrefix("fed").Valid())
	s.False(ValidPayloadRef("fed" + strings.Repeat("0", refHexLen)))
}

func (s *RefKindSuite) TestPrefixesAreDistinct() {
	seen := map[RefPrefix]bool{}
	for _, k := range RefKinds() {
		s.False(seen[k.Prefix], "prefix %q registered twice", k.Prefix)
		seen[k.Prefix] = true
	}
}

func (s *RefKindSuite) TestEveryRowNamesItsStoreRetentionAndReader() {
	for _, k := range RefKinds() {
		s.NotEmpty(k.Kind, "kind of %q", k.Prefix)
		s.NotEmpty(k.Store, "store of %q", k.Prefix)
		s.NotEmpty(k.Retention, "retention of %q", k.Prefix)
		s.True(strings.HasPrefix(k.Reader, "query "), "reader of %q is %q", k.Prefix, k.Reader)
	}
}

func (s *RefKindSuite) TestRefKindOfReadsEveryPayloadKind() {
	for _, k := range RefKinds() {
		if !k.Payload {
			continue
		}
		got, ok := RefKindOf(string(k.Prefix) + strings.Repeat("a", refHexLen))
		s.True(ok, "prefix %q", k.Prefix)
		s.Equal(k.Prefix, got.Prefix)
	}
}

func (s *RefKindSuite) TestRefKindOfReadsARunAndAnInvocation() {
	run, ok := RefKindOf("out1a2b3c")
	s.True(ok)
	s.Equal(RefRun, run.Prefix)
	inv, ok := RefKindOf("invmsm3vcou1")
	s.True(ok)
	s.Equal(RefInvocation, inv.Prefix)
}

func (s *RefKindSuite) TestRefKindOfRefusesAnUnregisteredPrefix() {
	for _, ref := range []string{"zzz", "zzz" + strings.Repeat("0", refHexLen), "output", "out", "outXYZ", "inv"} {
		_, ok := RefKindOf(ref)
		s.False(ok, "RefKindOf(%q)", ref)
	}
}

func (s *RefKindSuite) TestRefKindListNamesEveryKind() {
	list := RefKindList()
	for _, k := range RefKinds() {
		s.Contains(list, string(k.Prefix)+" ("+k.Kind+")")
	}
}
