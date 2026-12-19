package journal

import (
	"slices"
	"strings"
)

// RefPrefix opens every ref magus prints and names the ref's kind: "grd" in
// grd0123456789abcdef. A prefix holds 2 to 8 lowercase letters, at least one outside a
// to f. So no prefix can be read as part of the hex digest that follows it.
type RefPrefix string

// The registered prefixes. A caller that mints or reads a ref names its prefix from
// here, never from a literal.
const (
	RefRun          RefPrefix = "out"
	RefInvocation   RefPrefix = "inv"
	RefGuardVerdict RefPrefix = "grd"
	RefMCP          RefPrefix = "mcp"
	RefToken        RefPrefix = "tok"
	RefPolicy       RefPrefix = "policy"
	RefAgent        RefPrefix = "agent"
	RefSpawn        RefPrefix = "spawn"
	RefSet          RefPrefix = "set"
	RefText         RefPrefix = "txt"
	RefSpec         RefPrefix = "spec"
)

// Valid reports whether p has the shape every prefix must: 2 to 8 lowercase letters,
// at least one of them outside a to f.
func (p RefPrefix) Valid() bool {
	return validPrefix(string(p))
}

// RefKind is one row of the ref registry. It says what a prefix addresses, where it is
// stored, how long it is kept, and which magus command reads it back.
type RefKind struct {
	Prefix RefPrefix
	// Kind names what the ref addresses, as a reader would say it: "a guard verdict".
	Kind string
	// Store is where the content lives, under a checkout's cache dir.
	Store string
	// Retention says how long the store keeps it.
	Retention string
	// Reader is the magus subcommand words that read the kind back: "query ref".
	Reader string
	// Payload marks a kind stored as a content-addressed activity payload: the prefix,
	// then the first 16 hex characters of the content's SHA-256.
	Payload bool
}

const (
	payloadStore     = "<cache>/activity/blobs/<ref>"
	payloadRetention = "while one of the newest 10000 activity calls names it"
	payloadReader    = "query ref"
)

func payloadKind(p RefPrefix, kind string) RefKind {
	return RefKind{Prefix: p, Kind: kind, Store: payloadStore, Retention: payloadRetention, Reader: payloadReader, Payload: true}
}

// refKinds is the registry, in the order a listing prints it.
var refKinds = []RefKind{
	{Prefix: RefRun, Kind: "a target run's output", Store: "<cache>/outputs/<cache key>/", Retention: "the newest 5 attempts per cache key", Reader: "query output"},
	{Prefix: RefInvocation, Kind: "an invocation's journal", Store: "<cache>/runs/<inv>.jsonl", Retention: "the newest 500 runs, at most 2 GiB", Reader: "query invocation"},
	payloadKind(RefGuardVerdict, "a guard verdict"),
	payloadKind(RefMCP, "an MCP request or response"),
	payloadKind(RefToken, "a token mint record"),
	payloadKind(RefPolicy, "a guard policy change"),
	payloadKind(RefAgent, "an agent command and its decision"),
	payloadKind(RefSpawn, "a subagent spawn"),
	payloadKind(RefSet, "a path set"),
	payloadKind(RefText, "a text body"),
	payloadKind(RefSpec, "a job spec"),
}

// RefKinds returns every registered kind, in listing order. The slice is a copy.
func RefKinds() []RefKind {
	return slices.Clone(refKinds)
}

// LookupRefKind returns the registered kind whose prefix is p.
func LookupRefKind(p RefPrefix) (RefKind, bool) {
	i := slices.IndexFunc(refKinds, func(k RefKind) bool { return k.Prefix == p })
	if i < 0 {
		return RefKind{}, false
	}
	return refKinds[i], true
}

// ClassifyRef returns the kind of ref by its prefix and the shape of what follows it. A
// payload takes 16 hex characters, a run one or more, and an invocation lowercase
// letters and digits. It reads the shape only; whether the store still holds the ref
// is the reader's question.
func ClassifyRef(ref string) (RefKind, bool) {
	if ValidPayloadRef(ref) {
		if k, ok := LookupRefKind(RefPrefix(ref[:len(ref)-refHexLen])); ok && k.Payload {
			return k, true
		}
	}
	if tail, ok := strings.CutPrefix(ref, string(RefRun)); ok && tail != "" && strings.Trim(tail, "0123456789abcdef") == "" {
		return LookupRefKind(RefRun)
	}
	if tail, ok := strings.CutPrefix(ref, string(RefInvocation)); ok && tail != "" && strings.Trim(tail, "0123456789abcdefghijklmnopqrstuvwxyz") == "" {
		return LookupRefKind(RefInvocation)
	}
	return RefKind{}, false
}

// RefKindList renders the registry as one clause for a refusal: "out (a target run's
// output), inv (an invocation's journal), ...".
func RefKindList() string {
	parts := make([]string, len(refKinds))
	for i, k := range refKinds {
		parts[i] = string(k.Prefix) + " (" + k.Kind + ")"
	}
	return strings.Join(parts, ", ")
}
