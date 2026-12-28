package jobs

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"go/format"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/egladman/magus/internal/file"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/recorder"
	"github.com/egladman/magus/internal/sessions"
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/session"
	"github.com/egladman/magus/types"
)

// endSource is the attention source of the request an end files for a person to confirm
// it takes down live descendants that hold work.
const endSource = "job/end"

// asideSource is the attention source of the request a person disposes to let a stated
// reason forget work no base holds.
const asideSource = "job/left-unmerged"

// confirmSetAside is nil once each record stating left_unmerged names a row a base
// holds, or a person set it aside. Only an unbound caller at a terminal counts as
// the person; the guard refuses an agent's such apply too.
func (s *Store) confirmSetAside(ctx context.Context, rows []job.Job, records []job.Declaration) error {
	asked := map[string]string{}
	for _, rec := range records {
		if rec.LeftUnmerged != "" {
			asked[rec.ID] = rec.LeftUnmerged
		}
	}
	if len(asked) == 0 {
		return nil
	}
	placed, _, err := placements(ctx, s.root, rows, OpenChanges{}, s.now())
	if err != nil {
		return fmt.Errorf("setting work aside needs where that work stands, which does not read: %w", err)
	}
	var errs []error
	for _, p := range placed {
		if reason := asked[p.Job]; reason != "" && p.Place != placeMain && p.Place != placeProposed {
			errs = append(errs, s.confirmAside(ctx, p, reason))
		}
	}
	return errors.Join(errs...)
}

// confirmAside is [Store.confirmSetAside] for one placed row. The request is keyed by
// the row and its head, so each attempt at one disposal lands on one request.
func (s *Store) confirmAside(ctx context.Context, p workPlace, reason string) error {
	where := p.Head
	if where == "" {
		where = "no recorded head"
	}
	dir, err := sessions.Dir(s.root)
	if err != nil {
		return fmt.Errorf("jobs: setting %s aside forgets work only a person may drop, and the attention queue that asks one cannot be placed: %w", p.Job, err)
	}
	open := sessions.AttentionOpen{
		Outcome:  string(types.OutcomePermission),
		Severity: string(types.SeverityWarning),
		Source:   asideSource,
		Where:    p.Job,
		Lease:    s.Actor().Lease,
		Message: fmt.Sprintf("setting %s aside forgets its work at %s, which reads %s and no base holds; a person runs the same apply (`%s`), which disposes this request",
			p.Job, where, p.Place, hint.JobApply.With("--stdin")),
	}
	id := sessions.RequestID(asideSource, open)
	fold, err := session.ReadAll(ctx, dir)
	if err != nil {
		return fmt.Errorf("jobs: setting %s aside needs a person's confirmation, which cannot be read: %w", p.Job, err)
	}
	if slices.ContainsFunc(sessions.Attention(fold), func(r sessions.AttentionRequest) bool { return r.ID == id && r.Disposed }) {
		return nil
	}
	if s.dryRun {
		return nil
	}
	start := session.InvocationStart{Origin: recorder.LocalOrigin(ctx), Workspace: s.root}
	if _, _, err := sessions.OpenRequest(ctx, dir, asideSource, open, start); err != nil {
		return fmt.Errorf("jobs: setting %s aside needs a person's confirmation, and the request for one cannot be filed: %w", p.Job, err)
	}
	if s.Actor().Bound() || s.personAtTerminal == nil || !s.personAtTerminal() {
		return fmt.Errorf("jobs: %s's work at %s reads %s, so setting it aside forgets it: a person runs the same apply (`%s`), which disposes attention request %s and an agent may not",
			p.Job, where, p.Place, hint.JobApply.With("--stdin"), id)
	}
	if _, err := sessions.DisposeRequest(ctx, dir, id, reason, start); err != nil {
		return fmt.Errorf("jobs: setting %s aside could not dispose attention request %s: %w", p.Job, id, err)
	}
	return nil
}

