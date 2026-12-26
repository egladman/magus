package jobs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/log/attr"
	qtypes "github.com/egladman/magus/internal/queue/types"
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/types"
	"github.com/egladman/magus/vcs"
)

// placeKind is where a row's work stands, read from the commit the row recorded.
type placeKind string

const (
	// placeMain: a base holds the head's content.
	placeMain placeKind = "main"
	// placeProposed: an open change's head holds it.
	placeProposed placeKind = "proposed"
	// placePushed: a remote-tracking ref reaches it and no open change holds it.
	placePushed placeKind = "pushed"
	// placeLocal: only this repository holds it.
	placeLocal placeKind = "local"
	// placeUnread: the read could not answer. It is never read as kept.
	placeUnread placeKind = "unread"
)

// changeListMaxAge is how old a change list may be and still place a row on
// an open change. A change closed unmerged since the read would keep its rows
// proposed, so past this age no row is.
const changeListMaxAge = time.Hour

// OpenChanges is the change list `magus queue ls` left. A placement reads it
// and never the network.
type OpenChanges struct {
	// Fetch is the read the changes came from, nil when the queue was never read.
	Fetch   *InflightFetch
	Changes qtypes.Changes
}

// workPlace is where one row's work stands.
type workPlace struct {
	Job   string    `json:"job"`
	Head  string    `json:"head,omitempty"`
	Place placeKind `json:"place"`
	// Change is the change whose head holds Head: an open one for
	// placeProposed, a merged one for a placeMain content did not prove.
	Change string `json:"change,omitempty"`
	// Branch is a local branch standing at Head, "" when no name holds it.
	Branch string `json:"branch,omitempty"`
	// CarriedBy is the head that holds this Head as an ancestor: another
	// waiting place's, or a live row's checkout. "" when none does. Such a
	// place is not counted on its own.
	CarriedBy string `json:"carried_by,omitempty"`
	// CarrierRow is the live row whose checkout stands at CarriedBy, "" for a
	// waiting place's head. [placements] leaves such a place out.
	CarrierRow string `json:"carrier_row,omitempty"`
	// Commits is how many of Head's commits the nearer base lacks.
	Commits int `json:"commits,omitempty"`
	// Why and Fix say, for placeUnread, what did not read and the command that
	// makes it answer.
	Why string `json:"why,omitempty"`
	Fix string `json:"fix,omitempty"`
}

// Waiting reports work no base holds and no open change carries.
func (p workPlace) Waiting() bool { return p.Place == placePushed || p.Place == placeLocal }

// Name is what a person reads the work by: its branch, else its short head.
func (p workPlace) Name() string {
	if p.Branch != "" {
		return p.Branch
	}
	return p.Head[:min(len(p.Head), 12)]
}

// placements places the over rows of root's own tree ([ownTree]) that a
// holder wrote in and nothing else carries. The error answers for no row;
// note names what the change list or the remote left unread.
func placements(ctx context.Context, root string, rows []job.Job, open OpenChanges, now time.Time) ([]workPlace, string, error) {
	work := placedRows(rows, root)
	if len(work) == 0 {
		return nil, "", nil
	}
	driver, why := resolveDriver(ctx, root)
	if driver == nil {
		return nil, "", errors.New(why)
	}
	placed, note, err := placeWith(ctx, driver, root, work, liveRows(rows, root), open, now)
	return slices.DeleteFunc(placed, func(p workPlace) bool { return p.CarrierRow != "" }), note, err
}

// placedRows is the rows whose work [placements] reads.
func placedRows(rows []job.Job, root string) []job.Job {
	carried := map[string]bool{}
	for _, r := range rows {
		if r.State.Live() {
			for _, id := range r.Integrates {
				carried[id] = true
			}
		}
	}
	var out []job.Job
	for _, r := range rows {
		finished := r.State.Terminal() || r.State == job.StateExited
		if finished && wroteIn(r) && !r.Landed && r.LeftUnmerged == "" && !carried[r.ID] && ownTree(rows, root, r) {
			out = append(out, r)
		}
	}
	return out
}

func wroteIn(r job.Job) bool {
	return r.Registered != 0 && !r.ReadOnly && r.Delivery != job.DeliveryFindings && !r.ServerRun()
}

