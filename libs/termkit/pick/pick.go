package pick

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/egladman/magus/libs/termkit"
	"github.com/egladman/magus/libs/termkit/internal/cells"
)

// pickerChromeRows is what the prompt and the hint cost in rows: one above the
// list and one below it.
const pickerChromeRows = 2

// minWidth is the narrowest terminal a picker row is laid out for.
const minWidth = 20

// plain is the no-styling dim function, for a view drawing to something that
// does not want color.
func plain(s string) string { return s }

// pickerHint is the way out, drawn on the prompt line. Short enough to sit
// beside a filter on a narrow terminal, and stating the two things a reader
// cannot discover by looking: how to leave, and how to clear what they typed.
const pickerHint = "[esc] cancel  [ctrl-u] clear"

// manyHint is a multi-select's way out, and the two keys a single pick lacks:
// Tab marks, and Enter only confirms what is marked.
const manyHint = "[tab] mark  [enter] done  [esc] cancel  [ctrl-u] clear"

// ErrAborted is returned when the user presses ESC, Ctrl-C, or Ctrl-D.
var ErrAborted = errors.New("picker: aborted")

// Options configures a single Pick call.
type Options struct {
	// Prompt is the label drawn before the filter input (e.g. "project").
	Prompt string
	// InitialFilter pre-populates the filter string. The picker filters
	// items against it on first paint.
	InitialFilter string
	// Initial is the index in items that should be highlighted on first
	// paint when the post-filter list is non-empty and contains it.
	Initial int
	// MaxRows caps the visible window of matches. Defaults to 10.
	MaxRows int
	// Query replaces the built-in substring filter with a live lookup, called
	// once per change to the filter text and expected to return the items to
	// show, best first.
	//
	// It exists so a picker can search something larger than the list it was
	// opened with: the knowledge graph rather than the projects a caller can
	// enumerate up front. The caller keeps the mapping from label back to
	// meaning; this type only draws strings.
	//
	// Nil keeps the substring filter, right for an already-complete list.
	//
	// It takes the picker's context and may fail: it is called once per
	// keystroke from inside the input loop, so a lookup that hangs freezes the
	// prompt, and one that errors used to be indistinguishable from one that
	// legitimately matched nothing.
	Query func(ctx context.Context, filter string) ([]string, error) `buzz:"-"`
}

// Pick blocks until the user selects an item or aborts. On success it returns
// the index into the original items slice. On abort it returns -1 and
// ErrAborted.
//
// Takes its descriptors and probe like every other entry point in this package
// rather than reaching for os.Stdin and os.Stderr itself. It was the one
// interactive view a test could not redirect, which is exactly backwards for
// the one that reads keys.
func One(ctx context.Context, in *os.File, out io.Writer, p termkit.Probe, items []string, opts Options) (int, error) {
	if len(items) == 0 && opts.Query == nil {
		return -1, errors.New("picker: no items")
	}
	s := newSession(items, opts, out, p)
	if err := s.run(ctx, in); err != nil {
		return -1, err
	}
	return s.chosen, nil
}

// Many blocks until the user marks one or more items and confirms, or aborts.
// On success it returns the marked indices into items, ascending. On abort it
// returns nil and ErrAborted.
//
// Tab marks or unmarks the highlighted row and moves down; Enter confirms. A
// mark survives a change of filter, so a reader can narrow to one group, mark
// it, and narrow to the next. Enter with nothing marked does nothing rather
// than taking the highlighted row: a multi-select that guessed would turn a
// reader who had not yet marked anything into one who chose. marked are the
// indices marked on first paint.
//
// opts.Query is refused: a live query replaces the list on every keystroke, so
// an index marked under one filter would name a different item under the next.
func Many(ctx context.Context, in *os.File, out io.Writer, p termkit.Probe, items []string, opts Options, marked []int) ([]int, error) {
	if opts.Query != nil {
		return nil, errors.New("picker: a multi-select takes no live query")
	}
	if len(items) == 0 {
		return nil, errors.New("picker: no items")
	}
	s := newSession(items, opts, out, p)
	if err := s.markAll(marked); err != nil {
		return nil, err
	}
	if err := s.run(ctx, in); err != nil {
		return nil, err
	}
	return s.markedIndices(), nil
}

// newSession is a session ready to draw: options defaulted, nothing filtered yet.
// marked is nil for a single pick, which is what tells the two modes apart.
func newSession(items []string, opts Options, out io.Writer, p termkit.Probe) *session {
	if opts.MaxRows <= 0 {
		opts.MaxRows = 10
	}
	return &session{
		items:   items,
		opts:    opts,
		filter:  opts.InitialFilter,
		out:     out,
		probe:   p,
		view:    termkit.NewInlineView(out, p),
		mouseOK: true,
	}
}

