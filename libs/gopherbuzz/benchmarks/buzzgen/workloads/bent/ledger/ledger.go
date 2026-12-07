package ledger

import (
	"fmt"
	"slices"
	"strings"

	"github.com/egladman/magus/libs/gopherbuzz/benchmarks/buzzgen/workloads/natural/corpus"
)

type Entry struct {
	Account  string
	Category string
	Cents    int
}

type Account struct {
	Name    string
	Balance int
	Posted  int
	Largest int
}

type Book struct {
	Accounts   map[string]*Account
	ByCategory map[string]int
}

// Input is what one run reads.
type Input struct {
	Entries []Entry
}

func Prepare() *Input {
	r := corpus.NewRand(11)
	entries := make([]Entry, 0, 4000)
	for i := 0; i < 4000; i++ {
		cents := r.Next(50000) - 20000
		entries = append(entries, Entry{
			Account:  fmt.Sprintf("%s-%02d", corpus.Word(r), r.Next(8)),
			Category: corpus.Word(r),
			Cents:    cents,
		})
	}
	return &Input{Entries: entries}
}

func NewBook() *Book {
	return &Book{Accounts: map[string]*Account{}, ByCategory: map[string]int{}}
}

// Post is a function, not a method on Book. buzzgen lowers the method, but
// its body unwraps a nullable, and such a method does not precompile.
func Post(b *Book, e Entry) {
	acct, ok := b.Accounts[e.Account]
	if !ok {
		acct = &Account{Name: e.Account}
		b.Accounts[e.Account] = acct
	}
	acct.Balance += e.Cents
	acct.Posted++
	if abs(e.Cents) > abs(acct.Largest) {
		acct.Largest = e.Cents
	}
	b.ByCategory[e.Category] += e.Cents
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// Dollars renders cents as a signed decimal amount.
func Dollars(cents int) string {
	sign := ""
	if cents < 0 {
		sign = "-"
		cents = -cents
	}
	return fmt.Sprintf("%s%d.%02d", sign, cents/100, cents%100)
}

// Report lists every account and category in name order. It is a function
// for the reason Post is.
func Report(b *Book) string {
	names := make([]string, 0, len(b.Accounts))
	for name := range b.Accounts {
		names = append(names, name)
	}
	slices.Sort(names)
	var out strings.Builder
	total := 0
	for _, name := range names {
		acct := b.Accounts[name]
		total += acct.Balance
		out.WriteString(fmt.Sprintf("%-12s %10s %4d %10s\n", acct.Name, Dollars(acct.Balance), acct.Posted, Dollars(acct.Largest)))
	}
	categories := make([]string, 0, len(b.ByCategory))
	for category := range b.ByCategory {
		categories = append(categories, category)
	}
	slices.Sort(categories)
	for _, category := range categories {
		out.WriteString(fmt.Sprintf("%s=%s\n", category, Dollars(b.ByCategory[category])))
	}
	out.WriteString("total " + Dollars(total) + "\n")
	return out.String()
}

func Run(in *Input) int {
	book := NewBook()
	for _, e := range in.Entries {
		Post(book, e)
	}
	return corpus.Checksum(Report(book))
}