// WrittenPaths reports which of paths, relative to the checkout at root, the workspace
// there declares as a target's output or that magus maintains itself: the `magus
// describe file` roles output and maintained. Ending a job restores those before judging
// whether its checkout holds work. The caller supplies it because loading a workspace
// lives above this package.
type WrittenPaths func(ctx context.Context, root string, paths []string) ([]string, error)

// descendant is a live row below one an end names, with the work it holds.
type descendant struct {
	row job.Job
	// uncommitted are the paths inside its write paths that its checkout has not committed.
	uncommitted []string
	// unread is why its checkout's status could not be read, "" when it was.
	unread string
}

// describeDescendant reads the work row holds in its checkout. A row nobody took has no
// checkout and holds none.
func describeDescendant(ctx context.Context, row job.Job) descendant {
	d := descendant{row: row}
	if where := heldCheckout(row); where != "" {
		d.uncommitted, d.unread = uncommitted(ctx, where, row)
	}
	return d
}

// holdsWork reports whether ending d would discard work only a person may discard. A
// status that cannot be read counts: nothing shows the checkout is clean.
func (d descendant) holdsWork() bool {
	return len(d.uncommitted) > 0 || d.unread != "" || runningCheck(d.row) != ""
}

func (d descendant) String() string {
	row := d.row
	where := "never taken"
	if at := heldCheckout(row); at != "" {
		where = "held in " + at
	}
	holder := "session"
	if row.ServerRun() {
		holder = "server"
	}
	s := fmt.Sprintf("%s (%s, %s holder, %s)", row.ID, row.State, holder, where)
	var work []string
	if n := len(d.uncommitted); n > 0 {
		work = append(work, fmt.Sprintf("%d uncommitted path(s) in its write paths, first %s", n, d.uncommitted[0]))
	}
	if d.unread != "" {
		work = append(work, d.unread)
	}
	if inv := runningCheck(row); inv != "" {
		work = append(work, "its check is still running as invocation "+inv)
	}
	if len(work) == 0 {
		return s
	}
	return fmt.Sprintf("%s: %s", s, strings.Join(work, "; "))
}

// heldCheckout is the checkout row's holder works in: the one its fork made, else the one
// it was taken in, "" when nobody took it.
func heldCheckout(row job.Job) string {
	if row.Worktree.Standing() {
		return row.Worktree.Root
	}
	return row.CheckoutRoot
}

// runningCheck is the invocation of row's run that started and has not ended, "" for none.
func runningCheck(row job.Job) string {
	if r := row.LastRun; r != nil && r.Invocation != "" && r.Ended == 0 {
		return r.Invocation
	}
	return ""
}

// uncommitted are the paths inside row's write paths that the checkout at root holds
// uncommitted, and why its status could not be read when it could not. A directory no
// version control answers in holds nothing to commit.
func uncommitted(ctx context.Context, root string, row job.Job) ([]string, string) {
	drv, _ := resolveDriver(ctx, root)
	if drv == nil {
		return nil, ""
	}
	if _, err := drv.Root(ctx, root); err != nil {
		return nil, ""
	}
	dirty, err := drv.DirtyFiles(ctx, root, nil)
	if err != nil {
		return nil, fmt.Sprintf("the status of its checkout cannot be read: %s", err.Error())
	}
	return slices.DeleteFunc(dirty, func(p string) bool {
		return !slices.ContainsFunc(row.Paths.Write, func(w string) bool { return job.Covers(w, p) })
	}), ""
}

// liveBelow are the live rows under id. With result, the end keeps id live, so only the
// rows still editing hold it; without one, id ends and every live row under it ends with it.
func liveBelow(rows []job.Job, id string, result bool) []job.Job {
	return slices.DeleteFunc(job.Descendants(rows, id), func(r job.Job) bool {
		if result {
			return !r.State.Editing()
		}
		return !r.State.Live()
	})
}