// run draws the picker and reads events until one ends it, leaving the answer in
// s.chosen or s.marked.
func (s *session) run(ctx context.Context, in *os.File) error {
	// One input session for keys AND mouse. The picker used to decode keys
	// itself, which meant two decoders in one package disagreeing about which
	// control bytes exist: Ctrl-N and Ctrl-P were documented here and dropped
	// on the floor, because they are below 0x20 and fell through to "printable".
	input, err := termkit.OpenInput(in, s.out, s.probe)
	if err != nil {
		return fmt.Errorf("picker: %w", err)
	}
	defer func() { _ = input.Close() }()

	s.queryRow = func() (int, bool) {
		row, _, ok := input.CursorPosition()
		return row, ok
	}
	if err := s.refilter(ctx); err != nil {
		return fmt.Errorf("picker: %w", err)
	}
	s.cursor = s.findInitial()
	s.draw()
	defer s.cleanup()

	for {
		ev, err := input.Read(ctx)
		if err != nil {
			// A cancelled context is not the user aborting: a caller that
			// stopped the run wants ctx.Err(), and reporting ErrAborted here
			// would say the reader declined a choice they were never offered.
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			return ErrAborted
		}
		done, err := s.handle(ctx, ev)
		if err != nil || done {
			return err
		}
	}
}

// handle applies one event, reporting whether it ended the picker. An error is
// an abort or a failed query.
func (s *session) handle(ctx context.Context, ev termkit.Event) (bool, error) {
	if ev.Kind == termkit.EventMouse {
		return s.handleMouse(ev), nil
	}
	switch ev.Key {
	case termkit.KeyEnter:
		return s.confirm(), nil
	case termkit.KeyEscape, termkit.KeyCtrlC, termkit.KeyCtrlD:
		return true, ErrAborted
	case termkit.KeyTab:
		if s.marked == nil || len(s.matches) == 0 {
			return false, nil
		}
		s.toggle(s.cursor)
		s.cursor = (s.cursor + 1) % len(s.matches)
	case termkit.KeyUp, termkit.KeyCtrlP:
		if len(s.matches) > 0 {
			s.cursor = (s.cursor - 1 + len(s.matches)) % len(s.matches)
		}
	case termkit.KeyDown, termkit.KeyCtrlN:
		if len(s.matches) > 0 {
			s.cursor = (s.cursor + 1) % len(s.matches)
		}
	case termkit.KeyBackspace:
		if len(s.filter) == 0 {
			return false, nil
		}
		// Strip one rune.
		rs := []rune(s.filter)
		if err := s.setFilter(ctx, string(rs[:len(rs)-1])); err != nil {
			return true, err
		}
	case termkit.KeyCtrlU:
		if err := s.setFilter(ctx, ""); err != nil {
			return true, err
		}
	case termkit.KeyRune:
		if err := s.setFilter(ctx, s.filter+string(ev.Rune)); err != nil {
			return true, err
		}
	case termkit.KeyLeft, termkit.KeyPageDown, termkit.KeyPageUp, termkit.KeyRight, termkit.KeyUnknown:
		return false, nil
	}
	s.draw()
	return false, nil
}

// handleMouse applies a mouse event, reporting whether it ended the picker.
func (s *session) handleMouse(ev termkit.Event) bool {
	i, hit := s.matchAt(ev.Row)
	if !hit {
		// Off the list. Deliberately not a choice and not an abort: a
		// stray click must never pick something, least of all something
		// the pointer was not even over.
		return false
	}
	if ev.Motion {
		// Hovering moves the highlight, so what a click would take is
		// never a guess.
		s.hover(i)
		return false
	}
	// Left button only, which also means the WHEEL is left alone. The
	// wheel is how a reader scrolls their own transcript, and magus
	// does not take it in any view: a picker that swallowed it
	// would break scrollback for the seconds it is open, which is the
	// behavior that makes other tools unusable inside tmux.
	if !ev.Press || ev.Button != termkit.MouseLeft {
		return false
	}
	s.cursor = i
	if s.marked != nil {
		// A click marks in a multi-select; only Enter confirms, so a double
		// click cannot end it with a set the reader did not look over.
		s.toggle(i)
		s.draw()
		return false
	}
	if ev.Clicks == 2 {
		s.chosen = s.matches[s.cursor]
		return true
	}
	s.draw()
	return false
}

