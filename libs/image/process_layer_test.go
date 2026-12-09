package image

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"
)

type processLayerSuite struct{ suite.Suite }

func TestProcessLayer(t *testing.T) { suite.Run(t, new(processLayerSuite)) }

func (s *processLayerSuite) TestProcessLayerWritesAnOpaqueWhiteout() {
	history := createdBy([]string{"/bin/sh", "-c", "rm -rf /opt && mkdir /opt"}, nil)
	_, err := ProcessLayer(s.T().Context(), Index{}, []string{"/opt"}, strings.NewReader(""), history)
	var unbuilt *UnbuiltError
	s.Require().ErrorAs(err, &unbuilt)
	s.Equal("image.process-layer", unbuilt.Op)

	_, err = ProcessLayer(s.T().Context(), Index{}, []string{"opt/"}, strings.NewReader(""), history)
	s.Require().EqualError(err, `image.process-layer: changed[0] "opt/": want an absolute clean path`)
	_, err = ProcessLayer(s.T().Context(), Index{}, nil, nil, history)
	s.Require().EqualError(err, "image.process-layer: export is nil")
	_, err = ProcessLayer(s.T().Context(), Index{}, nil, strings.NewReader(""), "")
	s.Require().EqualError(err, "image.process-layer: createdBy is empty")
}

func (s *processLayerSuite) TestHistoryHoldsNoEnvValue() {
	got := createdBy(
		[]string{"/bin/bash", "-euo", "pipefail", "-c", "make install"},
		[]string{"TOKEN=hunter2", "PATH", "CC", "TOKEN"},
	)
	s.Equal(`magus container.layer env=CC,PATH,TOKEN -- /bin/bash -euo pipefail -c "make install"`, got)
	s.NotContains(got, "hunter2")
	s.Equal(`magus container.layer -- "" a`, createdBy([]string{"", "a"}, nil))
}
