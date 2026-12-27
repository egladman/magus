package jobs

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"slices"
	"strings"

	"github.com/egladman/magus/internal/ci/forecast"
	"github.com/egladman/magus/internal/ci/volatility"
	"github.com/egladman/magus/internal/config"
	"github.com/egladman/magus/internal/config/gen/env"
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/tier"
	"github.com/egladman/magus/types"
)

// newJobOutcome is row's terminal record, kept in the history file after the row expires.
// ended is Unix milliseconds.
//
// The row carries no token count or cost; [Store.endedOutcome] prices them from the
// holder's trail. ChecksRun counts the runs the row kept evidence of: its own check's and one per
// postcondition. Retry classifies the attempt from the row alone: an outcome is recorded under the
// store's lock, where the trail's denials are not read. tries are the store's.
func newJobOutcome(row job.Job, tries job.Attempts, ended int64) types.JobOutcome {
	out := types.JobOutcome{
		Job:          row.ID,
		Kind:         row.Kind(),
		Evidence:     jobEvidence(row),
		Model:        row.Agent.RequestedModel().String(),
		WriteFiles:   writeFileCount(row.Paths.Write),
		State:        row.State,
		ChecksRun:    len(row.PostconditionAttempts),
		Ended:        ended,
		ReworkRounds: row.ReworkRounds,
		Widenings:    row.Widenings,
		Attempt:      tries.LiveN(row.ID),
		Retry:        foldAttempt(row, tries.Live(row.ID), tries.Prior(row.ID), nil, false, ended/1000).Status.Retry.Change,
		Parent:       row.Parent,
		Unattributed: len(row.Unattributed),
	}
	if row.Attempt != nil {
		out.ChecksRun++
	}
	if t := row.ModelTier; t != nil {
		out.ModelTier, out.Skills, out.Source, out.Reason, out.Site = t.Name, t.Skills, t.Source, t.Reason, t.Site
		out.Model = cmp.Or(t.Model, out.Model)
	}
	if row.Created > 0 {
		out.DurationMs = max(ended-row.Created*1000, 0)
	}
	return out
}

// ModelTierRecords folds outcomes into one record per (tier, kind, evidence), ordered by
// rank, name, kind and evidence. A tier set does not declare, since its declaration
// changed, keeps its record at rank -1 and sorts last; a nil set ranks every tier -1.
// An outcome that ran at no tier, or whose state is not terminal, is not counted.
//
// PassLower is the Wilson lower bound of the pass rate, the same bound volatility scores
// flakiness with. ForksPerID is jobs per distinct job id: above 1, a person re-forked an id
// after it failed. The other per-job figures are means, except MedianTokens.
func ModelTierRecords(outcomes []types.JobOutcome, set *tier.Set) []types.ModelTierRecord {
	type key struct {
		tier     string
		kind     job.Kind
		evidence types.JobEvidence
	}
	type fold struct {
		rec                    types.ModelTierRecord
		ids                    map[string]struct{}
		checks, rework, widens int
		costs                  []float64
		tokens                 []int64
	}
	groups := map[key]*fold{}
	for _, o := range outcomes {
		if o.ModelTier == "" || !o.State.Terminal() {
			continue
		}
		k := key{o.ModelTier, o.Kind, o.Evidence}
		f := groups[k]
		if f == nil {
			f = &fold{rec: types.ModelTierRecord{Rank: -1, ModelTier: o.ModelTier, Kind: o.Kind, Evidence: o.Evidence}, ids: map[string]struct{}{}}
			if set != nil {
				if t, err := set.Parse(o.ModelTier); err == nil {
					f.rec.Rank = t.Rank()
				}
			}
			groups[k] = f
		}
		f.rec.Jobs++
		switch o.State {
		case job.StatePass:
			f.rec.Pass++
		case job.StateFail:
			f.rec.Fail++
		case job.StateDeclared, job.StateExited, job.StateNoReturn, job.StateRunning:
			f.rec.NoReturn++
		}
		// An outcome recorded before attempts were numbered was a first attempt.
		if o.Attempt <= 1 {
			f.rec.FirstAttempts++
			if o.State == job.StatePass {
				f.rec.FirstPass++
			}
		}
		if o.Retry != job.RetryAsIs {
			f.rec.NotRetryable++
		}
		f.ids[o.Job] = struct{}{}
		f.checks += o.ChecksRun
		f.rework += o.ReworkRounds
		f.widens += o.Widenings
		if o.CostUSD != nil {
			f.costs = append(f.costs, *o.CostUSD)
		}
		if o.Tokens != nil {
			f.tokens = append(f.tokens, *o.Tokens)
		}
	}
	out := make([]types.ModelTierRecord, 0, len(groups))
	for _, f := range groups {
		n := float64(f.rec.Jobs)
		f.rec.PassLower = volatility.WilsonLower(f.rec.Pass, f.rec.Jobs)
		f.rec.FirstPassLower = volatility.WilsonLower(f.rec.FirstPass, f.rec.FirstAttempts)
		f.rec.ChecksPerJob = float64(f.checks) / n
		f.rec.ForksPerID = n / float64(len(f.ids))
		f.rec.ReworkPerJob = float64(f.rework) / n
		f.rec.WideningsPerJob = float64(f.widens) / n
		// A figure some outcomes lack is unknown for the group: a mean over the ones that
		// carry it would read as the group's.
		if len(f.costs) == f.rec.Jobs {
			sum := 0.0
			for _, c := range f.costs {
				sum += c
			}
			mean := sum / n
			f.rec.MeanCostUSD = &mean
		}
		if len(f.tokens) == f.rec.Jobs {
			mid := median(f.tokens)
			f.rec.MedianTokens = &mid
		}
		out = append(out, f.rec)
	}
	declaredFirst := func(rank int) int {
		if rank < 0 {
			return math.MaxInt
		}
		return rank
	}
	slices.SortFunc(out, func(a, b types.ModelTierRecord) int {
		return cmp.Or(
			cmp.Compare(declaredFirst(a.Rank), declaredFirst(b.Rank)),
			cmp.Compare(a.ModelTier, b.ModelTier),
			cmp.Compare(a.Kind, b.Kind),
			cmp.Compare(a.Evidence, b.Evidence),
		)
	})
	return out
}

