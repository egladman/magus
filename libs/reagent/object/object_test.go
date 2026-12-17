package object

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/suite"
)

type widgetSpec struct {
	Size int `json:"size"`
}

func (widgetSpec) Kind() Kind             { return "Widget" }
func (widgetSpec) APIVersion() APIVersion { return "example.widget/v1alpha1" }

type DocumentSuite struct{ suite.Suite }

func TestObjectSuite(t *testing.T) { suite.Run(t, new(DocumentSuite)) }

func (s *DocumentSuite) TestSpecHeaderNamesSpecType() {
	s.Equal(Header{APIVersion: "example.widget/v1alpha1", Kind: "Widget"}, SpecHeader[widgetSpec]())
}

func (s *DocumentSuite) TestNewObjectStampsHeader() {
	object := New(Meta{Name: "w"}, widgetSpec{Size: 3})
	s.Equal(APIVersion("example.widget/v1alpha1"), object.APIVersion)
	s.Equal(Kind("Widget"), object.Kind)
}

func (s *DocumentSuite) TestMarshalUsesSnakeCaseKeys() {
	data, err := json.Marshal(New(Meta{Name: "w", Generation: 2}, widgetSpec{Size: 3}))
	s.Require().NoError(err)
	s.JSONEq(`{"api_version":"example.widget/v1alpha1","kind":"Widget",
		"metadata":{"name":"w","generation":2},"spec":{"size":3}}`, string(data))
}

func (s *DocumentSuite) TestARefusalOfAnotherKindIsNotNewer() {
	var err error = &RefusedError{Want: SpecHeader[widgetSpec](), Got: Header{APIVersion: "example.widget/v1alpha1", Kind: "Gadget"}}
	s.NotErrorIs(err, ErrNewer)
}

func (s *DocumentSuite) TestARefusalOfANewerVersionIsNewer() {
	var err error = &RefusedError{Want: SpecHeader[widgetSpec](), Got: Header{APIVersion: "example.widget/v1", Kind: "Widget"}}
	s.ErrorIs(err, ErrNewer)
}

func (s *DocumentSuite) TestRequiresReadsAnnotation() {
	m := Meta{Annotations: map[string]string{"example.widget/requires": "a, b,,c"}}
	s.Equal([]Feature{"a", "b", "c"}, m.Requires("example.widget"))
}

func (s *DocumentSuite) TestRequiresIgnoresOtherGroups() {
	m := Meta{Annotations: map[string]string{"example.gadget/requires": "a"}}
	s.Nil(m.Requires("example.widget"))
}

func (s *DocumentSuite) TestUnmetListsUnknownFeaturesInOrder() {
	m := Meta{Annotations: map[string]string{"example.widget/requires": "a,b,c"}}
	s.Equal([]Feature{"b", "c"}, m.Unmet("example.widget", []Feature{"a"}))
}

func (s *DocumentSuite) TestWithRequiresWritesAnnotation() {
	m := Meta{Annotations: map[string]string{"other": "x"}}.WithRequires("example.widget", []Feature{"a", "b"})
	s.Equal(map[string]string{"other": "x", "example.widget/requires": "a,b"}, m.Annotations)
}

func (s *DocumentSuite) TestWithRequiresEmptyDropsAnnotation() {
	m := Meta{Annotations: map[string]string{"example.widget/requires": "a"}}.WithRequires("example.widget", nil)
	s.Nil(m.Annotations)
}

func (s *DocumentSuite) TestWithRequiresLeavesReceiverMap() {
	before := map[string]string{"example.widget/requires": "a"}
	Meta{Annotations: before}.WithRequires("example.widget", []Feature{"b"})
	s.Equal(map[string]string{"example.widget/requires": "a"}, before)
}

func (s *DocumentSuite) TestEmbeddedHeaderStaysTopLevel() {
	type record struct {
		Header
		Status string `json:"status"`
	}
	data, err := json.Marshal(record{Header: Header{APIVersion: "example.widget/v1alpha1", Kind: "Widget"}, Status: "ok"})
	s.Require().NoError(err)
	s.JSONEq(`{"api_version":"example.widget/v1alpha1","kind":"Widget","status":"ok"}`, string(data))
}

func (s *DocumentSuite) TestUnmetNilWhenAllKnown() {
	m := Meta{Annotations: map[string]string{"example.widget/requires": "a"}}
	s.Nil(m.Unmet("example.widget", []Feature{"a"}))
}
