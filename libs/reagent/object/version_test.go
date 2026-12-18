package object

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"
)

type VersionSuite struct{ suite.Suite }

func TestVersionSuite(t *testing.T) { suite.Run(t, new(VersionSuite)) }

func (s *VersionSuite) TestADottedGroupIsValid() {
	s.True(Version("example.widget/v1alpha1").Valid())
}

func (s *VersionSuite) TestAnUndottedGroupIsInvalid() {
	s.False(Version("widget/v1alpha1").Valid())
}

func (s *VersionSuite) TestAnUppercaseGroupIsInvalid() {
	s.False(Version("Example.widget/v1").Valid())
}

func (s *VersionSuite) TestALeadingHyphenLabelIsInvalid() {
	s.False(Version("-example.widget/v1").Valid())
}

func (s *VersionSuite) TestABareAlphaIsInvalid() {
	s.False(Version("example.widget/v1alpha").Valid())
}

func (s *VersionSuite) TestAnOverlongGroupIsInvalid() {
	s.False(Version(strings.Repeat("abcdefghij.", 24) + "widget/v1").Valid())
}

func (s *VersionSuite) TestGroupVersionStability() {
	v := Version("example.widget/v2beta3")
	s.Equal("example.widget", v.Group())
	s.Equal("v2beta3", v.Release())
	s.Equal(StabilityBeta, v.Stability())
}

func (s *VersionSuite) TestMalformedHasNoComponents() {
	v := Version("nope")
	s.Empty(v.Group())
	s.Empty(v.Release())
	s.Empty(v.Stability())
	s.False(v.Valid())
}

func (s *VersionSuite) TestStableStability() {
	s.Equal(StabilityStable, Version("example.widget/v1").Stability())
}

func (s *VersionSuite) TestCompareOrdersWithinGroup() {
	order := []Version{
		"example.widget/v1alpha1", "example.widget/v1alpha2", "example.widget/v1beta1",
		"example.widget/v1", "example.widget/v2alpha1",
	}
	for i := 1; i < len(order); i++ {
		s.Equal(-1, order[i-1].Compare(order[i]))
		s.Equal(1, order[i].Compare(order[i-1]))
	}
	s.Equal(0, order[0].Compare(order[0]))
}

func (s *VersionSuite) TestCompareOrdersGroupsFirst() {
	s.Equal(-1, Version("a.example/v2").Compare("b.example/v1"))
}

func (s *VersionSuite) TestCompareSortsMalformedFirst() {
	s.Equal(-1, Version("nope").Compare("example.widget/v1"))
}

func (s *VersionSuite) TestRefuseNilWhenEqual() {
	s.NoError(Version("example.widget/v1").Refuse("example.widget/v1"))
}

func (s *VersionSuite) TestRefuseNewerMatchesNewerSentinel() {
	s.ErrorIs(Version("example.widget/v1").Refuse("example.widget/v2"), ErrNewer)
}

func (s *VersionSuite) TestRefuseOtherGroupIsNotNewer() {
	err := Version("example.widget/v1").Refuse("example.gadget/v2")
	s.Require().Error(err)
	s.NotErrorIs(err, ErrNewer)
}

func (s *VersionSuite) TestRefuseMissingVersion() {
	err := Version("example.widget/v1").Refuse("")
	s.Require().Error(err)
	s.Contains(err.Error(), "no api_version")
}