// refuseLiveDescendants refuses ending id while live rows below it would end unseen, or,
// when result is set, while rows below it are still working.
func refuseLiveDescendants(ctx context.Context, rows []job.Job, id string, result bool) error {
	live := liveBelow(rows, id, result)
	if len(live) == 0 {
		return nil
	}
	descs := make([]descendant, len(live))
	for i, r := range live {
		descs[i] = describeDescendant(ctx, r)
	}
	if result {
		return fmt.Errorf("jobs: %s's result is refused: %d job(s) below it are still working: %s: collect each with `%s` or end it with `%s`, then file the result",
			id, len(descs), joinDescendants(descs), hint.JobReap.With("<id>"), hint.JobExit.With("<id>"))
	}
	return unnamedError(id, descs)
}

// unnamedError refuses ending id, which would end the live rows in descs with it.
func unnamedError(id string, descs []descendant) error {
	ids := make([]string, 0, 1+len(descs))
	ids = append(ids, id)
	for _, d := range descs {
		ids = append(ids, d.row.ID)
	}
	return fmt.Errorf("jobs: ending %s would end %d live job(s) below it: %s: name each to end it too: `%s`",
		id, len(descs), joinDescendants(descs), hint.JobExit.With(ids...))
}

func joinDescendants(descs []descendant) string {
	parts := make([]string, len(descs))
	for i, d := range descs {
		parts[i] = d.String()
	}
	return strings.Join(parts, "; ")
}

// endPlace is where the work of a row ended for its holder stands, as the end records it.
type endPlace struct {
	landed bool
	// where completes the row's end_reason.
	where string
}

func (p endPlace) reason(ended string) string {
	return fmt.Sprintf("%s; %s", ended, p.where)
}

// placeEnds places the work of each of ids ending for its holder ([Store.placesEnd]) and
// returns what each end records. Work left waiting, or whose place does not read, is
// refused instead.
func (s *Store) placeEnds(ctx context.Context, rows []job.Job, ids []string, open OpenChanges) (map[string]endPlace, map[string]error) {
	places, refused := map[string]endPlace{}, map[string]error{}
	var work []job.Job
	for _, id := range ids {
		i := slices.IndexFunc(rows, func(r job.Job) bool { return r.ID == id })
		if i < 0 || !s.placesEnd(rows[i]) {
			continue
		}
		row := rows[i].Clone()
		if carrier := liveCarrier(rows, id); carrier != "" {
			places[id] = endPlace{where: fmt.Sprintf("live job %s integrates its work", carrier)}
			continue
		}
		if row.Head == "" && row.State.Live() {
			row.Head, row.HeadUnread = exitHead(ctx, row)
			if row.Head == "" && row.HeadUnread == "" {
				continue
			}
		}
		if row.Head != "" && row.Head == checkpointRevision(row.Checkpoint) {
			continue
		}
		work = append(work, row)
	}
	if len(work) == 0 {
		return places, refused
	}
	// The other waiting rows are placed too: one of them may carry this work.
	placing := slices.DeleteFunc(placedRows(rows, s.root), func(r job.Job) bool { return slices.Contains(ids, r.ID) })
	placing = append(placing, work...)
	driver, why := resolveDriver(ctx, s.root)
	var placed []workPlace
	err := errors.New(why)
	if driver != nil {
		placed, _, err = placeWith(ctx, driver, s.root, placing, nil, open, s.now())
	}
	if err != nil {
		for _, row := range work {
			refused[row.ID] = waitingError(row.ID, "where its work stands does not read: "+err.Error())
		}
		return places, refused
	}
	names := map[string]string{}
	for _, p := range placed {
		names[p.Head] = p.Name()
	}
	for _, p := range placed {
		if !slices.ContainsFunc(work, func(r job.Job) bool { return r.ID == p.Job }) {
			continue
		}
		head := p.Head[:min(len(p.Head), 12)]
		switch {
		case p.Place == placeMain:
			places[p.Job] = endPlace{landed: true, where: fmt.Sprintf("a base holds its head %s, so its work landed", head)}
		case p.Place == placeProposed:
			places[p.Job] = endPlace{where: fmt.Sprintf("open change #%s carries its head %s", p.Change, head)}
		case p.Waiting() && p.CarriedBy != "":
			places[p.Job] = endPlace{where: fmt.Sprintf("the waiting work at %s carries its head %s", cmp.Or(names[p.CarriedBy], p.CarriedBy), head)}
		case p.Place == placeUnread:
			refused[p.Job] = waitingError(p.Job, "where its work stands does not read: "+p.Why)
		default:
			refused[p.Job] = waitingError(p.Job, fmt.Sprintf("its work at %s reads %s, %d commit(s) no base holds and nothing carries", p.Name(), p.Place, p.Commits))
		}
	}
	return places, refused
}