func median(xs []int64) int64 {
	if len(xs) == 0 {
		return 0
	}
	slices.Sort(xs)
	mid := len(xs) / 2
	if len(xs)%2 == 1 {
		return xs[mid]
	}
	return (xs[mid-1] + xs[mid]) / 2
}

// historyPath is the history file in effect for the workspace: the user-global, workspace
// and environment tiers merged, as every command that writes the history resolves it.
func (s *Store) historyPath() (string, error) {
	cfg, err := config.LoadWithRoot("", s.root)
	if err == nil {
		err = env.ApplyEnv(&cfg, os.Getenv)
	}
	if err != nil {
		return "", fmt.Errorf("jobs: read history_path for the recorded job outcomes: %w", err)
	}
	return cfg.HistoryPath, nil
}

// endings are the rows one write ends, held until the write lands so their outcomes are
// recorded together. Every door that ends a row (a write, the sweep, Prune, EndSession)
// holds them here, so an outcome is recorded the same way whoever ended the job.
type endings struct {
	path  string
	store *Store
	held  []heldOutcome
}

// heldOutcome is one held row and what the write knew of it that the row does not carry:
// the attempt its parent was on, and the trail its holder's calls were recorded in, empty
// when that cannot be placed.
type heldOutcome struct {
	row           job.Job
	parentAttempt int
	trail         string
	tries         job.Attempts
}

// hold keeps row's outcome, row having just ended, plan being the rows the write holds.
// The history file is resolved here, inside the write, so a config that does not read
// fails the write rather than losing the outcome after it. A dry run writes nothing, a
// store with no checkout has no workspace to name, and a row that ran at no tier has
// nothing the lens could rank, so none holds one.
func (e *endings) hold(ctx context.Context, s *Store, plan []job.Job, row job.Job) error {
	if s.dryRun || s.root == "" || row.ModelTier == nil {
		return nil
	}
	if e.path == "" {
		path, err := s.historyPath()
		if err != nil || path == "" {
			return err
		}
		e.path = path
	}
	all, err := s.Attempts(ctx)
	if err != nil {
		return err
	}
	held := heldOutcome{row: row.Clone(), tries: job.NewAttempts(all)}
	if i := slices.IndexFunc(plan, func(r job.Job) bool { return r.ID == row.Parent }); row.Parent != "" && i >= 0 {
		held.parentAttempt = held.tries.LiveN(row.Parent)
	}
	// A trail that cannot be placed leaves the work profile unknown; it fails nothing.
	held.trail, _ = s.holderTrail(row.CheckoutRoot)
	e.store = s
	e.held = append(e.held, held)
	return nil
}

