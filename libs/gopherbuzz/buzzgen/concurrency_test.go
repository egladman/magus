package buzzgen

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type ConcurrencySuite struct{ lowering }

func TestConcurrency(t *testing.T) { suite.Run(t, new(ConcurrencySuite)) }

func (s *ConcurrencySuite) TestGoStatementRefuses() {
	s.refuses("func G() {}\n\nfunc F() { go G() }", gapGoroutine, "go statement")
}

func (s *ConcurrencySuite) TestSelectRefuses() {
	s.refuses("func F() {\n\tselect {}\n}", gapSelect, "select")
}

func (s *ConcurrencySuite) TestChannelTypeRefuses() {
	s.refuses("func F(c chan int) int { return 1 }", gapChannel, "channel chan int")
}

func (s *ConcurrencySuite) TestContextPassedAlongAgrees() {
	s.agree(`package probe

import (
	"context"
	"strconv"
)

func inner(ctx context.Context, n int) string { return "v" + strconv.Itoa(n) }

func outer(ctx context.Context, a, b int) string { return inner(ctx, a+b) + inner(context.TODO(), b) }

func Probe() string {
	return outer(context.Background(), 1, 2) + inner(context.Background(), 3)
}`)
}

func (s *ConcurrencySuite) TestContextOnMethodAndLocalAgrees() {
	s.agree(`package probe

import (
	"context"
	"strconv"
)

type Store struct { n int }

func (st *Store) Add(ctx context.Context, by int) int {
	st.n += by
	return st.n
}

func (st *Store) Twice(ctx context.Context, by int) string {
	st.Add(ctx, by)
	return strconv.Itoa(st.Add(ctx, by))
}

func Probe() string {
	ctx := context.Background()
	st := &Store{}
	return st.Twice(ctx, 4) + "," + strconv.Itoa(st.Add(ctx, 1))
}`)
}

func (s *ConcurrencySuite) TestContextFuncValueAgrees() {
	s.agree(`package probe

import (
	"context"
	"strconv"
)

func apply(f func(ctx context.Context, x int) int, ctx context.Context) int {
	return f(ctx, 5)
}

func Probe() string {
	double := func(ctx context.Context, x int) int { return x * 2 }
	return strconv.Itoa(apply(double, context.Background()) + double(context.TODO(), 1))
}`)
}

func (s *ConcurrencySuite) TestContextTimeoutRefuses() {
	s.refuses("import (\"context\"; \"time\")\n\nfunc F(ctx context.Context) { c, cancel := context.WithTimeout(ctx, time.Second); _ = c; cancel() }", languageGap("context"), "context.WithTimeout")
}

func (s *ConcurrencySuite) TestContextCancelRefuses() {
	s.refuses("import \"context\"\n\nfunc F(ctx context.Context) { c, cancel := context.WithCancel(ctx); _ = c; cancel() }", languageGap("context"), "context.WithCancel")
}

func (s *ConcurrencySuite) TestContextDoneRefuses() {
	s.refuses("import \"context\"\n\nfunc F(ctx context.Context) bool {\n\treturn ctx.Done() == nil\n}", languageGap("context"), "Context.Done")
}

func (s *ConcurrencySuite) TestContextErrRefuses() {
	s.refuses("import \"context\"\n\nfunc F(ctx context.Context) bool { return ctx.Err() == nil }", languageGap("context"), "Context.Err")
}

func (s *ConcurrencySuite) TestContextValueRefuses() {
	s.refuses("import \"context\"\n\nfunc F(ctx context.Context) bool { return ctx.Value(\"k\") == nil }", languageGap("context"), "Context.Value")
}

func (s *ConcurrencySuite) TestContextReadAsValueRefuses() {
	s.refuses("import \"context\"\n\nfunc F(ctx context.Context) { _ = ctx }", languageGap("context"), "context.Context")
}