// confirm takes the answer Enter gives, reporting whether there is one.
func (s *session) confirm() bool {
	if s.marked != nil {
		return len(s.marked) > 0
	}
	if len(s.matches) == 0 {
		return false
	}
	s.chosen = s.matches[s.cursor]
	return true
}

// setFilter replaces the filter text and refilters, moving the highlight to the
// best match.
func (s *session) setFilter(ctx context.Context, filter string) error {
	s.filter = filter
	if err := s.refilter(ctx); err != nil {
		return fmt.Errorf("picker: %w", err)
	}
	s.cursor = 0
	return nil
}

// toggle marks or unmarks the item drawn at match index i.
func (s *session) toggle(i int) {
	idx := s.matches[i]
	if s.marked[idx] {
		delete(s.marked, idx)
		return
	}
	s.marked[idx] = true
}

// markAll starts a multi-select with indices marked, refusing one outside items.
func (s *session) markAll(indices []int) error {
	s.marked = make(map[int]bool, len(indices))
	for _, idx := range indices {
		if idx < 0 || idx >= len(s.items) {
			return fmt.Errorf("picker: marked index %d is outside the %d items", idx, len(s.items))
		}
		s.marked[idx] = true
	}
	return nil
}

// markedIndices is the marked set, ascending.
func (s *session) markedIndices() []int {
	out := make([]int, 0, len(s.marked))
	for idx := range s.items {
		if s.marked[idx] {
			out = append(out, idx)
		}
	}
	return out
}

// RenderPick returns the block a picker WOULD draw for the given state, without
// opening a terminal or running an input loop.
//
// For the documentation renderer, which publishes pictures of this picker: a
// hand-written imitation drifts from the real thing silently, and the drift
// gate cannot see it because it compares the renderer against itself. Driving
// the real composition means a change to the picker's frame shows up in the
// docs as a stale-SVG failure.
func Render(out io.Writer, p termkit.Probe, items []string, opts Options, filter string, cursor int) string {
	if opts.MaxRows <= 0 {
		opts.MaxRows = 10
	}
	s := &session{items: items, opts: opts, filter: filter, out: out, probe: p}
	return s.still(cursor)
}

// RenderMany returns the block a multi-select WOULD draw with marked marked, the
// counterpart of [Render] for [Many]. An index outside items is ignored, since a
// still picture has no caller to report it to.
func RenderMany(out io.Writer, p termkit.Probe, items []string, opts Options, marked []int, filter string, cursor int) string {
	if opts.MaxRows <= 0 {
		opts.MaxRows = 10
	}
	opts.Query = nil
	s := &session{items: items, opts: opts, filter: filter, out: out, probe: p, marked: map[int]bool{}}
	for _, idx := range marked {
		if idx >= 0 && idx < len(items) {
			s.marked[idx] = true
		}
	}
	return s.still(cursor)
}

// still is the one frame Render and RenderMany draw.
func (s *session) still(cursor int) string {
	// Background: this renders one frame for the docs and never loops, so there
	// is nothing to cancel. A Query that fails here is reported as no matches,
	// which is what a still picture of an empty result should show anyway.
	_ = s.refilter(context.Background())
	if cursor >= 0 && cursor < len(s.matches) {
		s.cursor = cursor
	}
	return s.frame()
}

type session struct {
	items   []string
	opts    Options
	filter  string
	matches []int // indices into items, post-filter
	cursor  int   // index into matches
	out     io.Writer
	probe   termkit.Probe
	view    *termkit.InlineView
	// chosen is a single pick's answer, an index into items.
	chosen int
	// marked is a multi-select's marked items, keyed by index into items. Nil
	// for a single pick, which is what tells the two modes apart.
	marked map[int]bool

	// start and visible describe the window the last draw showed, so a click
	// coordinate can be mapped back to the match it landed on.
	start, visible int
	// promptRow is the absolute terminal row of the prompt line, learned by
	// asking the terminal. mouseOK goes false the first time it will not say,
	// and stays false: re-asking a terminal that does not answer would cost the
	// timeout on every keystroke and make the picker feel broken.
	promptRow int
	mouseOK   bool
	// queryRow asks the terminal for the cursor row. A field so a test can
	// count the round trips, which is the thing worth counting: each one is a
	// full RTT to the terminal, and over ssh that is tens of milliseconds.
	queryRow func() (int, bool)
	// lastHeight is the terminal height the position was last anchored
	// against. A change means the window was resized and the arithmetic below
	// no longer describes reality.
	lastHeight int
}