// record appends the held outcomes to the history file through [forecast.UpdateHistory],
// which rewrites the file under its cross-process lock without erasing what another
// workspace recorded meanwhile. ended is Unix milliseconds.
//
// It runs after the store's lock is released, since folding each holder's trail and
// resolving its projects read outside the job file, and before the trail rotates the
// attempt away.
func (e endings) record(ctx context.Context, ended int64) error {
	if len(e.held) == 0 {
		return nil
	}
	ids := make([]string, len(e.held))
	outcomes := make([]types.JobOutcome, len(e.held))
	for i, h := range e.held {
		ids[i] = h.row.ID
		outcomes[i] = e.store.endedOutcome(ctx, h, ended)
	}
	if err := forecast.UpdateHistory(ctx, e.path, func(h *forecast.History) error {
		for _, o := range outcomes {
			h.RecordJob(o)
		}
		return nil
	}); err != nil {
		return fmt.Errorf("jobs: record the outcome of %s: %w", strings.Join(ids, ", "), err)
	}
	return nil
}

// endedOutcome is h's outcome with what only the workspace and the trail can add. Projects
// that do not resolve stay nil, which the grouping lens counts as unclassified.
func (s *Store) endedOutcome(ctx context.Context, h heldOutcome, ended int64) types.JobOutcome {
	out := newJobOutcome(h.row, h.tries, ended)
	out.ParentAttempt = h.parentAttempt
	if s.owners != nil && len(h.row.Paths.Write) > 0 {
		if projects, err := s.writeProjects(ctx, h.row); err == nil {
			out.Projects = projects
		}
	}
	if root := cmp.Or(h.row.CheckoutRoot, s.root); root != "" {
		out.ScopeBytes = measureScope(root, h.row).bytes
	}
	work, calls := attemptWork(ctx, h.trail, h.row.ID, job.AttemptStart(h.row, h.tries))
	out.Work = work
	out.Tokens, out.CostUSD = s.priceAttempt(work, calls)
	return out
}

// priceAttempt is the context an attempt's calls read and its cache-read price, both nil
// when unknown: no model table, a call that reported no context size, or a price the
// table would have to guess.
func (s *Store) priceAttempt(work *types.JobWork, calls []types.AgentFacts) (*int64, *float64) {
	if s.priceContext == nil || work == nil || work.ContextTokens == nil {
		return nil, nil
	}
	tokens, usd, ok := s.priceContext(calls)
	if !ok {
		return nil, nil
	}
	return &tokens, &usd
}

// assignModelTierWithHistory is [Store.assignModelTier] with the recorded outcomes in the
// matrix's request. They are read only when a matrix runs, since nothing else reads them.
func (s *Store) assignModelTierWithHistory(ctx context.Context, row job.Job, plan []job.Job) (tier.Assignment, error) {
	if s.modelTierMatrix == nil {
		return s.assignModelTier(ctx, row, plan)
	}
	matrix := s.modelTierMatrix
	withHistory := &Store{storeConfig: storeConfig{modelTiers: s.modelTiers, owners: s.owners}}
	withHistory.modelTierMatrix = func(ctx context.Context, req types.ModelTierRequest) (*tier.Assignment, error) {
		records, err := s.tierHistory(ctx)
		if err != nil {
			return nil, err
		}
		req.History = records
		return matrix(ctx, req)
	}
	return withHistory.assignModelTier(ctx, row, plan)
}

// tierHistory is the model-tier records of the outcomes the workspace's history file holds.
func (s *Store) tierHistory(ctx context.Context) ([]types.ModelTierRecord, error) {
	outcomes, err := s.jobHistory(ctx)
	if err != nil {
		return nil, err
	}
	return ModelTierRecords(outcomes, s.modelTiers), nil
}

// jobHistory is the outcomes the workspace's history file holds, none for a store with no
// checkout or a workspace with no history file.
func (s *Store) jobHistory(ctx context.Context) ([]types.JobOutcome, error) {
	if s.root == "" {
		return nil, nil
	}
	path, err := s.historyPath()
	if err != nil || path == "" {
		return nil, err
	}
	var h forecast.History
	if err := h.Load(ctx, path); err != nil {
		return nil, fmt.Errorf("jobs: %w", err)
	}
	return h.Jobs, nil
}

// errNoSuchJob is how an observation's apply declines a row that is not there without
// inventing a lease nobody declared.
var errNoSuchJob = errors.New("jobs: no such lease")

// RecordRework counts one more rework round on job id: its holder handed back and was sent
// more work. An observation, like [job.Store.RecordUnattributedWrite]: the guard noting what a
// message did is not the row's holder declaring anything. A missing row is not an error,
// since the job may have been removed between the message and this call.
func (s *Store) RecordRework(ctx context.Context, id string) error {
	_, err := s.Mutate(ctx, id, job.AsObservation, func(cur *job.Job, exists bool, _ int64) error {
		if !exists {
			return fmt.Errorf("jobs: no such lease %q: %w", id, errNoSuchJob)
		}
		cur.ReworkRounds++
		return nil
	})
	if errors.Is(err, errNoSuchJob) {
		return nil
	}
	return err
}