// liveRows is root's own rows a holder is still writing in. An exited row is
// placed by its recorded head instead, so it never carries itself.
func liveRows(rows []job.Job, root string) []job.Job {
	var out []job.Job
	for _, r := range rows {
		if r.State.Editing() && wroteIn(r) && heldCheckout(r) != "" && ownTree(rows, root, r) {
			out = append(out, r)
		}
	}
	return out
}

// placeWith places work against every integration base. A row the read ran
// out of time for is placeUnread and says so, so ctx's deadline never costs
// the rows already placed. Each of live's checkouts carries the waiting heads
// it holds.
func placeWith(ctx context.Context, driver types.VCSDriver, root string, work, live []job.Job, open OpenChanges, now time.Time) ([]workPlace, string, error) {
	r, note, err := newPlaceRead(ctx, driver, root, open, now)
	if err != nil {
		return nil, "", err
	}
	out := r.rows(ctx, work)
	carriers, liveNote := liveHeads(ctx, driver, live)
	carriedNote := markCarried(ctx, driver, root, r.bases, out, carriers)
	if err := recordPlacedMain(root, out); err != nil {
		slog.WarnContext(ctx, "heads on a base not stored, so retention keeps their rows", attr.Component("magus"), attr.Error(err))
	}
	return out, joinNotes(note, r.merged.note(), liveNote, carriedNote), nil
}

// liveHeads maps the head of each of live's checkouts to its row. The note
// names each checkout that did not read: it carries nothing.
func liveHeads(ctx context.Context, driver types.VCSDriver, live []job.Job) (map[string]string, string) {
	heads := map[string]string{}
	var unread []string
	for _, row := range live {
		head, err := driver.FindCommit(ctx, heldCheckout(row), "")
		if err != nil || head.ID == "" {
			unread = append(unread, row.ID)
			continue
		}
		if heads[head.ID] == "" || row.ID < heads[head.ID] {
			heads[head.ID] = row.ID
		}
	}
	if len(unread) == 0 {
		return heads, ""
	}
	return heads, fmt.Sprintf("the checkouts of %d live row(s) did not read, so they carry no waiting head: %s", len(unread), strings.Join(unread, ", "))
}

// newPlaceRead reads what every row is placed against: the bases, the branch
// tips and upstreams, and open's usable changes. The note names what the
// remote or the change list left unread.
func newPlaceRead(ctx context.Context, driver types.VCSDriver, root string, open OpenChanges, now time.Time) (placeRead, string, error) {
	bases, note, err := integrationBases(ctx, driver, root)
	if err != nil {
		return placeRead{}, "", err
	}
	tips, err := driver.BranchHeads(ctx, root)
	if err != nil {
		return placeRead{}, "", fmt.Errorf("the branch heads: %w", err)
	}
	upstreams, err := branchUpstreams(ctx, driver, root)
	if err != nil {
		return placeRead{}, "", fmt.Errorf("the branch upstreams: %w", err)
	}
	// A list too old to trust is ForkFacts' ChangesUnread, never a note.
	var changes []qtypes.Change
	var changeNote string
	if why, _ := changeListUnread(open, now); why == "" {
		changes, changeNote = fetchedChanges(ctx, driver, root, open)
	}
	var base string
	if len(bases) > 0 {
		base = bases[0]
	}
	return placeRead{driver: driver, root: root, bases: bases, tips: tips, upstreams: upstreams, changes: changes,
		merged:  &mergedHeads{driver: driver, root: root, base: base, merged: open.Changes.Merged, mu: &sync.Mutex{}},
		answers: readMissingCache(root), mu: &sync.Mutex{}, onBase: readPlacedMain(root)}, joinNotes(note, changeNote), nil
}

// rows places each of work, in order. Once ctx ends, a row not yet proved on
// a base is [placeRead.skipped]: a read ctx cut short would otherwise place it
// as local.
func (r placeRead) rows(ctx context.Context, work []job.Job) []workPlace {
	out := make([]workPlace, len(work))
	var g errgroup.Group
	g.SetLimit(branchReadWorkers)
	for i, row := range work {
		g.Go(func() error {
			if ctx.Err() == nil {
				out[i] = r.place(ctx, row)
			}
			if ctx.Err() != nil && out[i].Place != placeMain && row.Head != "" {
				out[i] = r.skipped(row)
			}
			return nil
		})
	}
	_ = g.Wait()
	if err := r.answers.write(append(slices.Clone(r.bases), changeHeads(r.changes)...)...); err != nil {
		slog.WarnContext(ctx, "missing-commit answers not stored", attr.Component("magus"), attr.Error(err))
	}
	return out
}

