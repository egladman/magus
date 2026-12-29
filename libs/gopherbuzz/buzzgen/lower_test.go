package buzzgen

import (
	"fmt"
	"go/types"
	"os"
	"path/filepath"
	"strings"
	"testing"

	buzz "github.com/egladman/magus/libs/gopherbuzz"
	buzzstd "github.com/egladman/magus/libs/gopherbuzz/std"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/suite"
)

type LowerSuite struct {
	lowering
}

func TestLower(t *testing.T) { suite.Run(t, new(LowerSuite)) }

// generate lowers pkgs with the base registry.
func (s *lowering) generate(files map[string]string, pkgs ...string) map[string]Module {
	return s.generateWith(Base(), files, pkgs...)
}

// generateWith writes files into a module example.com/m, loads pkgs and
// lowers them. Runtime modules use their own import paths.
func (s *lowering) generateWith(r Registry, files map[string]string, pkgs ...string) map[string]Module {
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
	modules, err := p.Generate(paths, r)
	s.Require().NoError(err)
	out := map[string]Module{}
	for _, m := range modules {
		key := strings.TrimPrefix(m.Package, "example.com/m/")
		if key == "" {
			key = m.Path
		}
		out[key] = m
	}
	return out
}

// run writes modules to a folder and runs driver beside them, returning
// its export got.
func (s *lowering) run(modules map[string]Module, driver string) string {
	return s.runBeside(modules, nil, driver)
}

func (s *lowering) session(modules map[string]Module, host map[string]string) *buzz.Session {
	dir := s.T().TempDir()
	for path, src := range host {
		s.Require().NoError(os.WriteFile(filepath.Join(dir, path+".buzz"), []byte(src), 0o644))
	}
	for _, m := range modules {
		path := filepath.Join(dir, m.Path+".buzz")
		s.Require().NoError(os.MkdirAll(filepath.Dir(path), 0o755))
		s.Require().NoError(os.WriteFile(path, []byte(m.Source), 0o644))
	}
	sess := buzz.NewSession(s.T().Context())
	t := s.T()
	t.Cleanup(func() { assert.NoError(t, sess.Close()) })
	buzzstd.Register(sess)
	sess.SetIncludeDirs([]string{dir})
	return sess
}