// placesEnd reports whether ending row places its work first: a row someone else holds,
// that wrote, and whose work is neither landed nor set aside.
func (s *Store) placesEnd(row job.Job) bool {
	wrote := row.Registered != 0 && !row.ReadOnly && row.Delivery != job.DeliveryFindings && !row.ServerRun()
	return wrote && !row.Landed && row.LeftUnmerged == "" && !s.endsOwnRow(row)
}

// liveCarrier is the live row that integrates id, "" for none.
func liveCarrier(rows []job.Job, id string) string {
	i := slices.IndexFunc(rows, func(r job.Job) bool { return r.ID != id && r.State.Live() && slices.Contains(r.Integrates, id) })
	if i < 0 {
		return ""
	}
	return rows[i].ID
}

// waitingError refuses ending id, naming both ways its work stops waiting.
func waitingError(id, what string) error {
	return fmt.Errorf("jobs: ending %s here leaves its work waiting with no reader: %s: merge it, or set it aside with `%s` and {\"api_version\":%q,\"id\":%q,\"left_unmerged\":\"<why, or superseded by <id>>\"}, then end it",
		id, what, hint.JobApply.With("--stdin"), job.APIVersion, id)
}

// recordEndPlace adds p to the end the store just recorded for row. The end write's hook
// sets end_reason and keeps landed as it was, so this is a second write.
func (s *Store) recordEndPlace(ctx context.Context, row job.Job, p endPlace) (job.Job, error) {
	row.Landed = row.Landed || p.landed
	row.EndReason = p.reason(row.EndReason)
	if s.dryRun {
		return row, nil
	}
	err := s.Rewrite(ctx, func(cur *job.Rows) error {
		i := slices.IndexFunc(cur.Jobs, func(r job.Job) bool { return r.ID == row.ID })
		if i < 0 {
			return fmt.Errorf("jobs: %s's row went before where its work stands was recorded", row.ID)
		}
		cur.Jobs[i].Landed, cur.Jobs[i].EndReason = row.Landed, row.EndReason
		row = cur.Jobs[i]
		return nil
	})
	return row, err
}

// RefuseWaitingRemoval refuses removing id's row while its work waits unread, as
// [Abandon] refuses ending it. open is the change list the work is placed against.
func (s *Store) RefuseWaitingRemoval(ctx context.Context, id string, open OpenChanges) error {
	rows, err := s.List(ctx, job.IncludingEnded())
	if err != nil {
		return err
	}
	_, refused := s.placeEnds(ctx, rows, []string{id}, open)
	return refused[id]
}

