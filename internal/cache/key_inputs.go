package cache

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/egladman/magus/internal/file"
	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/secrets"
	"github.com/egladman/magus/types"
)

// This file is the key-explanation store: the pre-hash key LINES behind a step's
// cache key, persisted once per key beside the step's attempts, plus the derived
// per-class digests and the stored-vs-live diff. The ref alone cannot be inverted
// into key components; these lines are what let `magus query output <ref> --identity`
// name a key's component classes and `describe target --cache --against <ref>`
// answer "WHY does my machine compute a different ref than CI" with the exact
// disagreeing line.

// keyInputsName is the per-key file holding the step's pre-hash key inputs as a JSON
// array: outputs/<cacheKey>/key-inputs. Deliberately NOT *.out or *.json, so the
// attempt-file scanners (resolveRef, Attempts, ListDescriptors, pruneKey) never
// mistake it for an execution record.
const keyInputsName = "key-inputs"

// envValueDigestLen truncates an env value's digest, matching the ref/class
// truncation length used elsewhere.
const envValueDigestLen = 12

// DigestEnvValues returns lines with every env value replaced by a short digest
// ("env:NAME=abc" -> "env:NAME=sha256:<12hex>"). Env values are the one key-input
// class that routinely carries material a user would not publish (tokens ride env
// vars whether or not a secret provider registered them), so the raw value never
// leaves hashStep. The store persists DIGESTED lines, and every comparison
// digests its live lines the same way, which also keeps the two sides byte-comparable
// (a registry-based redaction would fire on one machine and not the other, turning
// every secret-bearing env line into a false diff). The digest still changes when
// the value changes, so the diff names the exact variable without exposing it.
func DigestEnvValues(inputs []string) []string {
	out := make([]string, len(inputs))
	for i, line := range inputs {
		rest, ok := strings.CutPrefix(line, "env:")
		if !ok {
			out[i] = line
			continue
		}
		name, value, hasValue := strings.Cut(rest, "=")
		if !hasValue {
			out[i] = line // "env:NAME:unset" carries no value
			continue
		}
		sum := sha256.Sum256([]byte(value))
		out[i] = fmt.Sprintf("env:%s=sha256:%s", name, hex.EncodeToString(sum[:])[:envValueDigestLen])
	}
	return out
}

// PersistKeyInputs writes the step's pre-hash key inputs beside its attempts, env
// values digested (DigestEnvValues) and the result secret-redacted line-by-line as a
// second net for non-env classes. One file per cache key: the lines are a property
// of the KEY, so later attempts of the same step overwrite with identical content.
// Best-effort at the call site: an error just means a later --identity/--against has no
// lines to explain with.
func (s *OutputStore) PersistKeyInputs(ctx context.Context, cacheKey string, inputs []string) error {
	if len(inputs) == 0 {
		return nil
	}
	if err := singleSegment(cacheKey); err != nil {
		return fmt.Errorf("key inputs: %w", err)
	}
	dir := filepath.Join(s.outputsDir(), cacheKey)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	// Masked as plain text, not as the marshaled JSON: a secret containing a character
	// json escapes would not match its escaped form, and would land on disk raw.
	masked, err := MaskKeyInputs(ctx, inputs)
	if err != nil {
		return err
	}
	data, err := json.Marshal(masked)
	if err != nil {
		return err
	}
	path := filepath.Join(dir, keyInputsName)
	// Every attempt of a key writes these same lines, so a repeat is a read, not a write.
	if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, data) {
		return nil
	}
	// Not fsync'd, for the reason Persist's records are not: losing this file only
	// leaves --identity with nothing to explain.
	return file.ReplaceFile(path, data, 0o644)
}

// MaskKeyInputs is the one pipeline raw key inputs pass through before they are stored,
// shown or compared: env values digested ([DigestEnvValues]), then every registered
// secret redacted ([RedactKeyInputs]), in that order. Every site uses this rather than
// the pair, so a stored line and its live twin can never be masked differently.
func MaskKeyInputs(ctx context.Context, lines []string) ([]string, error) {
	return RedactKeyInputs(ctx, DigestEnvValues(lines))
}

// RedactKeyInputs replaces every value the run's secret resolver has registered with its
// mask, one line at a time. It is the second net behind [DigestEnvValues]: env values are
// digested by construction, but a registered credential can ride a non-env class too (an
// `arg:` line carrying `--token=<value>`, say), and nothing else strips it.
//
// BOTH sides of a comparison must pass through it. The store redacts at write, so a live
// line that skipped this differs from its redacted stored twin on every run: a phantom
// diff no edit can settle.
//
// Per line rather than over a joined blob, because a key input may itself contain a
// newline; splitting a redacted join back apart would resegment the set. It returns a
// fresh slice of the same length, holding the lines verbatim when nothing is registered,
// and fails when ctx carries no resolver.
func RedactKeyInputs(ctx context.Context, lines []string) ([]string, error) {
	out := make([]string, len(lines))
	for i, line := range lines {
		red, err := secrets.RedactString(ctx, line)
		if err != nil {
			return nil, err
		}
		out[i] = red
	}
	return out, nil
}

