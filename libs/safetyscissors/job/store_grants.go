package job

import (
	"context"
	"errors"
	"slices"
)

// ConsumeGrant spends a live grant once across concurrent callers.
func (s *Store) ConsumeGrant(ctx context.Context, row Job, rule string) (bool, error) {
	if err := s.needWriter("ConsumeGrant"); err != nil {
		return false, err
	}
	if s.Actor().Bound() {
		return false, s.wrap(&GrantRefusedError{Lease: s.Actor().Lease})
	}
	log, err := s.grantsLog()
	if err != nil {
		return false, err
	}
	var spent bool
	err = s.writeLog(ctx, func(rows Rows) error {
		i := slices.IndexFunc(rows.Jobs, func(r Job) bool { return r.ID == row.ID })
		if i < 0 || !rows.Jobs[i].State.Live() {
			return nil
		}
		tries, err := s.Attempts(ctx)
		if err != nil {
			return err
		}
		var decodeErr error
		err = log.Update(ctx, func(records []grantRecord) []grantRecord {
			for _, r := range slices.Backward(records) {
				if r.Job != row.ID || r.Rule != rule {
					continue
				}
				g, err := r.grant(s.creds)
				decodeErr = err
				if err != nil || !g.Lowers(row, NewAttempts(tries).LiveN(row.ID), s.Now().Unix()) {
					return nil
				}
				g.Revoked = true
				spent = true
				return []grantRecord{recordGrant(g)}
			}
			return nil
		})
		return s.wrap(errors.Join(err, decodeErr))
	})
	if err != nil {
		return false, err
	}
	return spent, nil
}
