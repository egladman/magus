package jobs

import (
	"fmt"

	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/types"
)

// JudgeAPIVersion stamps every line of the judge record.
const JudgeAPIVersion types.APIVersion = "magus.judge/v1alpha1"

// judge is the build accepted to judge leased calls of rows whose authority is the commit
// Authority. Path is outside every checkout. Inputs hashes the vouched inputs it was built
// from. Recorded is unix seconds.
type judge struct {
	Authority string `json:"authority"`
	Binary    string `json:"binary"`
	Path      string `json:"path"`
	Inputs    string `json:"inputs"`
	Recorded  int64  `json:"recorded"`

	unknown map[string]json.RawMessage
}

type judgeWire struct {
	APIVersion types.APIVersion `json:"api_version"`
	Authority  string           `json:"authority"`
	Binary     string           `json:"binary"`
	Path       string           `json:"path"`
	Inputs     string           `json:"inputs"`
	Recorded   int64            `json:"recorded"`
}

// MarshalJSON writes j as one judge record line, with the members it kept.
func (j judge) MarshalJSON() ([]byte, error) {
	return json.MarshalWithUnknown(judgeWire{
		APIVersion: JudgeAPIVersion, Authority: j.Authority, Binary: j.Binary, Path: j.Path, Inputs: j.Inputs, Recorded: j.Recorded,
	}, j.unknown)
}

// UnmarshalJSON reads one judge record line, refusing another api_version and keeping
// the members it does not declare.
func (j *judge) UnmarshalJSON(data []byte) error {
	var w judgeWire
	unknown, err := json.UnmarshalWithUnknown(data, &w)
	if err != nil {
		return err
	}
	if w.APIVersion != JudgeAPIVersion {
		return fmt.Errorf("jobs: a judge record line is %q, not %s", w.APIVersion, JudgeAPIVersion)
	}
	*j = judge{Authority: w.Authority, Binary: w.Binary, Path: w.Path, Inputs: w.Inputs, Recorded: w.Recorded, unknown: unknown}
	return nil
}