// markCarried sets CarriedBy on each waiting place whose head is an ancestor
// of another waiting head, or of a live checkout's head in live. It names the
// outermost. The note names each head whose commits did not read.
func markCarried(ctx context.Context, driver types.VCSDriver, root string, bases []string, placed []workPlace, live map[string]string) string {
	var heads []string
	for _, p := range placed {
		if p.Waiting() && !slices.Contains(heads, p.Head) {
			heads = append(heads, p.Head)
		}
	}
	for head := range live {
		if !slices.Contains(heads, head) {
			heads = append(heads, head)
		}
	}
	for i := range placed {
		if row := live[placed[i].Head]; placed[i].Waiting() && row != "" {
			placed[i].CarriedBy, placed[i].CarrierRow = placed[i].Head, row
		}
	}
	if len(heads) < 2 {
		return ""
	}
	slices.Sort(heads)
	above, unread := headsAbove(ctx, driver, root, bases, heads)
	tipOf := map[string]string{}
	for a, bs := range above {
		for _, b := range bs {
			if len(above[b]) == 0 && (tipOf[a] == "" || b < tipOf[a]) {
				tipOf[a] = b
			}
		}
	}
	for i := range placed {
		if placed[i].Waiting() && placed[i].CarrierRow == "" {
			placed[i].CarriedBy = tipOf[placed[i].Head]
			placed[i].CarrierRow = live[placed[i].CarriedBy]
		}
	}
	if len(unread) > 0 {
		return fmt.Sprintf("the commits of %d waiting head(s) did not read, so no head is folded into them: %s", len(unread), strings.Join(unread, ", "))
	}
	return ""
}

// headsAbove maps each head to the heads it is an ancestor of, and names the
// heads that did not read. No base holds a waiting head, so its descendants
// list it among their commits off a base.
func headsAbove(ctx context.Context, driver types.VCSDriver, root string, bases, heads []string) (above map[string][]string, unread []string) {
	above = map[string][]string{}
	if len(bases) == 0 {
		return above, []string{"no base to measure from"}
	}
	var mu sync.Mutex
	var g errgroup.Group
	g.SetLimit(branchReadWorkers)
	for _, tip := range heads {
		g.Go(func() error {
			commits, err := driver.RangeCommits(ctx, root, bases[0], tip, nil)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				unread = append(unread, tip[:min(len(tip), 12)])
				return nil
			}
			for _, c := range commits {
				if c.ID != tip && slices.Contains(heads, c.ID) {
					above[c.ID] = append(above[c.ID], tip)
				}
			}
			return nil
		})
	}
	_ = g.Wait()
	slices.Sort(unread)
	return above, unread
}

// changeListUnread says why open places no row on an open change, and the
// command that reads the list again. Both are "" while the list is fresh.
func changeListUnread(open OpenChanges, now time.Time) (why, refresh string) {
	// internal/hint declares no path for `queue ls`, so the command is spelled here.
	if open.Fetch == nil {
		return "no change list was read", hint.BinaryName() + " queue ls --provider <provider> --base <base>"
	}
	if age := now.Sub(time.Unix(open.Fetch.At, 0)); age > changeListMaxAge {
		return fmt.Sprintf("the change list is %s old, past %s", age.Round(time.Minute), changeListMaxAge),
			fmt.Sprintf("%s queue ls --provider %s --base %s", hint.BinaryName(), open.Fetch.Provider, open.Fetch.Base)
	}
	return "", ""
}

// usableChanges is the open changes a row may be placed on, and why the list
// answers for fewer.
func usableChanges(ctx context.Context, driver types.VCSDriver, root string, open OpenChanges, now time.Time) ([]qtypes.Change, string) {
	if why, refresh := changeListUnread(open, now); why != "" {
		return nil, fmt.Sprintf("%s, so no row is placed on an open change; run `%s`", why, refresh)
	}
	return fetchedChanges(ctx, driver, root, open)
}

