package guard

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/suite"
)

type JobRecordReadSuite struct {
	suite.Suite
	// dir holds no job store and no workspace, so a refusal there rests on content alone.
	dir string
}

func TestJobRecordRead(t *testing.T) { suite.Run(t, new(JobRecordReadSuite)) }

func (s *JobRecordReadSuite) SetupTest() {
	s.dir = s.T().TempDir()
	s.write("rec.json", "{\n  \"api_version\": \"safetyscissors.job/v1alpha1\",\n  \"id\": \"a/b\",\n  \"instructions\": \"x\"\n}\n")
	s.write("plain.json", `{"name": "x", "id": "y"}`)
	s.write("result.json", `{"api_version": "safetyscissors.job-result/v1alpha1", "id": "a/b"}`)
	s.write("store.jsonl", `{"api_version":"safetyscissors.job/v1alpha1","kind":"JobList"}`+"\n"+`{"id":"a/b","state":"running"}`+"\n")
}

func (s *JobRecordReadSuite) write(name, content string) {
	s.Require().NoError(os.WriteFile(filepath.Join(s.dir, name), []byte(content), 0o644))
}

func (s *JobRecordReadSuite) judge(line string) ShellVerdict {
	deps := strict(testDependencies())
	deps.callDir = s.dir
	return Evaluate(s.T().Context(), deps, line)
}

func (s *JobRecordReadSuite) TestAReaderOverARecordIsRefusedWithTheRoute() {
	abs := filepath.Join(s.dir, "rec.json")
	for _, line := range []string{"jq . rec.json", "cat rec.json", "head -n 5 rec.json", "jq .id < rec.json", "grep instructions rec.json", "cat " + abs} {
		v := s.judge(line)
		s.Equal(denyRuleJobRecordRead, v.Rule.Name, line)
		s.Contains(v.Deny, "describe job --stdin < ", line)
		s.Contains(v.Deny, "rec.json`", line)
	}
}

func (s *JobRecordReadSuite) TestATransformDoesNotPrintTheRecord() {
 for _, line := range []string{"jq . rec.json > out.json", "jq . rec.json | magus job fork --stdin --dry-run"} {
  s.NotEqual(denyRuleJobRecordRead, s.judge(line).Rule.Name, line)
 }
 for _, line := range []string{"jq . rec.json", "jq . rec.json | less"} {
  v := s.judge(line)
  s.Equal(denyRuleJobRecordRead, v.Rule.Name, line)
  s.Contains(v.Deny, "is a job record;", line)
 }
}

func (s *JobRecordReadSuite) TestAnotherJSONFileOrAStorePasses() {
	for _, line := range []string{"jq . plain.json", "cat plain.json", "cat result.json", "cat store.jsonl", "jq . missing.json"} {
		s.NotEqual(denyRuleJobRecordRead, s.judge(line).Rule.Name, line)
	}
}
