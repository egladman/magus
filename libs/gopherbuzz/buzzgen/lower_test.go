package buzzgen

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	buzz "github.com/egladman/magus/libs/gopherbuzz"
	buzzstd "github.com/egladman/magus/libs/gopherbuzz/std"
	"github.com/stretchr/testify/suite"
)

type LowerSuite struct {
	suite.Suite
}

func TestLower(t *testing.T) { suite.Run(t, new(LowerSuite)) }

// generate writes files into a module example.com/m, loads pkgs and lowers
// them, returning the modules by path.
func (s *LowerSuite) generate(files map[string]string, pkgs ...string) map[string]Module {
	dir := s.T().TempDir()
	s.T().Setenv("GOWORK", "off")
	s.Require().NoError(os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/m\n\ngo 1.24\n"), 0o644))
	for name, src := range files {
		path := filepath.Join(dir, name)
		s.Require().NoError(os.MkdirAll(filepath.Dir(path), 0o755))
		s.Require().NoError(os.WriteFile(path, []byte(src), 0o644))
	}
	var paths []string
	for _, p := range pkgs {
		paths = append(paths, "example.com/m/"+p)
	}
	p, err := Load(dir, Config{}, paths...)
	s.Require().NoError(err)
	modules, err := p.Generate(paths)
	s.Require().NoError(err)
	out := map[string]Module{}
	for _, m := range modules {
		out[m.Path] = m
	}
	return out
}

// run writes modules to a folder and runs driver beside them, returning
// its export got.
func (s *LowerSuite) run(modules map[string]Module, driver string) string {
	dir := s.T().TempDir()
	for _, m := range modules {
		path := filepath.Join(dir, m.Path+".buzz")
		s.Require().NoError(os.MkdirAll(filepath.Dir(path), 0o755))
		s.Require().NoError(os.WriteFile(path, []byte(m.Source), 0o644))
	}
	sess := buzz.NewSession(s.T().Context())
	s.T().Cleanup(func() { s.Require().NoError(sess.Close()) })
	buzzstd.Register(sess)
	sess.SetIncludeDirs([]string{dir})
	err := sess.Exec(s.T().Context(), driver)
	if err != nil {
		var all strings.Builder
		for _, m := range modules {
			fmt.Fprintf(&all, "--- %s.buzz\n%s", m.Path, m.Source)
		}
		s.Require().NoError(err, "%s", all.String())
	}
	return sess.Exports()["got"].String()
}

const shopSource = `package shop

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

type Cents int64

type Price = Cents

type Kind string

const (
	KindShoes Kind = "shoes"
	KindGames Kind = "games"
)

var ErrMissing = errors.New("missing")

type Item struct {
	Name string
	Kind Kind
	Ask  Price
	Tags []string
}

type Cart struct {
	items []Item
	asc   bool
}

func NewCart() *Cart { return &Cart{asc: true} }

func (c *Cart) Add(it Item) { c.items = append(c.items, it) }

func (c *Cart) Total() Cents {
	var total Cents
	for _, it := range c.items {
		total += it.Ask
	}
	return total
}

func (c *Cart) Find(name string) (Item, bool) {
	for _, it := range c.items {
		if it.Name == name && c.asc {
			return it, true
		}
	}
	return Item{}, false
}

func (c *Cart) Get(name string) (Item, error) {
	if it, ok := c.Find(name); ok {
		return it, nil
	}
	return Item{}, fmt.Errorf("item %s: %w", name, ErrMissing)
}

func Describe(c *Cart, name string) string {
	it, err := c.Get(name)
	if errors.Is(err, ErrMissing) {
		return "none: " + err.Error()
	}
	switch it.Kind {
	case KindShoes:
		return "shoes " + strings.ToUpper(it.Name)
	default:
		return fmt.Sprintf("%s costs %d", it.Name, it.Ask)
	}
}

func joinKinds(kinds []Kind) string {
	names := make([]string, 0, len(kinds))
	for _, k := range kinds {
		names = append(names, string(k))
	}
	return strings.Join(names, ",")
}

func Kinds(c *Cart) string {
	var kinds []Kind
	for _, it := range c.items {
		kinds = append(kinds, it.Kind)
	}
	return joinKinds(kinds)
}

func HasGames(c *Cart) bool {
	return slices.ContainsFunc(c.items, func(it Item) bool { return it.Kind == KindGames })
}

func Counts(c *Cart) map[string]int {
	counts := map[string]int{}
	for _, it := range c.items {
		counts[string(it.Kind)]++
	}
	return counts
}

func Cheapest(c *Cart) (best Cents) {
	for i := 0; i < len(c.items); i++ {
		if ask := c.items[i].Ask; i == 0 || ask < best {
			best = ask
		}
	}
	return
}
`

func (s *LowerSuite) TestShopLowersAndRuns() {
	modules := s.generate(map[string]string{"shop/shop.go": shopSource}, "shop")
	shop := modules["shop"]
	s.Empty(shop.Refusals)
	s.Contains(shop.Source, `fun joinKinds(kinds: mut [Kind]) > str {
    final names: mut [str] = mut [<str>];
    foreach (k in kinds) {
        names.append(k.value);
    }
    return names.join(",");
}`)
	s.Contains(shop.Source, "export enum<str> Kind {\n    none = \"\",\n    shoes = \"shoes\",\n    games = \"games\",\n}")
	s.Contains(shop.Source, "    ask: int = 0,\n", "a named scalar and its alias mirror as int")
	s.Contains(shop.Source, "    mut fun Add(it: mut Item) > void {\n        this.items.append(it);\n    }")
	s.Contains(shop.Source, "fun Get(name: str) > mut Item !> any {", "(T, error) throws")
	s.Contains(shop.Source, "fun Find(name: str) > mut Item? {", "(T, bool) is T?")
	s.Contains(shop.Source, `throw buzzgen\wrap("item {name}: {buzzgen\text(ErrMissing)}", wrapped: [ErrMissing]);`)

	got := s.run(modules, `
import "shop";

fun item(name: str, kind: shop\Kind, ask: int) > mut shop\Item {
    return mut shop\Item{ name = name, kind = kind, ask = ask, tags = mut [<str>] };
}

fun run() > str {
    final cart = shop\NewCart()!;
    cart.Add(item("boots", kind: shop\Kind.shoes, ask: 500));
    cart.Add(item("chess", kind: shop\Kind.games, ask: 250));
    return "{cart.Total()}|{shop\Describe(cart, name: "boots")}|{shop\Describe(cart, name: "chess")}|{shop\Describe(cart, name: "kite")}|{shop\HasGames(cart)}|{shop\Counts(cart)["games"]}|{shop\Kinds(cart)}|{shop\Cheapest(cart)}";
}

export final got = run();
`)
	s.Equal("750|shoes BOOTS|chess costs 250|none: item kite: missing|true|1|shoes,games|250", got)
}

func (s *LowerSuite) TestCrossPackageCallsQualify() {
	modules := s.generate(map[string]string{
		"money/money.go": `package money

type Cents int64

func Add(a, b Cents) Cents { return a + b }
`,
		"fees/fees.go": `package fees

import "example.com/m/money"

type Fee struct{ Amount money.Cents }

func Total(fees []Fee) money.Cents {
	var sum money.Cents
	for _, f := range fees {
		sum = money.Add(sum, f.Amount)
	}
	return sum
}
`,
	}, "fees", "money")
	s.Empty(modules["fees"].Refusals)
	s.Contains(modules["fees"].Source, `import "money" as money;`)
	s.Contains(modules["fees"].Source, `sum = money\Add(sum, b: f.amount);`)
	got := s.run(modules, `
import "fees";
export final got = "{fees\Total(mut [mut fees\Fee{ amount = 2 }, mut fees\Fee{ amount = 5 }])}";
`)
	s.Equal("7", got)
}

func (s *LowerSuite) TestRefusalsNameTheGap() {
	modules := s.generate(map[string]string{"r/r.go": `package r

import "sync"

type Box struct{ mu sync.Mutex; n int }

func Each(xs ...int) int { return len(xs) }

func Later(f func()) { defer f() }

func Spawn(f func()) { go f() }

func Uses() int { return Each(1, 2) }

func Fine(n int) int { return n * 2 }
`}, "r")
	r := modules["r"]
	gaps := map[string]Refusal{}
	for _, ref := range r.Refusals {
		gaps[ref.Decl] = ref
	}
	s.Equal(gapVariadic, gaps["Each"].Gap)
	s.Equal(gapDefer, gaps["Later"].Gap)
	s.Equal(gapGoroutine, gaps["Spawn"].Gap)
	s.Equal(gapRefusedCallee, gaps["Uses"].Gap, "a caller of a refused function refuses too")
	s.Equal(languageGap("sync"), gaps["type Box"].Gap)
	s.Contains(gaps["Spawn"].Message, "no goroutine")
	s.Equal([]string{"Fine"}, r.Lowered)
	s.Equal("6", s.run(modules, "import \"r\";\nexport final got = \"{r\\Fine(3)}\";\n"))
}

func (s *LowerSuite) TestValueCopyRefuses() {
	modules := s.generate(map[string]string{"v/v.go": `package v

type P struct{ X int }

func Bump(p P) P { p.X++; return p }

func Fresh() P { p := P{}; p.X = 4; return p }
`}, "v")
	v := modules["v"]
	s.Require().Len(v.Refusals, 1)
	s.Equal("Bump", v.Refusals[0].Decl)
	s.Equal(gapValueCopy, v.Refusals[0].Gap)
	s.Equal("4", s.run(modules, "import \"v\";\nexport final got = \"{v\\Fresh().x}\";\n"))
}

const ledgerSource = `package ledger

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

var ErrEmpty = errors.New("empty")

type Entry struct {
	Label string
	Cents int
}

type Ledger struct {
	Entries []Entry
	ByLabel map[string]int
	Closed  bool
}

func New() *Ledger {
	return &Ledger{ByLabel: map[string]int{}}
}

func (l *Ledger) Post(label string, cents int) error {
	if l.Closed {
		return errors.New("closed")
	}
	if label == "" {
		return ErrEmpty
	}
	l.Entries = append(l.Entries, Entry{Label: label, Cents: cents})
	l.ByLabel[label] += cents
	return nil
}

func Parse(l *Ledger, line string) error {
	parts := strings.Split(line, "=")
	if len(parts) != 2 {
		return fmt.Errorf("line %s: want label=cents", line)
	}
	cents, err := strconv.Atoi(parts[1])
	if err != nil {
		return fmt.Errorf("line %s: %w", line, err)
	}
	return l.Post(strings.TrimSpace(parts[0]), cents)
}

func Labels(l *Ledger) []string {
	var labels []string
	for label := range l.ByLabel {
		labels = append(labels, label)
	}
	slices.Sort(labels)
	return labels
}

func Sum(l *Ledger, keep func(Entry) bool) int {
	sum := 0
	for i, e := range l.Entries {
		if i >= 0 && keep(e) {
			sum += e.Cents
		}
	}
	return sum
}

func Big(l *Ledger, floor int) int {
	return Sum(l, func(e Entry) bool { return e.Cents >= floor })
}

func Grade(cents int) string {
	switch {
	case cents < 0:
		return "debit"
	case cents == 0:
		return "zero"
	}
	if cents > 1000 {
		return "large"
	} else if cents > 100 {
		return "medium"
	}
	return "small"
}

func Tail(l *Ledger, n int) []Entry {
	if n > len(l.Entries) {
		n = len(l.Entries)
	}
	return l.Entries[len(l.Entries)-n:]
}

func Has(l *Ledger, label string) bool {
	_, ok := l.ByLabel[label]
	return ok
}

func Try(l *Ledger, line string) string {
	if err := Parse(l, line); err != nil {
		if errors.Is(err, ErrEmpty) {
			return "empty"
		}
		return "bad: " + err.Error()
	}
	return "ok"
}

func Countdown(n int) string {
	var b []string
	for n > 0 {
		n--
		if n == 2 {
			continue
		}
		b = append(b, strconv.Itoa(n))
	}
	return strings.Join(b, " ")
}
`

func (s *LowerSuite) TestLedgerLowersAndRuns() {
	modules := s.generate(map[string]string{"ledger/ledger.go": ledgerSource}, "ledger")
	ledger := modules["ledger"]
	s.Empty(ledger.Refusals)
	s.Contains(ledger.Source, "mut fun Post(label: str, cents: int) > void !> any {", "an error-only result throws")
	s.Contains(ledger.Source, "fun Has(l: mut Ledger, label: str) > bool {")

	got := s.run(modules, `
import "ledger";

fun run() > str {
    final l = ledger\New()!;
    final tried = "{ledger\Try(l, line: "rent=1200")},{ledger\Try(l, line: " tea =30")},{ledger\Try(l, line: "=5")},{ledger\Try(l, line: "nope")}";
    return "{tried}|{ledger\Try(l, line: "x=y")}|{ledger\Labels(l).join(",")}|{ledger\Big(l, floor: 100)}|{ledger\Grade(1200)} {ledger\Grade(0)} {ledger\Grade(150)}|{ledger\Tail(l, n: 1)[0].label}|{ledger\Has(l, label: "tea")}{ledger\Has(l, label: "x")}|{ledger\Countdown(4)}";
}

export final got = run();
`)
	s.Equal(`ok,ok,empty,bad: line nope: want label=cents|bad: line x=y: strconv.Atoi: parsing "y": invalid syntax|rent,tea|1200|large zero medium|tea|truefalse|3 1 0`, got)
}