// KeyInputsByRef returns the stored pre-hash key inputs behind ref (step ref, unique
// prefix, or any attempt id within the step). fs.ErrNotExist when the step resolves
// but predates key input persistence.
func (s *OutputStore) KeyInputsByRef(ref string) ([]string, error) {
	path, err := s.resolveRef(ref)
	if err != nil {
		return nil, err
	}
	return readKeyInputs(filepath.Dir(path))
}

// KeyInputsByKey returns the stored pre-hash key inputs for an EXACT cache key, the
// shape a manifest records. It does not scan the store the way KeyInputsByRef must: a
// prefix search would be a slower route to the same directory, and it fails outright once
// the key's attempt blobs have been pruned away while this file remains.
func (s *OutputStore) KeyInputsByKey(cacheKey string) ([]string, error) {
	return readKeyInputs(filepath.Join(s.outputsDir(), cacheKey))
}

func readKeyInputs(dir string) ([]string, error) {
	data, err := os.ReadFile(filepath.Join(dir, keyInputsName))
	if err != nil {
		return nil, err
	}
	var lines []string
	if err := json.Unmarshal(data, &lines); err != nil {
		return nil, err
	}
	return lines, nil
}

// ClassDigest is [types.ClassDigest]: small enough for a URL fragment, while the full
// key lines (CLI side) name the exact file or variable.
type ClassDigest = types.ClassDigest

// classDigestHexLen matches the ref truncation: enough to compare, short enough to
// ride a URL fragment many times over.
const classDigestHexLen = 12

// ClassDigests folds key inputs into one digest per component class, preserving first-
// appearance order (the hash order of the key itself, so output is stable).
func ClassDigests(inputs []string) []ClassDigest {
	type acc struct {
		h     []byte
		count int
	}
	var order []string
	byClass := map[string]*acc{}
	for _, line := range inputs {
		class, _, _ := strings.Cut(line, ":")
		a, ok := byClass[class]
		if !ok {
			a = &acc{}
			byClass[class] = a
			order = append(order, class)
		}
		a.h = append(a.h, line...)
		a.h = append(a.h, '\n')
		a.count++
	}
	out := make([]ClassDigest, 0, len(order))
	for _, class := range order {
		a := byClass[class]
		sum := sha256.Sum256(a.h)
		out = append(out, ClassDigest{Class: class, Digest: hex.EncodeToString(sum[:])[:classDigestHexLen], Count: a.count})
	}
	return out
}

// splitKeyInput separates a key-input line into the input's stable IDENTITY and the
// VALUE keyed under it. A source file whose content moved has to read as ONE input
// that changed, not as a line removed and an unrelated line added, and only the
// per-class layouts written by hashStepInputs say where that boundary falls.
//
// Three classes bury a value behind a multi-part identity, so the pair boundary is the
// LAST colon: src, env, and tool, whose line reads tool:<spell>:<tool>:<token> because
// probeTools joins those three parts before hashStepInputs labels them.
//
// Six more carry a bare value straight after the class label, so the boundary is the
// class colon: keyVersion, os, arch, target, spellDefVersion, binary. Pairing them matters as
// much as pairing src does: unpaired, a bumped keyVersion reads as one line vanishing
// and an unrelated one arriving, double-counting the single thing that moved. `binary`
// was once labelled `magus`; key inputs stored under the old label are their own
// identity, so an old entry compared under --against reads as that line removed and the
// binary line added.
//
// Everything else is its own identity and can only be present or absent, which is the
// whole difference it can express: charm, arg, obs, exec and dep have no value slot at
// all, and projectPath and spell are held fixed by the (project, target) pair a
// comparison is scoped to.
func splitKeyInput(line string) (identity, value string) {
	class, rest, ok := strings.Cut(line, ":")
	if !ok {
		return line, ""
	}
	switch class {
	case "keyVersion", "os", "arch", "target", "spellDefVersion", "binary":
		return class, rest
	case "src": // src:<rel>:<contentHash>:<execBit>; the rel path may itself contain ':'
		if i := strings.LastIndexByte(rest, ':'); i > 0 {
			if j := strings.LastIndexByte(rest[:i], ':'); j > 0 {
				return "src:" + rest[:j], rest[j+1:]
			}
		}
	case "env": // env:NAME=<masked> or env:NAME:unset; both key under the variable
		if name, v, ok := strings.Cut(rest, "="); ok {
			return "env:" + name, v
		}
		if name, ok := strings.CutSuffix(rest, ":unset"); ok {
			return "env:" + name, "unset"
		}
	case "tool": // tool:<spell>:<tool>:<token>
		if i := strings.LastIndexByte(rest, ':'); i > 0 {
			return "tool:" + rest[:i], rest[i+1:]
		}
	}
	return line, ""
}