// filterIndices returns the indices of items matching filter under the
// AND-substring rule.
func filterIndices(items []string, filter string) []int {
	tokens := strings.Fields(strings.ToLower(filter))
	out := make([]int, 0, len(items))
	for i, it := range items {
		lc := strings.ToLower(it)
		ok := true
		for _, t := range tokens {
			if !strings.Contains(lc, t) {
				ok = false
				break
			}
		}
		if ok {
			out = append(out, i)
		}
	}
	return out
}

func (s *session) refilter(ctx context.Context) error {
	if s.opts.Query == nil {
		s.matches = filterIndices(s.items, s.filter)
		return nil
	}
	// A live query REPLACES the item list rather than narrowing it, so the
	// indices the picker returns have to index the new list. Keeping items and
	// matches in step here is what lets the rest of the session stay identical
	// for both modes.
	items, err := s.opts.Query(ctx, s.filter)
	if err != nil {
		return err
	}
	s.items = items
	s.matches = make([]int, len(s.items))
	for i := range s.items {
		s.matches[i] = i
	}
	return nil
}

func (s *session) findInitial() int {
	for j, idx := range s.matches {
		if idx == s.opts.Initial {
			return j
		}
	}
	return 0
}

func (s *session) draw() {
	before := s.view.Lines()
	s.view.Paint(s.frame())
	s.reposition(before, s.view.Lines())
}

// frame composes the block: the visible window of matches, then the prompt.
//
// It returns a string rather than writing it, so [InlineView] can compare it
// against what is already on screen and rewrite only the lines that differ.
// Typing changes every row and costs what it always did; moving the highlight
// changes two rows, and now costs two.
func (s *session) frame() string {
	var b strings.Builder
	maxRows := s.maxRows()
	visible := maxRows
	if visible > len(s.matches) {
		visible = len(s.matches)
	}
	// Window the visible slice around the cursor.
	start := 0
	if s.cursor >= maxRows {
		start = s.cursor - maxRows + 1
	}
	end := start + visible
	if end > len(s.matches) {
		end = len(s.matches)
		start = end - visible
		if start < 0 {
			start = 0
		}
	}
	s.start, s.visible = start, visible

	prompt := s.opts.Prompt
	if prompt == "" {
		prompt = "filter"
	}
	// Plain rows, no frame: a drag selection over the list copies the items and
	// nothing else.
	width := s.rowWidth()
	dim := plain
	if termkit.WantsColor(s.out, s.probe) {
		dim = func(t string) string { return termkit.Colorize(t, termkit.SGRDim) }
	}
	hint := pickerHint
	if s.marked != nil {
		prompt = fmt.Sprintf("%s (%d of %d marked)", prompt, len(s.marked), len(s.items))
		hint = manyHint
	}
	b.WriteString(cells.Clip(fmt.Sprintf("%s: %s_", prompt, s.filter), width))
	b.WriteString("\n")
	for i := start; i < end; i++ {
		idx := s.matches[i]
		marker := "  "
		if i == s.cursor {
			marker = termkit.SelectMark + " "
		}
		if s.marked != nil {
			if s.marked[idx] {
				marker += "[x] "
			} else {
				marker += "[ ] "
			}
		}
		b.WriteString(cells.Clip(marker+s.items[idx], width))
		b.WriteString("\n")
	}
	if len(s.matches) == 0 && maxRows > 0 {
		b.WriteString("  (no matches)\n")
		s.visible = 1
	}
	b.WriteString(dim(cells.Clip(hint, width)))
	return b.String()
}

// rowWidth is the columns a picker row has for its own text: the terminal less
// the column held back from the wrap.
func (s *session) rowWidth() int {
	w, ok := s.width()
	if !ok || w < minWidth {
		w = minWidth
	}
	return w - 1
}

// reposition keeps track of where the prompt line is after a redraw, asking the
// terminal only when it has to.
//
// It has to exactly once. Every later move is ARITHMETIC: the block is redrawn
// from where the old one started, so the prompt lands `newLines-oldLines` rows
// away, clamped to the last row when growing pushed the screen up.
//
// The round trip it avoids is a full RTT over ssh, and the block changes height
// on any keystroke that filters past the visible rows, so querying per redraw
// put an RTT of lag on most of the typing, on the connection where lag is
// already the problem.
//
// optimization: derive the prompt row instead of asking the terminal for it.
//
//	measured: TestSessionAsksTheTerminalOnlyOnce pins one query per session
//	          where the old code issued one per height change; the query costs
//	          149us on a local pty and a full RTT remotely.
//	trade-off: the row is derived, so any movement this model does not predict
//	          goes unnoticed until a resize re-anchors it. The model covers the
//	          only two causes - the block changing height, and growing at the
//	          bottom scrolling the screen.
func (s *session) reposition(oldLines, newLines int) {
	if !s.mouseOK {
		return
	}
	height, ok := s.height()
	if !ok {
		return
	}
	if s.promptRow == 0 || height != s.lastHeight {
		// First draw, or the window was resized and the arithmetic no longer
		// describes anything. Re-anchor against the terminal.
		s.lastHeight = height
		s.locate()
		return
	}
	row := s.promptRow + (newLines - oldLines)
	if row > height {
		// Growing at the bottom scrolled the screen, so the prompt is on the
		// last row and everything above it moved up.
		row = height
	}
	s.promptRow = row
}

