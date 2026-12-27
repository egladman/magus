package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"

	"github.com/egladman/magus/internal/file"
	"github.com/egladman/magus/internal/log/attr"
	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/codec/json/lines"
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/types"
)

// JudgeAPIVersion stamps every line of the judge record.
const JudgeAPIVersion types.APIVersion = "magus.judge/v1alpha1"

// judgesName is the judge record beside the job store, so every checkout of the
// repository reads one.
const judgesName = "judges.jsonl"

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

func (s *Store) judges() (file.JSONL[judge], error) {
	if s.err != nil {
		return file.JSONL[judge]{}, s.err
	}
	return file.NewJSONL(lines.Config[judge]{
		Log:  slog.With(attr.Component("magus")),
		Path: filepath.Join(filepath.Dir(s.path), judgesName),
		Perm: 0o644,
		Key:  func(j judge) string { return j.Authority },
	})
}

// acceptedBuild is the judge recorded for authority. The commit is the key, so a patch digest
// on authority is ignored. ok is false when none is recorded. A record that cannot be
// read is an error, never an empty answer.
func (s *Store) acceptedBuild(_ context.Context, authority string) (judge, bool, error) {
	rev, _ := types.ParseCheckpointToken(authority)
	if rev == "" {
		return judge{}, false, errors.New("jobs: no authority to look its judge up for")
	}
	record, err := s.judges()
	if err != nil {
		return judge{}, false, err
	}
	judges, err := record.Load()
	if err != nil {
		return judge{}, false, err
	}
	for i := len(judges) - 1; i >= 0; i-- {
		if judges[i].Authority == rev {
			return judges[i], true, nil
		}
	}
	return judge{}, false, nil
}

// recordJudge records the vouched build that judges row's authority and returns it.
//
// Recording is not built, so every row is refused with [types.BinaryUnvouched].
func (s *Store) recordJudge(_ context.Context, row job.Job) (judge, error) {
	if s.err != nil {
		return judge{}, s.err
	}
	rev, _ := types.ParseCheckpointToken(row.Authority)
	if rev == "" {
		return judge{}, fmt.Errorf("jobs: %s records no authority, so no build can judge it", row.ID)
	}
	return judge{}, types.DiagnosticErrorf(types.BinaryUnvouched,
		"no accepted build is recorded for %s: recording one is not built", ShortRevision(rev))
}