// runBeside is run with host, the Buzz modules a host already has, by path.
func (s *lowering) runBeside(modules map[string]Module, host map[string]string, driver string) string {
	sess := s.session(modules, host)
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

func (s *LowerSuite) TestSameNameInSeparateDirectories() {
	modules := s.generate(map[string]string{
		"one/search/a.go": "package search\nfunc Count() int { return len(make([]int, 2)) }",
		"two/search/b.go": "package search\nfunc Count() int { return len(make([]int, 3)) }",
	}, "one/search", "two/search")
	s.Equal("5", s.run(modules, `
import "one/search/gen/search" as first;
import "two/search/gen/search" as second;

export final got = "{first\Count() + second\Count()}";
`))
}

func (s *LowerSuite) TestShopLowersAndRuns() {
	modules := s.generate(map[string]string{"shop/shop.go": shopSource}, "shop")
	shop := modules["shop"]
	s.Empty(shop.Refusals)
	s.Contains(shop.Source, `fun joinKinds(kinds: mut [Kind]) > str {
    final names: mut [str] = shopShim\makeSlice::<str>(0, capacity: kinds.len(), zero: "");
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
	s.Contains(shop.Source, `throw shopShim\wrap("item {name}: {shopShim\text(ErrMissing)}", wrapped: [ErrMissing]);`)

	got := s.run(modules, `
import "shop/gen/shop";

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
	s.Equal("fees/gen/fees", modules["fees"].Path)
	s.Contains(modules["fees"].Source, `import "money/gen/money" as money;`)
	s.Contains(modules["fees"].Source, `sum = money\Add(sum, b: f.amount);`)
	got := s.run(modules, `
import "fees/gen/fees";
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
	s.Equal("6", s.run(modules, "import \"r/gen/r\";\nexport final got = \"{r\\Fine(3)}\";\n"))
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
	s.Equal("4", s.run(modules, "import \"v/gen/v\";\nexport final got = \"{v\\Fresh().x}\";\n"))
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
import "ledger/gen/ledger";

fun run() > str {
    final l = ledger\New()!;
    final tried = "{ledger\Try(l, line: "rent=1200")},{ledger\Try(l, line: " tea =30")},{ledger\Try(l, line: "=5")},{ledger\Try(l, line: "nope")}";
    return "{tried}|{ledger\Try(l, line: "x=y")}|{ledger\Labels(l).join(",")}|{ledger\Big(l, floor: 100)}|{ledger\Grade(1200)} {ledger\Grade(0)} {ledger\Grade(150)}|{ledger\Tail(l, n: 1)[0].label}|{ledger\Has(l, label: "tea")}{ledger\Has(l, label: "x")}|{ledger\Countdown(4)}";
}

export final got = run();
`)
	s.Equal(`ok,ok,empty,bad: line nope: want label=cents|bad: line x=y: strconv.Atoi: parsing "y": invalid syntax|rent,tea|1200|large zero medium|tea|truefalse|3 1 0`, got)
}

// hostRegistry is what a host adds to the base: its own Buzz module kit,
// which already declares Clock and stamp.
type hostRegistry struct{}

func (hostRegistry) Declare(pkg *types.Package) string {
	return "export fun appVersion() > str {\n    return \"1\";\n}\n"
}

func (hostRegistry) FileName(pkg *types.Package) string { return pkg.Name() + "lication" }

func (hostRegistry) registry() Registry {
	return Base().Extend(Registry{
		Types: []TypeMapper{TypeTable{
			"example.com/m/host.Clock": {Name: `kit\Clock`, Zero: `kit\Clock{}`, Import: "kit"},
		}},
		Calls: []CallMapper{CallTable{
			"example.com/m/host.Stamp":      {Expr: `kit\stamp($1)`, Import: "kit"},
			"example.com/m/host.Clock.Zone": {Expr: "$0.zone"},
		}},
		Declarers: []Declarer{hostRegistry{}},
		Placer:    hostRegistry{},
	})
}

var hostFiles = map[string]string{
	"host/host.go": `package host

type Clock struct{ zone string }

func Stamp(c Clock) string { return c.zone }

func (c Clock) Zone() string { return c.zone }
`,
	"app/app.go": `package app

import (
	"strings"

	"example.com/m/host"
)

func Greet(c host.Clock, name string) string {
	return host.Stamp(c) + " " + strings.ToUpper(name) + c.Zone()
}
`,
}

func (s *LowerSuite) TestARegistryMapsHostTypesAndCalls() {
	modules := s.generateWith(hostRegistry{}.registry(), hostFiles, "app")
	app := modules["app"]
	s.Empty(app.Refusals)
	s.Equal("app/gen/application", app.Path, "the Placer names the file, and it stays in gen")
	s.Contains(app.Source, "import \"kit\";\n")
	s.Contains(app.Source, `export fun Greet(c: kit\Clock, name: str) > str {
    return kit\stamp(c) + " " + name.upper() + c.zone;
}`)
	s.Contains(app.Source, "export fun appVersion() > str {", "a Declarer's text joins the module")

	got := s.runBeside(modules, map[string]string{
		"kit": "export object Clock { zone: str = \"\" }\nexport fun stamp(c: Clock) > str { return \"t\"; }\n",
	}, `
import "app/gen/application";
import "kit";
export final got = "{application\Greet(kit\Clock{ zone = "Z" }, name: "bo")} {application\appVersion()}";
`)
	s.Equal("t BOZ 1", got)
}

func (s *LowerSuite) TestWithoutTheRegistryAHostCallRefuses() {
	modules := s.generate(hostFiles, "app")
	s.Require().Len(modules["app"].Refusals, 1)
	s.Equal("Greet", modules["app"].Refusals[0].Decl)
	s.Equal(libraryGap("example.com/m/host"), modules["app"].Refusals[0].Gap)
}

type badPlacer struct{}

func (badPlacer) FileName(*types.Package) string { return "../elsewhere" }

func (s *LowerSuite) TestAPlacerCannotLeaveGen() {
	dir := s.T().TempDir()
	s.T().Setenv("GOWORK", "off")
	s.Require().NoError(os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/m\n\ngo 1.24\n"), 0o644))
	s.Require().NoError(os.WriteFile(filepath.Join(dir, "a.go"), []byte("package a\n"), 0o644))
	p, err := Load(dir, Config{}, "example.com/m")
	s.Require().NoError(err)

	_, err = p.Generate([]string{"example.com/m"}, Registry{Placer: badPlacer{}})

	s.ErrorContains(err, `file name "../elsewhere" must be a bare name`)
}

var coinFiles = map[string]string{
	"coin/coin.go": `package coin

import (
	"fmt"
	"strconv"
	"strings"
)

type Cents int64

func (c Cents) String() string {
	sign := ""
	n := int64(c)
	if n < 0 {
		sign = "-"
		n = -n
	}
	return fmt.Sprintf("%s$%d.%02d", sign, n/100, n%100)
}

func Parse(s string) (Cents, error) {
	t := strings.TrimSpace(s)
	neg := strings.HasPrefix(t, "-")
	t = strings.TrimPrefix(t, "-")
	t = strings.TrimPrefix(t, "$")
	whole, frac, _ := strings.Cut(t, ".")
	if whole == "" && frac == "" {
		return 0, fmt.Errorf("coin: %q is not an amount", s)
	}
	if len(frac) > 2 {
		return 0, fmt.Errorf("coin: %q has more than two decimal places", s)
	}
	for len(frac) < 2 {
		frac += "0"
	}
	if whole == "" {
		whole = "0"
	}
	dollars, err := strconv.ParseUint(whole, 10, 48)
	if err != nil {
		return 0, fmt.Errorf("coin: %q is not an amount", s)
	}
	cents, err := strconv.ParseUint(frac, 10, 8)
	if err != nil {
		return 0, fmt.Errorf("coin: %q is not an amount", s)
	}
	n := Cents(dollars*100 + cents)
	if neg {
		n = -n
	}
	return n, nil
}

func Try(s string) string {
	c, err := Parse(s)
	if err != nil {
		return err.Error()
	}
	return c.String()
}

const BasisPoints = 10000

func (c Cents) Share(bp int) Cents {
	n := int64(c) * int64(bp)
	q, r := n/BasisPoints, n%BasisPoints
	if r < 0 {
		r = -r
	}
	if r*2 >= BasisPoints {
		if n < 0 {
			q--
		} else {
			q++
		}
	}
	return Cents(q)
}

type Status string

const (
	StatusListed Status = "listed"
	StatusSold   Status = "sold"
)

func (s Status) Open() bool { return s == StatusListed }

func ReadStatus(text string) Status { return Status(text) }

func Line(label string, c Cents) string {
	return fmt.Sprintf("%-6s|%5d|%v|%q", label, int64(c), c, label)
}

func Spell(words []string) string {
	var b strings.Builder
	for i, w := range words {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(strconv.Quote(w))
	}
	return b.String()
}
`,
	"fees/fees.go": `package fees

import (
	"fmt"

	"example.com/m/coin"
)

func Cut(c coin.Cents) string {
	return fmt.Sprintf("%v of %s", c.Share(1250), c)
}
`,
}

func (s *LowerSuite) TestMethodsOnScalarsLowerToFunctions() {
	modules := s.generate(coinFiles, "coin", "fees")
	coin := modules["coin"]
	s.Empty(coin.Refusals)
	s.Empty(modules["fees"].Refusals)
	s.Contains(coin.Source, "export fun CentsShare(c: int, bp: int) > int {", "a method on a named scalar is a function of its receiver")
	s.Contains(coin.Source, "export fun StatusOpen(s: Status) > bool {")
	s.Contains(coin.Source, "return Status(text)!;", "an unknown enum value stops the program")
	s.Contains(modules["fees"].Source, `coin\CentsShare(c, bp: 1250)`)

	got := s.run(modules, `
import "coin/gen/coin";
import "fees/gen/fees";

fun run() > str {
    final words = mut ["a", "b\"c"];
    final shares = "{coin\CentsShare(5, bp: 5000)}|{coin\CentsShare(-5, bp: 5000)}";
    final open = "{coin\StatusOpen(coin\ReadStatus("sold"))}{coin\StatusOpen(coin\ReadStatus("listed"))}";
    return "{coin\Try("$12.3")}|{coin\Try("-4.50")}|{coin\Try("1.234")}|{coin\Try("twelve")}|{coin\Try(" ")}|{shares}|{open}|{coin\Line("tea", c: 30)}|{coin\Spell(words)}|{fees\Cut(1000)}";
}

export final got = run();
`)
	s.Equal(`$12.30|-$4.50|coin: "1.234" has more than two decimal places|coin: "twelve" is not an amount|coin: " " is not an amount|3|-3|falsetrue|tea   |   30|$0.30|"tea"|"a" "b\"c"|$1.25 of $10.00`, got)
}

func (s *LowerSuite) TestParseUintReportsRangeAndSyntax() {
	modules := s.generate(map[string]string{"n/n.go": `package n

import "strconv"

func Read(text string) string {
	v, err := strconv.ParseUint(text, 10, 8)
	if err != nil {
		return err.Error()
	}
	return strconv.Itoa(int(v))
}

func Hex(text string) (uint64, error) { return strconv.ParseUint(text, 16, 64) }
`}, "n")
	s.Require().Len(modules["n"].Refusals, 1, "only base 10 lowers")
	s.Equal("Hex", modules["n"].Refusals[0].Decl)

	got := s.run(modules, `
import "n/gen/n";
export final got = "{n\Read("255")}|{n\Read("256")}|{n\Read("-1")}|{n\Read("")}";
`)
	s.Equal(`255|strconv.ParseUint: parsing "256": value out of range|strconv.ParseUint: parsing "-1": invalid syntax|strconv.ParseUint: parsing "": invalid syntax`, got)
}

func (s *LowerSuite) TestSeveralResultsReturnAsOneObject() {
	modules := s.generate(map[string]string{"pay/pay.go": `package pay

import (
	"errors"
	"fmt"
)

func Split(net, share int) (lister, owner int) {
	lister = net * share / 100
	return lister, net - lister
}

func Halves(net int) (int, int) { return Split(net, 50) }

func Named(net int) (low, high int) {
	low, high = Split(net, 10)
	return
}

func Checked(net, share int) (int, int, error) {
	if share > 100 {
		return 0, 0, errors.New("share over 100")
	}
	a, b := Split(net, share)
	return a, b, nil
}

func Show(net, share int) string {
	a, b, err := Checked(net, share)
	if err != nil {
		return err.Error()
	}
	c, _ := Halves(net)
	low, high := Named(net)
	return fmt.Sprintf("%d %d %d %d %d", a, b, c, low, high)
}
`}, "pay")
	pay := modules["pay"]
	s.Empty(pay.Refusals)
	s.Contains(pay.Source, `export fun Split(net: int, share: int) > obj{ lister: int, owner: int } {
    var lister: int = 0;
    lister = net * share / 100;
    return .{ lister = lister, owner = net - lister };
}`)
	s.Contains(pay.Source, "export fun Halves(net: int) > obj{ r0: int, r1: int } {", "unnamed results are named by position")
	s.Contains(pay.Source, "export fun Checked(net: int, share: int) > obj{ r0: int, r1: int } !> any {")

	got := s.run(modules, `
import "pay/gen/pay";
export final got = "{pay\Show(90, share: 30)}|{pay\Show(1, share: 101)}|{pay\Split(10, share: 20).owner}";
`)
	s.Equal("27 63 45 9 81|share over 100|8", got)
}

func BenchmarkNamespaces(b *testing.B) {
	dir := b.TempDir()
	for path, src := range map[string]string{
		"go.mod":   "module example.com/m\n\ngo 1.24\n",
		"one/a.go": "package one\nfunc Count(n int) int { return len(make([]bool, n)) }",
		"two/b.go": "package two\nfunc Count(n int) int { return len(make([]int, n)) }",
	} {
		file := filepath.Join(dir, path)
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			b.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(src), 0o644); err != nil {
			b.Fatal(err)
		}
	}
	paths := []string{"example.com/m/one", "example.com/m/two"}
	shared := "catalog"
	for label, ns := range map[string]*string{"separate": nil, "shared": &shared} {
		program, err := Load(dir, Config{Namespace: ns}, paths...)
		if err != nil {
			b.Fatal(err)
		}
		modules, err := program.Generate(paths, Base())
		if err != nil {
			b.Fatal(err)
		}
		start := func(b *testing.B) *buzz.Session {
			ctx := b.Context()
			s := buzz.NewSession(ctx, buzz.WithoutFileImports())
			if err := s.Provide(buzz.ModuleEnv{Ctx: ctx}, buzzstd.Modules...); err != nil {
				b.Fatal(err)
			}
			for _, m := range modules {
				s.SetModuleDecls(m.Path, m.Source)
			}
			if err := s.Exec(ctx, `import "one/gen/one" as left;
import "two/gen/two" as right;
export fun run() > int { return left\Count(2) + right\Count(3); }`); err != nil {
				b.Fatal(err)
			}
			return s
		}
		b.Run(label+"/open", func(b *testing.B) {
			for b.Loop() {
				if err := start(b).Close(); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run(label+"/call", func(b *testing.B) {
			s := start(b)
			defer s.Close()
			run := s.Exports()["run"]
			for b.Loop() {
				v, err := s.CallValue(b.Context(), run, nil)
				if err != nil || v.AsInt() != 5 {
					b.Fatalf("got %v, %v", v, err)
				}
			}
		})
	}
}