// Abandon ends each of ids as no_return, as [Exit] does with no result, every descendant
// before its ancestors, and returns the rows it ended, one `<id> already ended` line for
// each id that had already ended, and one error for each other id it did not end.
//
// A job whose live descendants are not all among ids is refused, naming each: ending it
// would end them unseen. Restating them in ids ends them too, unless one of them holds
// uncommitted work in its write paths or a running check. Then the end needs a person, who
// disposes the attention request the refusal names (the guard denies an agent that), and
// the same call proceeds afterwards.
func Abandon(ctx context.Context, store *Store, ids []string, open OpenChanges) ([]job.Job, []error, []error) {
	rows, err := store.List(ctx, job.IncludingEnded())
	if err != nil {
		return nil, nil, []error{err}
	}
	var unique []string
	for _, id := range ids {
		if !slices.Contains(unique, id) {
			unique = append(unique, id)
		}
	}
	ids = unique
	var refused []error
	blocked := map[string]bool{}
	var holding []descendant
	for _, id := range ids {
		var unnamed []descendant
		for _, r := range liveBelow(rows, id, false) {
			d := describeDescendant(ctx, r)
			switch {
			case !slices.Contains(ids, r.ID):
				unnamed = append(unnamed, d)
			case d.holdsWork() && !slices.ContainsFunc(holding, func(h descendant) bool { return h.row.ID == r.ID }):
				holding = append(holding, d)
			}
		}
		if len(unnamed) > 0 {
			refused = append(refused, unnamedError(id, unnamed))
			blocked[id] = true
		}
	}
	if len(holding) > 0 {
		if err := store.confirmEnd(ctx, ids, holding); err != nil {
			refused = append(refused, err)
			for _, d := range holding {
				blocked[d.row.ID] = true
				for _, a := range job.Ancestors(rows, d.row.ID) {
					blocked[a.ID] = blocked[a.ID] || slices.Contains(ids, a.ID)
				}
			}
		}
	}
	live := slices.DeleteFunc(slices.Clone(ids), func(id string) bool {
		return !slices.ContainsFunc(rows, func(r job.Job) bool { return r.ID == id && r.State.Live() })
	})
	places, unplaced := store.placeEnds(ctx, rows, live, open)
	for _, id := range live {
		if err := unplaced[id]; err != nil && !blocked[id] {
			refused = append(refused, err)
			blocked[id] = true
			for _, a := range job.Ancestors(rows, id) {
				blocked[a.ID] = blocked[a.ID] || slices.Contains(ids, a.ID)
			}
		}
	}
	order := slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return blocked[id] })
	slices.SortStableFunc(order, func(a, b string) int {
		return cmp.Compare(len(job.Ancestors(rows, b)), len(job.Ancestors(rows, a)))
	})
	var ended []job.Job
	var already []error
	for _, id := range order {
		stored, err := Exit(ctx, store, id, nil, nil)
		if over := (*alreadyEndedError)(nil); errors.As(err, &over) {
			already = append(already, over)
			continue
		}
		if err != nil {
			refused = append(refused, err)
			continue
		}
		if p, ok := places[id]; ok {
			placed, err := store.recordEndPlace(ctx, stored, p)
			if err != nil {
				refused = append(refused, fmt.Errorf("%s ended, and where its work stands was not recorded: %w", id, err))
			} else {
				stored = placed
			}
		}
		ended = append(ended, stored)
	}
	return ended, already, refused
}

// confirmEnd is nil once a person disposed the attention request asking to end ids, which
// takes down the descendants in holding and the work they hold. Until then it files that
// request and refuses. The request's identity is the ids alone, so every attempt at the
// same end lands on one request; a dry-run store files none.
func (s *Store) confirmEnd(ctx context.Context, ids []string, holding []descendant) error {
	ending := slices.Sorted(slices.Values(ids))
	held := make([]string, len(holding))
	var files []types.FileRef
	for i, d := range holding {
		held[i] = d.row.ID
		for _, p := range d.uncommitted {
			files = append(files, types.FileRef{Value: path.Join(heldCheckout(d.row), p)})
		}
	}
	slices.Sort(held)
	dir, err := sessions.Dir(s.root)
	if err != nil {
		return fmt.Errorf("jobs: ending %s takes down work only a person may discard, and the attention queue that asks one cannot be placed: %w", strings.Join(ending, " "), err)
	}
	open := sessions.AttentionOpen{
		Outcome:  string(types.OutcomePermission),
		Severity: string(types.SeverityWarning),
		Source:   endSource,
		Where:    strings.Join(ending, " "),
		Lease:    s.Actor().Lease,
		Files:    files,
		Message: fmt.Sprintf("ending %s also ends %s, which hold uncommitted work or a running check; a person disposes this request (`%s`) to confirm, and the same end then proceeds",
			strings.Join(ending, " "), strings.Join(held, " "), hint.SessionAnswer.With("<request>", "<text>")),
	}
	id := sessions.RequestID(endSource, open)
	fold, err := session.ReadAll(ctx, dir)
	if err != nil {
		return fmt.Errorf("jobs: ending %s needs a person's confirmation, which cannot be read: %w", open.Where, err)
	}
	if slices.ContainsFunc(sessions.Attention(fold), func(r sessions.AttentionRequest) bool { return r.ID == id && r.Disposed }) {
		return nil
	}
	if !s.dryRun {
		if _, _, err := sessions.OpenRequest(ctx, dir, endSource, open, session.InvocationStart{Origin: recorder.LocalOrigin(ctx), Workspace: s.root}); err != nil {
			return fmt.Errorf("jobs: ending %s needs a person's confirmation, and the request for one cannot be filed: %w", open.Where, err)
		}
	}
	return fmt.Errorf("jobs: ending %s takes down work only a person may discard: %s: a person disposes attention request %s (`%s`), which an agent may not, then the same end proceeds",
		open.Where, joinDescendants(holding), id, hint.SessionAnswer.With(id, "<text>"))
}

