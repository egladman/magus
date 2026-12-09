package buzzgen

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type FilesSuite struct{ lowering }

func TestFiles(t *testing.T) { suite.Run(t, new(FilesSuite)) }

func (s *FilesSuite) TestOsRefuses() {
	s.refuses("import \"os\"\n\nfunc F() string { return os.Getenv(\"HOME\") }", libraryGap("os"), "os.Getenv")
}
