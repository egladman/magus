package disk

import (
	"time"

	"github.com/egladman/magus/vcs/checkout"
)

// Options are supplied by the caller independently of any rows it confirms.
type Options struct {
	KeepRecent time.Duration
	Include    []string
	Measure    bool
}

// Item records a decision and the observations it was based on. Identity and
// Touched travel with a confirmation, outside the script's JSON report.
type Item struct {
	Kind     string   `json:"kind"`
	Name     string   `json:"name"`
	Class    string   `json:"class"`
	Reasons  []string `json:"reasons"`
	Keys     []string `json:"keys"`
	KiB      int64    `json:"kib" buzz:"kib"`
	Caches   []Cache  `json:"caches"`
	Path     string   `json:"path"`
	Branch   string   `json:"branch"`
	Tip      string   `json:"tip"`
	Identity string   `json:"-" buzz:"identity"`
	Touched  float64  `json:"-" buzz:"touched"`
	Result   string   `json:"result"`
}

// planKeys are the names disk\plan prints for the record's protection keys.
var planKeys = map[string]string{"unpublished": "unique", "used": "lease"}

// classify reads the checkout record as a plan row. The primary checkout reads as key
// main; a checkout magus neither made nor manages reads as key foreign.
func classify(rules checkout.Rules, o checkout.Observation) Item {
	rec := rules.Record(o)
	item := Item{
		Kind: "worktree", Class: "removable", Name: displayPath(o.Path, rules.Main),
		Path: o.Path, Branch: o.Branch, Tip: o.Head, Identity: o.Identity,
		KiB: -1, Caches: []Cache{}, Keys: []string{},
	}
	keep := func(key, why string) {
		item.Class = "keep"
		item.Keys = append(item.Keys, key)
		item.Reasons = append(item.Reasons, why)
	}
	if rec.Kind == checkout.KindPrimary {
		keep("main", "the main worktree, which holds the repository")
	}
	protections := rec.Protections
	if len(protections) > 0 && protections[0].Key == "own" {
		keep("own", protections[0].Reason)
		protections = protections[1:]
	}
	if !rules.Managed(o.Path) && rec.MadeBy == "" {
		keep("foreign", "outside the managed worktree directories and made by no job's fork; --include <root> names another")
	}
	for _, p := range protections {
		key := p.Key
		if renamed, ok := planKeys[key]; ok {
			key = renamed
		}
		keep(key, p.Reason)
	}
	if o.Dirty >= 0 && !o.Unborn() {
		item.Touched = float64(o.Touched.UnixMilli())
	}
	if item.Class == "removable" {
		if guardLine(rules.Own, o.Path) == "" {
			keep("quoting", "its path needs shell quoting, which the guard check does not cover")
		} else {
			item.Reasons = []string{"clean, every commit on a remote or the base, no live job, process or lock, untouched for " + checkout.Age(rules.Now.Sub(o.Touched))}
		}
	}
	return item
}