// treeEndings are the rows of out that end only because an ancestor in out ends: neither
// the sweep nor prune ends them on their own as rows stand.
func (w *sweeper) treeEndings(rows []job.Job, out []Ending, window time.Duration) ([]job.Job, error) {
	flagged := job.List{Jobs: rows}.Flag(w.now, window)
	x := indexRows(rows)
	var taken []job.Job
	for _, e := range out {
		row := x.byID[e.ID]
		reason, err := w.reason(x, rows, row)
		if err != nil {
			return nil, err
		}
		if reason == "" && w.pruneReason(row, flagged, window) == "" {
			taken = append(taken, row)
		}
	}
	return taken, nil
}

// refuseTreeEndings refuses a prune that ends rows only because an ancestor ends, unless
// named holds each, and until a person confirms one holding work ([Store.confirmEnd]).
// Its command names each one's ending ancestor too, since names scope a prune.
func (s *Store) refuseTreeEndings(ctx context.Context, rows []job.Job, out []Ending, taken []job.Job, named []string) error {
	var unstated, holding []descendant
	for _, row := range taken {
		d := describeDescendant(ctx, row)
		switch {
		case !slices.Contains(named, row.ID):
			unstated = append(unstated, d)
		case d.holdsWork():
			holding = append(holding, d)
		}
	}
	if len(unstated) > 0 {
		ids := slices.Clone(named)
		for _, d := range unstated {
			ids = append(ids, endingRoot(rows, out, d.row), d.row.ID)
		}
		slices.Sort(ids)
		return fmt.Errorf("jobs: prune would end %d live job(s) only because an ancestor it ends does: %s: name each to end it too: `magus job prune %s`",
			len(unstated), joinDescendants(unstated), strings.Join(slices.Compact(ids), " "))
	}
	if len(holding) == 0 {
		return nil
	}
	return s.confirmEnd(ctx, named, holding)
}

// endingRoot is the topmost ancestor of row that out ends, whose name scopes a prune
// to row's tree.
func endingRoot(rows []job.Job, out []Ending, row job.Job) string {
	root := row.ID
	for _, a := range job.Ancestors(rows, row.ID) {
		if slices.ContainsFunc(out, func(e Ending) bool { return e.ID == a.ID }) {
			root = a.ID
		}
	}
	return root
}

// EndCheckouts removes the checkout each ended job's fork made once no live job uses it
// and removing it loses nothing; an adopted one records [adoptedKept]. With written, what
// magus wrote and gofmt-only Go changes count as no work. It returns the rows whose record
// changed, and stops with ctx's error once ctx ends.
func (s *Store) EndCheckouts(ctx context.Context, written WrittenPaths, ended ...string) ([]job.Job, error) {
	return s.endCheckouts(ctx, written, ended, false)
}