// KeyInputChange is one key input that does not agree between a recorded run's key and
// the live one.
type KeyInputChange struct {
	Class string `json:"class"` // the component class: "src", "env", "tool", ...
	Input string `json:"input"` // the input's identity: the file, variable, or tool
	// Recorded and Live are the values the two keys hashed under Input. The *Absent
	// flags separate "that key had no such input" from "it hashed an empty value":
	// classes like dep and charm carry no value slot, so appearing and disappearing is
	// the only difference they can express.
	Recorded       string `json:"recorded,omitempty"`
	RecordedAbsent bool   `json:"recorded_absent,omitempty"`
	Live           string `json:"live,omitempty"`
	LiveAbsent     bool   `json:"live_absent,omitempty"`
}

// FirstKeyInputChange reports which inputs disagree between a recorded run's key inputs
// and the live ones, in LIVE key order (inputs only the recorded key had trail behind, in
// recorded order). Live order is the order hashStepInputs writes, so the slice LEADS with
// the earliest component class (the target's own definition before its sources, sources
// before env, env before tools), which is the order a reader wants to be told about: a
// changed target definition explains a moved source hash, never the reverse. Empty exactly
// when the two sides agree.
//
// This is the one pairing rule for both comparisons; [DiffKeyInputs] projects the
// same result onto whole lines for `--against`.
//
// Both sides must already carry digested env values ([DigestEnvValues]); the store persists
// digested lines and a raw live line would read as a difference on every env var. Identity,
// not the whole line, is what pairs the two sides, so a source file whose hash moved counts
// once. Multiplicity collapses: a line repeated within one side is compared once.
func FirstKeyInputChange(recorded, live []string) []KeyInputChange {
	recordedVals := make(map[string]string, len(recorded))
	for _, l := range recorded {
		id, v := splitKeyInput(l)
		recordedVals[id] = v
	}
	liveVals := make(map[string]string, len(live))
	for _, l := range live {
		id, v := splitKeyInput(l)
		liveVals[id] = v
	}
	var changes []KeyInputChange
	seen := make(map[string]struct{}, len(live))
	add := func(c KeyInputChange) {
		if _, dup := seen[c.Input]; dup {
			return
		}
		seen[c.Input] = struct{}{}
		c.Class, _, _ = strings.Cut(c.Input, ":")
		changes = append(changes, c)
	}
	for _, l := range live {
		id, v := splitKeyInput(l)
		rv, ok := recordedVals[id]
		if ok && rv == v {
			continue
		}
		add(KeyInputChange{Input: id, Recorded: rv, RecordedAbsent: !ok, Live: v})
	}
	for _, l := range recorded {
		id, v := splitKeyInput(l)
		if _, ok := liveVals[id]; !ok {
			add(KeyInputChange{Input: id, Recorded: v, LiveAbsent: true})
		}
	}
	return changes
}

// KeyInputDiff is one component class's stored-vs-live disagreement: lines only the
// stored key has and lines only the live key has. A class absent from the slice
// matched exactly.
type KeyInputDiff struct {
	Class      string   `json:"class"`
	StoredOnly []string `json:"stored_only,omitempty"`
	LiveOnly   []string `json:"live_only,omitempty"`
}

// DiffKeyInputs projects [FirstKeyInputChange] onto whole lines: the same identity pairing
// decides what moved, and each moved input contributes its stored line to StoredOnly and
// its live line to LiveOnly, grouped by component class. A source file whose hash changed
// appears once on each side, which is exactly the shape a reader needs to see what drifted.
//
// Classes come back in stored-key order, then any class only the live key has, in live
// order: the order `--against` has always rendered, and a shape scripts read. The
// pairing's own live-first ordering is the right lead for a SINGLE first difference and
// the wrong one for a full listing, where the reader is scanning classes rather than being
// handed a culprit.
//
// Lines are emitted verbatim rather than rebuilt from a change's Input and value, because
// that join is not invertible: env keys its value behind "=" but its unset marker behind
// ":", and the classes with no value slot at all would gain a trailing separator.
func DiffKeyInputs(stored, live []string) []KeyInputDiff {
	changes := FirstKeyInputChange(stored, live)
	moved := make(map[string]struct{}, len(changes))
	for _, c := range changes {
		moved[c.Input] = struct{}{}
	}
	lineMoved := func(line string) bool {
		id, _ := splitKeyInput(line)
		_, ok := moved[id]
		return ok
	}
	var order []string
	byClass := map[string]*KeyInputDiff{}
	classOf := func(line string) *KeyInputDiff {
		class, _, _ := strings.Cut(line, ":")
		d, ok := byClass[class]
		if !ok {
			d = &KeyInputDiff{Class: class}
			byClass[class] = d
			order = append(order, class)
		}
		return d
	}
	for _, l := range stored {
		if lineMoved(l) {
			d := classOf(l)
			d.StoredOnly = append(d.StoredOnly, l)
		}
	}
	for _, l := range live {
		if lineMoved(l) {
			d := classOf(l)
			d.LiveOnly = append(d.LiveOnly, l)
		}
	}
	out := make([]KeyInputDiff, 0, len(order))
	for _, class := range order {
		out = append(out, *byClass[class])
	}
	return out
}
