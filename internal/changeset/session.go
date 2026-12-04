// Package changeset holds a change under review: the patch parsed into files, hunks and rows,
// and the shared session every client reads while somebody works through it.
//
// Named for the whole rather than either half. It was `diff`, which described the parsing and
// not the session, collided with the handler package serving /api/v1/diff and the terminal
// viewer, and had four callers aliasing it `session` to say what the name did not.
//
// One object rather than three, because the server already multiplexes those transports over
// one workspace and three privately-rebuilt reviews would be three diverging opinions of the
// same changeset. Sharing it is what makes pairing work at all: an agent that can see where
// the human is looking can be useful about it, instead of narrating into the void.
//
// State is split by lifetime, deliberately:
//
//   - COORDINATION (cursor, suggestions) lives in memory for the server's life. It is about a
//     conversation happening right now; outliving the conversation would resurrect stale
//     suggestions into a review nobody is having.
//   - DRAFTS (comments a person wrote, not yet published) are persisted. They used to sit with
//     coordination, and that was wrong about what they are: a self-review remark is not chatter
//     about a live conversation, it is a sentence addressed to a teammate that has not been
//     sent yet. Losing eight of them to a server restart is losing the work, not forgetting a
//     detail. An AGENT's comment stays ephemeral: it belongs to the pairing session, and
//     reviving it into a review nobody is having is the failure the rule above names.
//   - PROGRESS (which hunks the human has read) is persisted, because it is the one piece
//     whose whole value is surviving an interruption. It is keyed by CONTENT DIGEST, so the
//     mark survives a rebase that did not touch the hunk, which is the failing of every
//     viewed-checkbox that resets on force-push.
package changeset

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/egladman/magus/types/diff"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/egladman/magus/internal/file"
	"github.com/egladman/magus/internal/log/attr"
	"github.com/egladman/magus/libs/codec/json"
	codeclines "github.com/egladman/magus/libs/codec/json/lines"
)

// ErrNoStateDir is what a Store with no state directory answers when asked to read or record a
// persisted mark.
var ErrNoStateDir = errors.New("no state directory")

// Store holds the live sessions and the persisted viewed set.
//
// One session per workspace root rather than an unbounded map keyed by an opaque id: a review
// is about a working tree, and two sessions over one tree would let a console tab and an
// agent mark progress on different objects while both believed they were paired. Attaching
// twice returns the same session, which is what every client actually wants.
type Store struct {
	mu       sync.Mutex
	sessions map[string]*diff.Review
	// viewedPath is the JSON Lines file of read digests, empty to disable persistence (tests).
	viewedPath string
	// draftsPath is the JSON Lines file of unpublished human comments, empty to disable.
	draftsPath string
	// seenPath is where the seen-comment watermark is persisted, empty to disable.
	//
	// It has to outlive the process for the same reason the digest set does: a watermark that
	// resets on a server restart marks the whole conversation new again the next morning, which
	// is the badge-always-on failure the mark exists to avoid.
	seenPath string
	// hunks maps a root to the file each of its hunk digests belongs to, and to how many
	// hunks each file has. It is what lets MarkViewed answer "did that finish a file", which
	// a bare digest cannot.
	//
	// Server-side only, deliberately off the wire: the console computes these digests itself
	// from the patch it fetched, so sending the mapping back would be shipping a large map
	// nobody reads. Populated by TrackHunks at attach, where the patch is already in hand.
	hunks  map[string]map[string]string
	counts map[string]map[string]int
	// content is each tracked file's fingerprint as of the last TrackHunks: the bytes the
	// reader is looking at, which is what a receipt must attest to.
	content map[string]map[string]string
	// parsed is each tracked file's hunks as of the last TrackHunks, kept because a remark's
	// anchor has to be captured from the patch the READER WAS SHOWN.
	//
	// Server-side only, like hunks. Taking it from the client instead would mean three
	// implementations (console, terminal, MCP) of a thing that must agree, and an anchor a
	// caller can compose is an anchor a caller can compose wrongly.
	parsed map[string]map[string][]Hunk
	nextID int
}