// EndNamedCheckouts is [Store.EndCheckouts] for the jobs in ended alone: ending some jobs
// restores and removes their checkouts and leaves every other ended row's as it stands.
// An ended maker's checkout one of them used is the exception: it goes once none is live.
func (s *Store) EndNamedCheckouts(ctx context.Context, written WrittenPaths, ended ...string) ([]job.Job, error) {
	return s.endCheckouts(ctx, written, ended, true)
}

func (s *Store) endCheckouts(ctx context.Context, written WrittenPaths, ended []string, onlyNamed bool) ([]job.Job, error) {
	rows, err := s.List(ctx, job.IncludingEnded())
	if err != nil {
		return nil, err
	}
	s.releaseEnded(rows)
	here, _ := filepath.Abs(s.root)
	var changed []job.Job
	for _, row := range untriedFirst(rows) {
		if err := ctx.Err(); err != nil {
			return changed, err
		}
		if !row.State.Terminal() || (onlyNamed && !slices.Contains(ended, row.ID) && !usedByAny(rows, ended, row)) {
			continue
		}
		wt := row.Worktree
		if !wt.Standing() {
			continue
		}
		kept := adoptedKept
		if wt.Made {
			// A fork may have re-forked this id or adopted its directory since rows was read.
			fresh, err := s.List(ctx, job.IncludingEnded())
			if err != nil {
				return changed, err
			}
			i := slices.IndexFunc(fresh, func(r job.Job) bool { return r.ID == row.ID })
			if i < 0 || !fresh[i].State.Terminal() || !fresh[i].Worktree.Standing() || !samePath(fresh[i].Worktree.Root, wt.Root) {
				continue
			}
			row, wt = fresh[i], fresh[i].Worktree
			kept = endCheckout(ctx, fresh, here, row, *wt, written)
			if err := ctx.Err(); err != nil && kept != "" {
				return changed, err
			}
		} else if maker, ok := checkoutMaker(rows, wt.Root); ok {
			kept = fmt.Sprintf("job %s's fork made it, so magus removes it once no live job uses it", maker.ID)
		}
		if kept != "" && kept == wt.Kept {
			continue
		}
		now := time.Now().Unix()
		stored, err := s.writeWorktree(context.WithoutCancel(ctx), row.ID, func(w *job.Worktree) {
			w.Kept = kept
			if kept == "" {
				w.Removed = now
			}
		})
		if err != nil {
			return changed, err
		}
		changed = append(changed, stored)
	}
	return changed, nil
}

// untriedFirst puts rows with no kept reason first. A pass its deadline cuts short then
// reaches them before the rows the last pass kept.
func untriedFirst(rows []job.Job) []job.Job {
	out := slices.Clone(rows)
	slices.SortStableFunc(out, func(a, b job.Job) int {
		return cmp.Compare(keptBefore(a), keptBefore(b))
	})
	return out
}

func keptBefore(row job.Job) int {
	if row.Worktree != nil && row.Worktree.Kept != "" {
		return 1
	}
	return 0
}

// releaseEnded drops every binding that still names an ended row. The guard
// releases one only when the holder ends its own row, so a row ended by
// anyone else kept refusing its caller's forks.
func (s *Store) releaseEnded(rows []job.Job) {
	ended := map[string]bool{}
	for _, row := range rows {
		if row.State.Terminal() {
			ended[row.ID] = true
		}
	}
	paths := []string{s.place().MarkerPath()}
	if s.err == nil && s.path != "" {
		dir := filepath.Join(filepath.Dir(s.path), agentRecordDir)
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			if !e.IsDir() && !strings.HasSuffix(e.Name(), ".sweep") {
				paths = append(paths, filepath.Join(dir, e.Name()))
			}
		}
	}
	for _, path := range paths {
		if id := readRecord(path); id != "" && ended[id] {
			dropRecord(path, Binding{Job: id})
		}
	}
}