// maxRows is how many items the window may show, bounded by what the terminal
// can actually display.
//
// Without the bound, a terminal shorter than the configured rows makes
// [InlineView.Paint] refuse the block and the picker draw NOTHING while still in
// a raw-mode read loop, indistinguishable from a hung process, on an eleven-row
// split pane rather than an exotic case.
//
// Two rows are held back: one for the prompt, and one so the block stays strictly
// shorter than the screen, which is what makes redrawing in place possible.
func (s *session) maxRows() int {
	max := s.opts.MaxRows
	height, ok := s.height()
	if !ok {
		return max
	}
	// The box's two rules come out of the budget as well as the row the caller
	// is standing on. Without that a short terminal drew a list that did not
	// fit, pushing its own prompt off the top, which reads as the picker
	// having hung rather than as a window being small.
	if limit := height - 1 - pickerChromeRows; max > limit {
		max = limit
	}
	if max < 0 {
		max = 0
	}
	return max
}

// height reports the terminal's height. A local ioctl, not a round trip, so it
// is safe to ask on every redraw.
// width reports the terminal's column count, for deciding whether an optional
// piece of the prompt line fits. Sibling of height.
func (s *session) width() (int, bool) {
	if s.probe == nil {
		return 0, false
	}
	fd, ok := termkit.Fd(s.out)
	if !ok {
		return 0, false
	}
	w, _, err := s.probe.Size(fd)
	if err != nil || w <= 0 {
		return 0, false
	}
	return w, true
}

func (s *session) height() (int, bool) {
	if s.probe == nil {
		return 0, false
	}
	fd, ok := termkit.Fd(s.out)
	if !ok {
		return 0, false
	}
	_, h, err := s.probe.Size(fd)
	if err != nil || h <= 0 {
		return 0, false
	}
	return h, true
}

// hover moves the highlight to i, redrawing only if it actually moved.
//
// The guard is the whole point: any-event tracking reports EVERY cell crossed
// and a row is many cells wide, so a sweep across one item would repaint the list
// once per column with identical bytes.
//
// optimization: skip the redraw when the highlight did not move.
//
//	measured: BenchmarkPickerMouseSweep 41.12k -> 4.626k B_written/sweep
//	          (-88.8%), 50.50us -> 23.12us sec/op (benchstat, n=8).
//	trade-off: none. The skipped redraws produced byte-identical output; what
//	          is saved is the terminal parsing and rendering them, and on a
//	          remote link, carrying them.
func (s *session) hover(i int) {
	if i == s.cursor {
		return
	}
	s.cursor = i
	s.draw()
}

// locate asks the terminal where the prompt line ended up, which is what makes
// a click resolvable against a view drawn wherever the cursor happened to be.
func (s *session) locate() {
	if s.queryRow == nil || !s.mouseOK {
		return
	}
	row, ok := s.queryRow()
	if !ok {
		s.mouseOK = false
		return
	}
	s.promptRow = row
}

// matchAt maps an absolute terminal row to the match index drawn on it, if any.
//
// Items sit directly above the prompt line, so the topmost is `visible` rows up
// from it. A click on the prompt, or anywhere off the block, matches nothing,
// and must not be treated as a selection.
func (s *session) matchAt(row int) (int, bool) {
	if !s.mouseOK || s.visible == 0 || len(s.matches) == 0 {
		return 0, false
	}
	offset := row - (s.promptRow - s.visible)
	if offset < 0 || offset >= s.visible {
		return 0, false
	}
	i := s.start + offset
	if i < 0 || i >= len(s.matches) {
		return 0, false
	}
	return i, true
}

func (s *session) cleanup() {
	// Erase our drawing so the parent terminal looks like the picker never ran.
	// The caller prints whatever permanent output it wants.
	_ = s.view.Clear()
}