// NewStore returns a session store persisting viewed state under stateDir. An empty stateDir
// keeps everything in memory, which is what a test wants and what a workspace-less server
// gets.
func NewStore(stateDir string) *Store {
	s := &Store{
		sessions: map[string]*diff.Review{},
		hunks:    map[string]map[string]string{},
		counts:   map[string]map[string]int{},
		parsed:   map[string]map[string][]Hunk{},
		content:  map[string]map[string]string{},
	}
	if stateDir != "" {
		s.viewedPath = filepath.Join(stateDir, "review", "viewed.jsonl")
		s.draftsPath = filepath.Join(stateDir, "review", "drafts.jsonl")
		s.seenPath = filepath.Join(stateDir, "review", "seen-comments.jsonl")
	}
	return s
}

// HunkDigest is the content address of one hunk: its file path and its body.
//
// The PATH is included, so the same three lines changed in two files are two marks. The hunk
// HEADER is not, because its line numbers move whenever anything above it changes; a digest
// over them would reset every mark in a file on any edit near the top, which is the exact
// behavior this exists to avoid.
func HunkDigest(path string, lines []string) string {
	// hash.Hash.Write is documented never to return an error, so the returns are discarded
	// explicitly rather than checked: a branch that cannot be taken is untestable, and
	// pretending otherwise would put unreachable error handling in a hot path.
	h := sha256.New()
	_, _ = h.Write([]byte(path))
	_, _ = h.Write([]byte{0})
	for _, l := range lines {
		_, _ = h.Write([]byte(l))
		_, _ = h.Write([]byte{'\n'})
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// Attach returns the session for root, creating it and adopting any persisted viewed set on
// first use. review is the freshly computed annotated changeset; an existing session takes it
// as an update, so a client that recomputes does not clobber the conversation.
func (s *Store) Attach(root string, base string, rev diff.Diff, asOf string) *diff.Review {
	s.mu.Lock()
	defer s.mu.Unlock()

	sess, ok := s.sessions[root]
	if !ok {
		s.nextID++
		sess = &diff.Review{
			ID:     fmt.Sprintf("rev%d", s.nextID),
			Base:   base,
			Cursor: diff.Cursor{Hunk: -1},
			Viewed: s.loadViewed(),
			// Restored, or every thread reads as new again after a restart.
			SeenComments: s.loadSeen(),
			// Restored whole, including comments whose anchor is no longer in the changeset:
			// the draft is the reader's work either way, and the anchor is what LocateAnchor
			// re-finds it by when the code under it moved.
			Comments: s.loadDrafts(),
		}
		s.sessions[root] = sess
	}
	sess.Base = base
	sess.Diff = rev
	// The snapshot identity travels with the changeset it describes, so no client can hold one
	// without the other and believe a stale answer is current.
	sess.AsOf = asOf
	return clone(sess)
}

// TrackHunks records which file each hunk digest belongs to, so a later MarkViewed can say
// whether the mark finished a file.
//
// Called at attach, where the patch has already been read for the snapshot id. Replaces the
// previous mapping wholesale: the changeset it describes has just been recomputed, and a
// digest from the old one no longer names anything a reader can mark.
// digestAt fingerprints each file's content as it is now, supplied by the caller because the
// hashing convention lives outside this package.
func (s *Store) TrackHunks(root string, files []FileHunks, digestAt func(path string) string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	byDigest := make(map[string]string)
	counts := make(map[string]int)
	content := make(map[string]string)
	parsed := make(map[string][]Hunk, len(files))
	for _, f := range files {
		parsed[f.Path] = f.Hunks
		for _, h := range f.Hunks {
			// DISTINCT digests. Two byte-identical hunks in one file share a digest
			// (HunkDigest is path plus body), so counting occurrences would set a total the
			// marked set can never reach, and that file could never be finished.
			if _, seen := byDigest[h.Digest]; seen {
				continue
			}
			byDigest[h.Digest] = f.Path
			counts[f.Path]++
		}
		if digestAt != nil {
			if _, ok := content[f.Path]; !ok {
				content[f.Path] = digestAt(f.Path)
			}
		}
	}
	s.hunks[root] = byDigest
	s.counts[root] = counts
	s.content[root] = content
	s.parsed[root] = parsed
	s.relocate(root)
}

// relocate re-finds every draft remark in the changeset just tracked.
//
// Here rather than at render time because this is the moment the changeset moved, and it is the
// only moment at which the OLD placement and the NEW patch are both in hand. A remark whose code
// moved keeps pointing at the line it was written on until something re-finds it, and pointing at
// a line that now holds different code is the one failure this whole anchor exists to prevent.
//
// Runs under the caller's lock.
func (s *Store) relocate(root string) {
	sess, ok := s.sessions[root]
	if !ok {
		return
	}
	for i, c := range sess.Comments {
		// A published remark is not moved. It exists somewhere a colleague may already have
		// replied to, and re-placing our copy would make the two clients disagree about what
		// was said where: the same reason a published remark is no longer editable.
		if c.Published {
			continue
		}
		line, rung := LocateAnchor(c.Anchor, s.parsed[root][c.Path], c.Line)
		sess.Comments[i].Line, sess.Comments[i].Rung = line, rung
	}
}

// Anchor captures what a remark at path:line should remember about the code under it, from the
// patch this session last tracked.
//
// Zero when the session has never tracked that file, which is the same honest answer CaptureAnchor
// gives for a line no hunk covers: there is nothing under the remark to remember, and inventing
// something would put a quote on the record that nobody was shown.
func (s *Store) Anchor(root, path string, line int) diff.CommentAnchor {
	s.mu.Lock()
	defer s.mu.Unlock()

	return CaptureAnchor(s.parsed[root][path], line)
}

// ContentAt is the fingerprint file had when this session's changeset was tracked, empty when
// the file was not tracked or could not be read. A caller mints a receipt from THIS rather
// than from the file's current bytes, so the receipt attests to what the reader saw.
//
// The advertised scenario for the review session is a paired review where an agent edits while the
// human reads, so a file moving mid-session is the expected case rather than a corner.
func (s *Store) ContentAt(root, path string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.content[root][path]
}

// Get returns the session for root, or nil when none is attached.
func (s *Store) Get(root string) *diff.Review {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[root]
	if !ok {
		return nil
	}
	return clone(sess)
}

// SetCursor records where the HUMAN is looking. There is no agent equivalent on purpose: an
// agent that could write this would be moving the reader's viewport, which is the one thing
// the suggestion queue exists to prevent.
func (s *Store) SetCursor(root string, c diff.Cursor) *diff.Review {
	return s.mutate(root, func(sess *diff.Review) {
		sess.Cursor = c
	})
}

// MarkCommentsSeen records that the reader has had these comments on screen, which is the
// watermark deciding what counts as NEW the next time somebody asks.
//
// Additive and idempotent: a comment never becomes unseen, so re-rendering the same conversation
// costs nothing and cannot resurrect a remark as new. Ids the session already holds are skipped
// rather than appended twice, because this runs on every render of the review.
func (s *Store) MarkCommentsSeen(root string, ids []string) *diff.Review {
	if len(ids) == 0 {
		return s.Get(root)
	}
	var persist []string
	sess := s.mutate(root, func(sess *diff.Review) {
		for _, id := range ids {
			if id != "" && !slices.Contains(sess.SeenComments, id) {
				sess.SeenComments = append(sess.SeenComments, id)
			}
		}
		persist = slices.Clone(sess.SeenComments)
	})
	// Persisted like the digest set beside it: a watermark that lived only in memory would reset
	// on every server restart and mark the whole conversation new again the next morning.
	s.saveSeen(persist)
	return sess
}

// MarkViewed adds or removes a hunk digest from the human's progress set and persists it.
//
// finished names the file this mark just completed, empty when it completed none. That is
// what a caller mints a read receipt from, and the reason it is reported HERE rather than
// computed by the caller: a mark arriving on this route is live by construction (a person
// pressed something), which is the property a receipt rests on. The persisted viewed set is
// an unauthenticated file, so a file that merely LOOKS complete after a reload must never
// mint one on its own.
func (s *Store) MarkViewed(root, digest string, viewed bool) (sess *diff.Review, finished string) {
	sess = s.mutate(root, func(sess *diff.Review) {
		i := slices.Index(sess.Viewed, digest)
		switch {
		case viewed && i < 0:
			sess.Viewed = append(sess.Viewed, digest)
		case !viewed && i >= 0:
			sess.Viewed = slices.Delete(sess.Viewed, i, i+1)
		default:
			return
		}
		s.saveViewed(sess.Viewed)
		if viewed {
			finished = s.completedBy(root, digest, sess.Viewed)
		}
	})
	return sess, finished
}

// completedBy reports the file digest belongs to when every one of that file's hunks is now
// marked, and "" otherwise. Callers hold the lock.
//
// An untracked digest completes nothing rather than completing a file of one hunk: it means
// the patch moved under the session, and guessing there would mint a receipt for a file the
// reader never finished.
func (s *Store) completedBy(root, digest string, viewed []string) string {
	path, ok := s.hunks[root][digest]
	if !ok {
		return ""
	}
	total := s.counts[root][path]
	if total == 0 {
		return ""
	}
	marked := 0
	for _, d := range viewed {
		if s.hunks[root][d] == path {
			marked++
		}
	}
	if marked < total {
		return ""
	}
	return path
}

// AddComment attaches a remark. author is stamped by the CALLER from the route the write
// arrived on (never from the request body), so a writer cannot choose it. See
// diff.Author.
func (s *Store) AddComment(root string, c diff.Comment, author diff.Author) *diff.Review {
	out := s.mutate(root, func(sess *diff.Review) {
		c.Author = author
		c.ID = nextCommentID(sess.Comments)
		sess.Comments = append(sess.Comments, c)
	})
	s.persistDrafts(root)
	return out
}

// nextCommentID picks an id no live comment already holds.
//
// From the HIGHEST existing number, never the count. Drafts are restored across restarts and
// published ones leave the file, so the set has gaps: hold c1, c2, c3, publish c2, restart, and
// a count would name the next comment c3 as well. Two remarks would answer to one id, and
// resolving either would resolve both.
func nextCommentID(existing []diff.Comment) string {
	high := 0
	for _, c := range existing {
		var n int
		if _, err := fmt.Sscanf(c.ID, "c%d", &n); err == nil && n > high {
			high = n
		}
	}
	return fmt.Sprintf("c%d", high+1)
}

// ResolveComment marks a comment resolved. Either party may resolve: a human closing an
// agent's point and an agent closing its own after fixing it are both normal, and requiring
// the author to do it would strand comments whose author has gone away.
func (s *Store) ResolveComment(root, id string, resolved bool) *diff.Review {
	out := s.mutate(root, func(sess *diff.Review) {
		for i := range sess.Comments {
			if sess.Comments[i].ID == id {
				sess.Comments[i].Resolved = resolved
				return
			}
		}
	})
	s.persistDrafts(root)
	return out
}

// DiscardDraft removes a remark that has not been sent, so a reader can back out of one the
// way they can back out of a staged setting.
//
// UNPUBLISHED review-route drafts only. A published remark exists somewhere a colleague may already have
// replied to, and deleting the local copy would not unsay it; it would only hide it from the
// person who wrote it. An agent's remark is not the reader's to delete.
func (s *Store) DiscardDraft(root, id string) *diff.Review {
	out := s.mutate(root, func(sess *diff.Review) {
		for i, c := range sess.Comments {
			if c.ID != id || c.Published || c.Author != diff.AuthorUnattributed {
				continue
			}
			sess.Comments = slices.Delete(sess.Comments, i, i+1)
			return
		}
	})
	s.persistDrafts(root)
	return out
}

// MarkPublished records that a draft has left the machine.
//
// One comment at a time even though publishing is a batch, because the caller decides which
// ones count as sent; see the handler's publish, which keeps a draft no provider could anchor
// out of the batch entirely rather than marking it here.
func (s *Store) MarkPublished(root, id string) *diff.Review {
	out := s.mutate(root, func(sess *diff.Review) {
		for i := range sess.Comments {
			if sess.Comments[i].ID == id {
				sess.Comments[i].Published = true
				return
			}
		}
	})
	s.persistDrafts(root)
	return out
}

// Suggest enqueues an agent's request for attention. It does NOT move the cursor, and that
// omission is the design; see diff.Suggestion.
func (s *Store) Suggest(root string, sug diff.Suggestion) *diff.Review {
	return s.mutate(root, func(sess *diff.Review) {
		sug.ID = fmt.Sprintf("s%d", len(sess.Suggestions)+1)
		sug.Status = diff.SuggestionPending
		sess.Suggestions = append(sess.Suggestions, sug)
	})
}

// AnswerSuggestion records the human's decision AND, on acceptance, moves the cursor, which
// is the only path by which a suggestion ever reaches the viewport. The human pressed a key;
// the agent did not move anything.
//
// Declining is recorded rather than discarded so an agent can tell "not yet seen" from "seen
// and declined" and stop repeating itself.
func (s *Store) AnswerSuggestion(root, id string, status diff.SuggestionStatus) *diff.Review {
	return s.mutate(root, func(sess *diff.Review) {
		for i := range sess.Suggestions {
			if sess.Suggestions[i].ID != id {
				continue
			}
			sess.Suggestions[i].Status = status
			if status == diff.SuggestionAccepted {
				sess.Cursor = diff.Cursor{Path: sess.Suggestions[i].Path, Hunk: sess.Suggestions[i].Hunk}
			}
			return
		}
	})
}

// mutate applies fn under the lock and returns a copy, or nil when no session is attached.
func (s *Store) mutate(root string, fn func(*diff.Review)) *diff.Review {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[root]
	if !ok {
		return nil
	}
	fn(sess)
	return clone(sess)
}

// clone returns a deep-enough copy that a caller cannot mutate live session state through the
// slices it was handed. The Review inside is treated as immutable (Attach replaces it whole),
// so it rides along by reference rather than being copied per read.
func clone(s *diff.Review) *diff.Review {
	out := *s
	out.Viewed = slices.Clone(s.Viewed)
	out.SeenComments = slices.Clone(s.SeenComments)
	out.Comments = slices.Clone(s.Comments)
	out.Suggestions = slices.Clone(s.Suggestions)
	return &out
}

// persistDrafts writes this root's unpublished HUMAN comments.
//
// Called after a mutation rather than inside it: mutate holds the lock, and a disk write under
// a mutex that every read also takes would make one slow filesystem stall every reader.
func (s *Store) persistDrafts(root string) {
	s.mu.Lock()
	sess, ok := s.sessions[root]
	var keep []diff.Comment
	if ok {
		for _, c := range sess.Comments {
			// An agent's remark belongs to the pairing session and dies with it. A published
			// one lives on the host now, and re-sending it from a restored draft would post it
			// twice.
			if c.Author == diff.AuthorUnattributed && !c.Published {
				keep = append(keep, c)
			}
		}
	}
	s.mu.Unlock()
	if !ok {
		return
	}
	s.saveDrafts(keep)
}

// loadDrafts reads the persisted drafts, for the reason loadViewed gives, and more so here:
// refusing to open a review because the drafts file is corrupt would take the changeset away
// along with the remarks.
func (s *Store) loadDrafts() []diff.Comment {
	out, err := s.LoadDrafts()
	if err != nil {
		reportStateFailure(context.Background(), "drafts", err)
		return nil
	}
	return out
}

// draftOrder sorts drafts by id the way they were made: c2 before c10.
func draftOrder(a, b diff.Comment) int {
	if len(a.ID) != len(b.ID) {
		return len(a.ID) - len(b.ID)
	}
	return strings.Compare(a.ID, b.ID)
}

// The lines of the three files. A viewed digest ends with Viewed false, a draft with Removed,
// and a seen comment never ends.
type (
	viewedLine struct {
		Digest string `json:"digest"`
		Viewed bool   `json:"viewed"`
	}
	seenLine struct {
		ID string `json:"id"`
	}
	draftLine struct {
		ID      string        `json:"id"`
		Removed bool          `json:"removed,omitempty"`
		Comment *diff.Comment `json:"comment,omitempty"`
	}
)

func (s *Store) viewedLog() (file.JSONL[viewedLine], error) {
	return file.NewJSONL(codeclines.Config[viewedLine]{Log: slog.With(attr.Component("magus")), Path: s.viewedPath, Perm: 0o644, Old: oldFile(s.viewedPath, "viewed.json"),
		Key: func(l viewedLine) string { return l.Digest }, Live: func(l viewedLine) bool { return l.Viewed }})
}

func (s *Store) seenLog() (file.JSONL[seenLine], error) {
	return file.NewJSONL(codeclines.Config[seenLine]{Log: slog.With(attr.Component("magus")), Path: s.seenPath, Perm: 0o644, Old: oldFile(s.seenPath, "seen-threads.json"),
		Key: func(l seenLine) string { return l.ID }})
}

func (s *Store) draftsLog() (file.JSONL[draftLine], error) {
	return file.NewJSONL(codeclines.Config[draftLine]{Log: slog.With(attr.Component("magus")), Path: s.draftsPath, Perm: 0o644, Old: oldFile(s.draftsPath, "drafts.json"),
		Key: func(l draftLine) string { return l.ID }, Live: func(l draftLine) bool { return !l.Removed && l.Comment != nil }})
}

// oldFile is name, the JSON document an older magus kept beside path, or "" when the store
// keeps nothing on disk.
func oldFile(path, name string) string {
	if path == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(path), name)
}

// saveDrafts makes the file say drafts: a line for each draft that is new or changed, and a
// removal for each that is gone. Best-effort, though a failure is logged, since the review
// goes on without the write.
func (s *Store) saveDrafts(drafts []diff.Comment) {
	if s.draftsPath == "" {
		return
	}
	dl, err := s.draftsLog()
	if err != nil {
		reportStateFailure(context.Background(), "could not persist the drafts", err)
		return
	}
	err = dl.Update(context.Background(), func(stored []draftLine) []draftLine {
		held := make(map[string]*diff.Comment, len(stored))
		for _, l := range stored {
			held[l.ID] = l.Comment
		}
		var add []draftLine
		keep := make(map[string]bool, len(drafts))
		for _, c := range drafts {
			// Output-only, recomputed whenever the changeset is tracked, and kept out so
			// that a draft nobody edited does not read as changed.
			c.Rung = diff.AnchorUnknown
			keep[c.ID] = true
			if old := held[c.ID]; old != nil && sameJSON(*old, c) {
				continue
			}
			add = append(add, draftLine{ID: c.ID, Comment: &c})
		}
		for _, l := range stored {
			if !keep[l.ID] {
				add = append(add, draftLine{ID: l.ID, Removed: true})
			}
		}
		return add
	})
	if err != nil {
		reportStateFailure(context.Background(), "could not persist the drafts", err)
	}
}

// sameJSON reports whether a and b encode alike.
func sameJSON(a, b any) bool {
	x, errA := json.Marshal(a)
	y, errB := json.Marshal(b)
	return errA == nil && errB == nil && bytes.Equal(x, y)
}

// reportStateFailure logs review state that could not be read or written. The review opens
// regardless, so the file's own error is how a person learns the marks were not kept.
func reportStateFailure(ctx context.Context, what string, err error) {
	slog.With(attr.Component("magus")).ErrorContext(ctx, "review state not kept: "+what, attr.Error(err))
}

// loadViewed reads the persisted digest set. A failure yields an empty set, reported rather
// than returned: losing review progress is a nuisance, and failing to open a review because a
// progress file is corrupt would be worse than forgetting what was read.
func (s *Store) loadViewed() []string {
	out, err := s.LoadViewed()
	if err != nil {
		reportStateFailure(context.Background(), "read marks", err)
		return nil
	}
	return out
}

// saveViewed persists the digest set, best-effort for the same reason loadViewed is.
func (s *Store) saveViewed(digests []string) {
	if s.viewedPath == "" {
		return
	}
	vl, err := s.viewedLog()
	if err != nil {
		reportStateFailure(context.Background(), "could not persist the read marks", err)
		return
	}
	err = vl.Update(context.Background(), func(stored []viewedLine) []viewedLine {
		held := make(map[string]bool, len(stored))
		for _, l := range stored {
			held[l.Digest] = true
		}
		var add []viewedLine
		want := make(map[string]bool, len(digests))
		for _, d := range digests {
			if !held[d] && !want[d] {
				add = append(add, viewedLine{Digest: d, Viewed: true})
			}
			want[d] = true
		}
		for _, l := range stored {
			if !want[l.Digest] {
				add = append(add, viewedLine{Digest: l.Digest})
			}
		}
		return add
	})
	if err != nil {
		reportStateFailure(context.Background(), "could not persist the read marks", err)
	}
}

// LoadDrafts reads the persisted unsent remarks WITHOUT a session, for the same reason
// LoadSeenComments exists: a job in its own process has no session to read. A file that was
// never written is no error; one that cannot be read, or an older magus's drafts.json beside
// it, is.
func (s *Store) LoadDrafts() ([]diff.Comment, error) {
	if s.draftsPath == "" {
		return nil, nil
	}
	dl, err := s.draftsLog()
	if err != nil {
		return nil, fmt.Errorf("drafts: %w", err)
	}
	held, err := dl.Load()
	if err != nil {
		return nil, fmt.Errorf("drafts: %w", err)
	}
	out := make([]diff.Comment, 0, len(held))
	for _, l := range held {
		out = append(out, *l.Comment)
	}
	// An edited draft is appended again, so the file's order is not the order they were made in.
	slices.SortFunc(out, draftOrder)
	return out, nil
}

// LoadViewed reads the persisted read marks WITHOUT a session, and unlike the loader a
// session adopts them with, says when it could not. A file that was never written is no
// error: nothing has been read. A file that exists and cannot be read or decoded is, because
// the caller deciding what is unread must not take "unknown" for "none".
func (s *Store) LoadViewed() ([]string, error) {
	if s.viewedPath == "" {
		return nil, fmt.Errorf("read marks: %w", ErrNoStateDir)
	}
	vl, err := s.viewedLog()
	if err != nil {
		return nil, fmt.Errorf("read marks: %w", err)
	}
	held, err := vl.Load()
	if err != nil {
		return nil, fmt.Errorf("read marks: %w", err)
	}
	var out []string
	for _, l := range held {
		out = append(out, l.Digest)
	}
	return out, nil
}

// LoadSeenComments reads the persisted seen-comment watermark WITHOUT a session.
//
// Exported because the check-review job runs in its own process: it has no attached session to
// read, and the watermark is the only thing it needs. Reading it here rather than reconstructing
// a session is also what keeps the job from looking like a reader who opened a review.
//
// An empty set means "nothing has been read here", which is also what a workspace where nobody
// ever opened a review looks like. That is the same answer for both, and the caller wanting to
// tell them apart has to ask something else. A file that cannot be read, or an older magus's
// seen-threads.json beside it, is an error.
func (s *Store) LoadSeenComments() ([]string, error) {
	if s.seenPath == "" {
		return nil, nil
	}
	sl, err := s.seenLog()
	if err != nil {
		return nil, fmt.Errorf("seen comments: %w", err)
	}
	held, err := sl.Load()
	if err != nil {
		return nil, fmt.Errorf("seen comments: %w", err)
	}
	var ids []string
	for _, l := range held {
		ids = append(ids, l.ID)
	}
	return ids, nil
}

// loadSeen reads the persisted watermark. A failure yields an empty set, reported, for the
// reason loadViewed does: a corrupt progress file must not stop a review from opening.
func (s *Store) loadSeen() []string {
	ids, err := s.LoadSeenComments()
	if err != nil {
		reportStateFailure(context.Background(), "seen comments", err)
		return nil
	}
	return ids
}

// saveSeen adds ids to the persisted watermark, best-effort for the same reason saveViewed
// is, though a failure is logged.
//
// A union with the file as it stands, under its lock, and never a replacement: saves run
// outside s.mu, and the server and a check-review job each hold a Store over this file, so
// a set computed earlier can land last. A replacement would then mark read threads new
// again; a union cannot remove one.
func (s *Store) saveSeen(ids []string) {
	if s.seenPath == "" {
		return
	}
	ctx := context.Background()
	sl, err := s.seenLog()
	if err != nil {
		slog.With(attr.Component("magus")).WarnContext(ctx, "could not persist the review's seen threads", attr.Error(err))
		return
	}
	err = sl.Update(ctx, func(stored []seenLine) []seenLine {
		held := make(map[string]bool, len(stored))
		for _, l := range stored {
			held[l.ID] = true
		}
		var add []seenLine
		for _, id := range ids {
			if !held[id] {
				held[id] = true
				add = append(add, seenLine{ID: id})
			}
		}
		return add
	})
	if err != nil {
		slog.With(attr.Component("magus")).WarnContext(ctx, "could not persist the review's seen threads", attr.Error(err))
	}
}