// fetchedChanges is open's changes whose heads this repository holds.
func fetchedChanges(ctx context.Context, driver types.VCSDriver, root string, open OpenChanges) ([]qtypes.Change, string) {
	all := slices.Clone(open.Changes.Changes)
	for _, u := range open.Changes.Unqueued {
		all = append(all, qtypes.Change{ID: u.ID, Head: u.Head, Branch: u.Branch, Base: u.Base, Title: u.Title})
	}
	var usable []qtypes.Change
	var unfetched []string
	for _, c := range all {
		if c.Head == "" {
			continue
		}
		if _, err := driver.FindCommit(ctx, root, c.Head); err != nil {
			unfetched = append(unfetched, fmt.Sprintf("#%s at %s", c.ID, c.Head[:min(len(c.Head), 12)]))
			continue
		}
		usable = append(usable, c)
	}
	if len(unfetched) > 0 {
		return usable, fmt.Sprintf("%d open change head(s) are not in this repository, so they hold no row: %s; run `git fetch`",
			len(unfetched), strings.Join(unfetched, ", "))
	}
	return usable, ""
}

// mergedHeads names the merged change whose head holds a commit. A merge never
// un-happens, so a merged change needs no fresh list. It reads on first use, so
// rows content places never pay for it.
type mergedHeads struct {
	driver types.VCSDriver
	root   string
	// base is what each merged head is ranged from. Content places a commit it holds.
	base   string
	merged []qtypes.MergedChange
	// mu guards by and unfetched. by stays nil until one read finishes.
	mu        *sync.Mutex
	by        map[string]string
	unfetched []string
}

// holding is the merged change whose head is head or descends from it, "" for
// none. A squash leaves that head off the base, and a later base edit makes the
// content differ: only the forge's record proves the merge.
func (m *mergedHeads) holding(ctx context.Context, head string) string {
	if m == nil || len(m.merged) == 0 || m.base == "" {
		return ""
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.by == nil {
		m.read(ctx)
	}
	return m.by[head]
}

// read leaves by nil when ctx ends first, so a caller with time left reads again.
func (m *mergedHeads) read(ctx context.Context) {
	by := map[string]string{}
	var unfetched []string
	var mu sync.Mutex
	var g errgroup.Group
	g.SetLimit(branchReadWorkers)
	for _, c := range m.merged {
		g.Go(func() error {
			commits, err := m.driver.RangeCommits(ctx, m.root, m.base, c.Head, nil)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				unfetched = append(unfetched, fmt.Sprintf("#%s at %s", c.ID, c.Head[:min(len(c.Head), 12)]))
				return nil
			}
			for _, commit := range commits {
				if by[commit.ID] == "" || c.ID < by[commit.ID] {
					by[commit.ID] = c.ID
				}
			}
			return nil
		})
	}
	_ = g.Wait() // each read returns nil: a failed one joins unfetched
	if ctx.Err() != nil {
		return
	}
	slices.Sort(unfetched)
	m.by, m.unfetched = by, unfetched
}

// note names the merged heads that did not read, "" when none was read or all did.
func (m *mergedHeads) note() string {
	if m == nil {
		return ""
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.unfetched) == 0 {
		return ""
	}
	return fmt.Sprintf("%d merged change head(s) did not read here, so they hold no row: %s; run `git fetch`",
		len(m.unfetched), strings.Join(m.unfetched, ", "))
}

// key is the merged changes a stored answer was read against. A new merge can
// hold a head an older answer found off the branch.
func (m *mergedHeads) key() string {
	if m == nil || len(m.merged) == 0 {
		return ""
	}
	ids := make([]string, len(m.merged))
	for i, c := range m.merged {
		ids[i] = fmt.Sprintf("%s@%s", c.ID, c.Head)
	}
	slices.Sort(ids)
	sum := sha256.Sum256([]byte(strings.Join(ids, ",")))
	return "merged:" + hex.EncodeToString(sum[:6])
}

func changeHeads(changes []qtypes.Change) []string {
	heads := make([]string, len(changes))
	for i, c := range changes {
		heads[i] = c.Head
	}
	return heads
}

func joinNotes(notes ...string) string {
	return strings.Join(slices.DeleteFunc(notes, func(s string) bool { return s == "" }), "; ")
}

// placeRead is one [placeWith] pass. Rows place concurrently; mu guards the
// answers cache, the one thing they write.
type placeRead struct {
	driver    types.VCSDriver
	root      string
	bases     []string
	tips      map[string]string
	upstreams map[string]string
	changes   []qtypes.Change
	merged    *mergedHeads
	answers   *missingCache
	mu        *sync.Mutex
	// onBase holds the (row, head) pairs an earlier read found on a base.
	onBase map[placedMain]bool
}

