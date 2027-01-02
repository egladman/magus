package draw

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/suite"
)

// text draws a home, a guide or a stage as numbered lines, and refuses the
// rest. A person types a number to press what is on that line.
type text struct {
	in   io.Reader
	out  io.Writer
	send func(Event)
	ids  []string
	wake chan struct{}

	mu     sync.Mutex
	posts  []func()
	closed bool
}

var (
	_ Renderer = (*text)(nil)
	_ Looper   = (*text)(nil)
)

func newText(in io.Reader, out io.Writer) *text {
	return &text{in: in, out: out, wake: make(chan struct{}, 1)}
}

func (t *text) Open(first Start, send func(Event)) error {
	t.send = send
	return t.Draw(first.Screen)
}

func (t *text) Loop(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer t.Close()
	lines := make(chan string)
	go func() {
		defer close(lines)
		for s := bufio.NewScanner(t.in); s.Scan(); {
			select {
			case lines <- s.Text():
			case <-ctx.Done():
				return
			}
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.wake:
			for _, fn := range t.posted() {
				fn()
			}
		case line, open := <-lines:
			if !open {
				return nil
			}
			n, err := strconv.Atoi(line)
			if err != nil || n < 1 || n > len(t.ids) {
				fmt.Fprintln(t.out, "Type one of the numbers.")
				continue
			}
			t.send(Event{ID: t.ids[n-1]})
		}
	}
}

func (t *text) Post(fn func()) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return
	}
	t.posts = append(t.posts, fn)
	select {
	case t.wake <- struct{}{}:
	default:
	}
}

func (t *text) posted() []func() {
	t.mu.Lock()
	defer t.mu.Unlock()
	fns := t.posts
	t.posts = nil
	return fns
}

func (t *text) Close() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.posts, t.closed = nil, true
}

func (t *text) Draw(s Screen) error {
	if s.Sheet != nil {
		return Refuse("text", "a sheet")
	}
	if s.Review != nil {
		return Refuse("text", "a review")
	}
	t.ids = nil
	fmt.Fprintln(t.out, s.Title)
	return s.Show(t)
}

func (t *text) Opening() error {
	_, err := fmt.Fprintln(t.out, "Opening")
	return err
}

func (t *text) Broken(says string) error {
	_, err := fmt.Fprintln(t.out, says)
	return err
}

func (t *text) Home(h Home) error {
	fmt.Fprintln(t.out, h.Says)
	for _, p := range h.Parts {
		for _, r := range p.Rows {
			t.press(r.ID, r.Name)
		}
	}
	if h.Next != nil {
		t.press(h.Next.ID, h.Next.Label)
	}
	return nil
}

func (t *text) Guide(g Guide) error {
	fmt.Fprintln(t.out, g.Asks)
	t.press(g.Next.ID, g.Next.Label)
	return nil
}

func (t *text) Stage(g Stage) error {
	fmt.Fprintln(t.out, g.Says.Text)
	for _, a := range g.Controls {
		t.press(a.ID, a.Label)
	}
	return nil
}

func (t *text) List(List, Detail) error { return Refuse("text", "a list") }

func (t *text) press(id, label string) {
	t.ids = append(t.ids, id)
	fmt.Fprintf(t.out, "%d. %s\n", len(t.ids), label)
}

type RendererSuite struct {
	suite.Suite
}

func TestRendererSuite(t *testing.T) {
	suite.Run(t, new(RendererSuite))
}

func home(says string) Screen {
	return Screen{Title: "Shop", Home: &Home{
		Says:  says,
		Parts: []Part{{Heading: "Now", Rows: []Row{{ID: "row-3", Name: "Chair"}}}},
		Next:  &Action{ID: "next", Label: "Begin"},
	}}
}

func (s *RendererSuite) TestARendererSendsBackWhatWasUsed() {
	var out bytes.Buffer
	var used []Event
	t := newText(strings.NewReader("1\nx\n2\n"), &out)
	s.Require().NoError(t.Open(Start{Name: "Shop", Screen: home("One waits.")}, func(e Event) {
		used = append(used, e)
		s.NoError(t.Draw(home("None wait.")))
	}))
	s.Require().NoError(t.Loop(context.Background()))
	s.Equal([]Event{{ID: "row-3"}, {ID: "next"}}, used)
	s.Equal("Shop\nOne waits.\n1. Chair\n2. Begin\nShop\nNone wait.\n1. Chair\n2. Begin\nType one of the numbers.\nShop\nNone wait.\n1. Chair\n2. Begin\n", out.String())
}

func (s *RendererSuite) TestPostRunsUntilTheWindowCloses() {
	in, typed := io.Pipe()
	t := newText(in, io.Discard)
	t.Post(func() {
		t.Post(func() { s.NoError(typed.Close()) })
	})
	s.Require().NoError(t.Open(Start{Screen: home("One waits.")}, func(Event) {}))
	s.Require().NoError(t.Loop(context.Background()))
	t.Post(func() { s.Fail("ran after the window closed") })
	s.Empty(t.posted())
}

func (s *RendererSuite) TestRefusedScreensSayWhoAndWhat() {
	t := newText(strings.NewReader(""), io.Discard)
	err := t.Draw(Screen{List: &List{Name: "Books"}, Detail: &Detail{}})
	s.Require().ErrorIs(err, ErrRefused)
	s.EqualError(err, "not drawn: the text renderer has no way to show a list")
	s.ErrorIs(t.Draw(Screen{Sheet: &Sheet{}}), ErrRefused)
}

func (s *RendererSuite) TestShapesHoldsEachTypeOnce() {
	enums, objects := Shapes()
	s.Contains(enums, reflect.TypeFor[Symbol]())
	s.Contains(objects, reflect.TypeFor[Screen]())
	s.Contains(objects, reflect.TypeFor[Event]())
	s.Contains(objects, reflect.TypeFor[Action]())
	seen := map[reflect.Type]bool{}
	for _, t := range append(enums, objects...) {
		s.False(seen[t], "%s is there twice", t)
		seen[t] = true
	}
}

func (s *RendererSuite) TestShowPicksTheOneView() {
	var out bytes.Buffer
	t := newText(strings.NewReader(""), &out)
	broken := home("One waits.")
	broken.Broken = "It broke."
	s.Require().NoError(broken.Show(t))
	s.Require().NoError(Screen{Guide: &Guide{Asks: "Which?", Next: Action{ID: "next", Label: "Next"}}}.Show(t))
	counter := Stage{Says: Line{Text: "3"}, Controls: []Action{{ID: "more", Label: "More"}}}
	s.Require().NoError(Screen{Stage: &counter}.Show(t))
	s.Equal("It broke.\nWhich?\n1. Next\n3\n2. More\n", out.String())
	s.ErrorContains(Screen{List: &List{}}.Show(t), "no list with a detail")
}