// endCheckout removes wt, the checkout ended job row worked in, and returns "", or returns
// why it stays: this call runs in it, a live job uses it, or it holds work.
func endCheckout(ctx context.Context, rows []job.Job, here string, row job.Job, wt job.Worktree, written WrittenPaths) string {
	if here != "" && within(here, wt.Root) {
		return fmt.Sprintf("this call runs in it; `%s` from another checkout removes it", hint.JobReap.With(row.ID))
	}
	for _, other := range rows {
		if other.State.Live() && samePath(heldCheckout(other), wt.Root) {
			return fmt.Sprintf("job %s (%s) still uses it; it is removed once no live job does", other.ID, other.State)
		}
	}
	return removeWorktree(ctx, row.ID, wt, written)
}

// usedByAny reports whether row's fork made a standing checkout that a job in ended used.
// Their ending may free a checkout the maker kept for them.
func usedByAny(rows []job.Job, ended []string, row job.Job) bool {
	if !row.Worktree.Standing() || !row.Worktree.Made {
		return false
	}
	return slices.ContainsFunc(rows, func(other job.Job) bool {
		if other.ID == row.ID || !slices.Contains(ended, other.ID) {
			return false
		}
		return other.Worktree != nil && samePath(other.Worktree.Root, row.Worktree.Root) ||
			samePath(other.CheckoutRoot, row.Worktree.Root)
	})
}

// checkoutMaker is the row whose fork made the standing checkout at root, false for none.
func checkoutMaker(rows []job.Job, root string) (job.Job, bool) {
	i := slices.IndexFunc(rows, func(r job.Job) bool {
		return r.Worktree.Standing() && r.Worktree.Made && samePath(r.Worktree.Root, root)
	})
	if i < 0 {
		return job.Job{}, false
	}
	return rows[i], true
}

// adoptedKept is why a checkout the fork adopted stands after its job ends: whoever made
// it removes it.
const adoptedKept = "the fork adopted it rather than making it, so magus never removes it"

// restoreWritten returns each of dirty, paths in the checkout at root, that magus wrote to
// what the checkout's revision holds, deleting one the revision does not track, and
// returns the paths it restored. A path is magus's when written names it, or when it is a
// Go file whose change is only gofmt's.
func restoreWritten(ctx context.Context, drv types.VCSDriver, root string, dirty []string, written WrittenPaths) ([]string, error) {
	paths, err := written(ctx, root, slices.Clone(dirty))
	if err != nil {
		return nil, err
	}
	for _, p := range dirty {
		if !slices.Contains(paths, p) && formatOnly(ctx, drv, root, p) {
			paths = append(paths, p)
		}
	}
	var restored []string
	for _, p := range paths {
		full := filepath.Join(root, filepath.FromSlash(p))
		body, err := drv.ReadRevisionFile(ctx, root, "", p)
		if err != nil {
			tracked, terr := drv.TrackedFiles(ctx, root, []string{p})
			if terr != nil || len(tracked) > 0 {
				return restored, fmt.Errorf("%s: %w", p, errors.Join(err, terr))
			}
			if err := os.RemoveAll(full); err != nil {
				return restored, err
			}
			restored = append(restored, p)
			continue
		}
		mode := os.FileMode(0o644)
		if info, err := os.Stat(full); err == nil {
			mode = info.Mode().Perm()
		}
		if err := file.WriteFileAtomic(full, []byte(body), mode); err != nil {
			return restored, err
		}
		restored = append(restored, p)
	}
	return restored, nil
}

// formatOnly reports whether the Go file p in the checkout at root differs from its
// committed content only as gofmt rewrites it.
func formatOnly(ctx context.Context, drv types.VCSDriver, root, p string) bool {
	if path.Ext(p) != ".go" {
		return false
	}
	committed, err := drv.ReadRevisionFile(ctx, root, "", p)
	if err != nil {
		return false
	}
	current, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(p)))
	if err != nil {
		return false
	}
	formatted, err := format.Source([]byte(committed))
	return err == nil && committed != string(current) && bytes.Equal(formatted, current)
}