func (r placeRead) place(ctx context.Context, row job.Job) workPlace {
	p := workPlace{Job: row.ID, Head: row.Head}
	if row.Head == "" {
		why := row.HeadUnread
		if why == "" {
			why = "the row was stored before rows recorded a head"
		}
		return r.unread(p, "no head is recorded: "+why)
	}
	p.Branch = r.branchAt(row)
	if r.onBase[placedMain{ID: row.ID, Head: row.Head}] {
		p.Place = placeMain
		return p
	}
	if _, err := r.driver.FindCommit(ctx, r.root, row.Head); err != nil {
		return r.unread(p, fmt.Sprintf("its head %s is not in this repository: %v", row.Head[:min(len(row.Head), 12)], err))
	}
	checkpoint := checkpointRevision(row.Checkpoint)
	missing, err := r.lacking(ctx, row.Head, checkpoint)
	if err != nil {
		return r.unread(p, fmt.Sprintf("whether a base holds %s: %v", p.Name(), err))
	}
	if missing == 0 || r.upstreamReached(ctx, p.Branch, row.Head) {
		p.Place = placeMain
		return p
	}
	if id := r.merged.holding(ctx, row.Head); id != "" {
		p.Place, p.Change = placeMain, id
		return p
	}
	p.Commits = missing
	for _, c := range r.changes {
		if missing, err := r.missing(ctx, c.Head, row.Head, checkpoint); err == nil && missing == 0 {
			p.Place, p.Change = placeProposed, c.ID
			return p
		}
	}
	p.Place = placeLocal
	if unpublished, err := r.driver.UnpublishedRevisions(ctx, r.root, row.Head); err == nil && len(unpublished) == 0 {
		p.Place = placePushed
	}
	return p
}

// unread is p as placeUnread for why. Only a person sets work aside, so that
// is the fix when no read can answer.
func (r placeRead) unread(p workPlace, why string) workPlace {
	p.Place, p.Why = placeUnread, why
	p.Fix = fmt.Sprintf("restore the commit, or have a person set it aside: `%s` with {\"api_version\":%q,\"id\":%q,\"left_unmerged\":\"<why>\"}",
		hint.JobApply.With("--stdin"), job.APIVersion, p.Job)
	return p
}

// skipped is row as placeUnread because the read's time ran out first.
func (r placeRead) skipped(row job.Job) workPlace {
	return workPlace{Job: row.ID, Head: row.Head, Place: placeUnread,
		Why: "the read ran out of time before it placed this row",
		Fix: "read again: each answer is stored, so the next read places more"}
}

// branchAt is the local branch standing at row's head: the one named for the
// row first, else the first by name.
func (r placeRead) branchAt(row job.Job) string {
	if r.tips[row.ID] == row.Head {
		return row.ID
	}
	var names []string
	for name, tip := range r.tips {
		if tip == row.Head {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	if len(names) == 0 {
		return ""
	}
	return names[0]
}

// lacking is the fewest of head's commits a base lacks, 0 when one holds them.
func (r placeRead) lacking(ctx context.Context, head, checkpoint string) (int, error) {
	fewest := -1
	for _, base := range r.bases {
		missing, err := r.missing(ctx, base, head, checkpoint)
		if err != nil {
			return 0, err
		}
		if fewest < 0 || missing < fewest {
			fewest = missing
		}
		if missing == 0 {
			break
		}
	}
	return max(fewest, 0), nil
}

func (r placeRead) missing(ctx context.Context, at, head, checkpoint string) (int, error) {
	key := missingKey{head: at, tip: head, checkpoint: checkpoint}
	r.mu.Lock()
	missing, known := r.answers.known[key]
	r.mu.Unlock()
	if known {
		return missing, nil
	}
	reach, err := vcs.Reached(ctx, r.driver, r.root, at, head, vcs.Since(checkpoint))
	if err != nil {
		return 0, err
	}
	r.mu.Lock()
	r.answers.record(key, reach.Missing)
	r.mu.Unlock()
	return reach.Missing, nil
}

// upstreamReached reports a branch at head behind its own pushed copy, which a
// base holds: the forge merged what was pushed after the row ended.
func (r placeRead) upstreamReached(ctx context.Context, branch, head string) bool {
	pushed, tracked := r.upstreams[branch]
	if branch == "" || !tracked || pushed == head {
		return false
	}
	if behind, err := r.driver.IsAncestor(ctx, r.root, head, pushed); err != nil || !behind {
		return false
	}
	missing, err := r.lacking(ctx, pushed, "")
	return err == nil && missing == 0
}
