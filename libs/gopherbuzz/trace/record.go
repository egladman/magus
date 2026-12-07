package trace

import (
	"cmp"
	"encoding/hex"
	"fmt"
	"io"
	"slices"
	"strings"

	json "github.com/egladman/magus/libs/gopherbuzz/internal/codec"
)

// RecordVersion is the version field of the header line. It moves when a field
// is renamed or removed, never when one is added.
const RecordVersion = 1

// Report is one finished trace: a header and one record per range, in the
// order the ranges were given.
type Report struct {
	Header Header
	Ranges []RangeRecord
}

// Header is the first line of the record. It says what this build and machine
// could measure, so an absent layer reads as absent, never as zero.
type Header struct {
	Type     string     `json:"type"` // "header"
	Version  int        `json:"version"`
	GOOS     string     `json:"goos"`
	GOARCH   string     `json:"goarch"`
	JIT      JITState   `json:"jit"`
	Syscalls Backend    `json:"syscalls"`
	Counters CounterSet `json:"counters"`
}

// JITState says whether a JIT backend is compiled in and switched on.
type JITState struct {
	Available bool `json:"available"`
	Enabled   bool `json:"enabled"`
}

// Backend names a measuring layer. Reason says why it is unavailable, or what
// an available one leaves out.
type Backend struct {
	Name      string `json:"backend"`
	Available bool   `json:"available"`
	Reason    string `json:"reason"`
}

// CounterSet is the counter backend and what it counts. Scope is "thread" or
// "process". Overhead is what one measurement costs, already subtracted from
// every count in the record.
type CounterSet struct {
	Backend
	Scope    string  `json:"scope"`
	Overhead []Count `json:"overhead"`
}

// Count is one named tally. Lists of them sort by count, largest first, then
// by name.
type Count struct {
	Name  string `json:"name"`
	Count uint64 `json:"count"`
}

// RangeRecord is what ran while execution was inside one range.
type RangeRecord struct {
	Type  string `json:"type"` // "range"
	File  string `json:"file"`
	Start int    `json:"start"`
	End   int    `json:"end"`
	// Matched is false when no chunk that ran holds a line of the range.
	Matched bool `json:"matched"`
	// Entries counts how often execution came into the range from outside it.
	Entries  uint64     `json:"entries"`
	Ops      OpCounts   `json:"ops"`
	Natives  []Count    `json:"natives"`
	JIT      []JITChunk `json:"jit"`
	Syscalls Syscalls   `json:"syscalls"`
	Counters []Count    `json:"counters"`
}

// OpCounts holds the opcodes the interpreter dispatched. InRange are those on
// the range's own lines; InCallees ran in functions called from them. Native
// code dispatches no opcodes, so a chunk the JIT ran adds nothing here.
type OpCounts struct {
	Total     uint64  `json:"total"`
	InRange   []Count `json:"in_range"`
	InCallees []Count `json:"in_callees"`
}

// Syscalls holds the system calls made while the range was entered.
type Syscalls struct {
	Total uint64  `json:"total"`
	Calls []Count `json:"calls"`
}

// JITChunk is one compiled chunk that ran natively and holds lines of the
// range. Entries, Deopts, Polls and Counters cover the whole chunk; Code is
// only the range's lines.
type JITChunk struct {
	Chunk      string      `json:"chunk"`
	Entries    uint64      `json:"entries"`
	Deopts     uint64      `json:"deopts"`
	Polls      uint64      `json:"polls"`
	DeoptLines []LineCount `json:"deopt_lines"`
	Counters   []Count     `json:"counters"`
	CodeBytes  int         `json:"code_bytes"`
	// Cached is true when the listed bytes equal the code that ran.
	Cached bool       `json:"cached"`
	Code   []JITInstr `json:"code"`
}

// LineCount is a tally against one source line.
type LineCount struct {
	Line  int    `json:"line"`
	Count uint64 `json:"count"`
}

// JITInstr is one machine instruction. PC is its offset in the chunk's code.
// IP and Line are the bytecode instruction and source line it implements.
// Bytes is hex, and Asm is Go assembler syntax.
type JITInstr struct {
	PC    int    `json:"pc"`
	IP    int    `json:"ip"`
	Line  int    `json:"line"`
	Op    string `json:"op"`
	Bytes string `json:"bytes"`
	Asm   string `json:"asm"`
}

// WriteJSONL writes the header and then each range, one JSON object per line.
func (r Report) WriteJSONL(w io.Writer) error {
	lines := make([]any, 0, len(r.Ranges)+1)
	lines = append(lines, r.Header)
	for _, rec := range r.Ranges {
		lines = append(lines, rec)
	}
	for _, line := range lines {
		data, err := json.Marshal(line)
		if err != nil {
			return fmt.Errorf("trace: encode record: %w", err)
		}
		if _, err := w.Write(append(data, '\n')); err != nil {
			return fmt.Errorf("trace: write record: %w", err)
		}
	}
	return nil
}

// summaryTop is how many names a summary line lists before it says "more".
const summaryTop = 8

// Summary renders the report for a person. It says nothing the JSON lines do
// not hold.
func (r Report) Summary() string {
	var b strings.Builder
	for _, rec := range r.Ranges {
		name := Range{File: rec.File, Start: rec.Start, End: rec.End}.String()
		if !rec.Matched {
			fmt.Fprintf(&b, "trace %s: no code that ran holds these lines\n", name)
			continue
		}
		if rec.Entries == 0 && len(rec.JIT) > 0 {
			fmt.Fprintf(&b, "trace %s: ran as native code, which dispatches no opcode\n", name)
		} else {
			fmt.Fprintf(&b, "trace %s: entered %d times\n", name, rec.Entries)
			inRange, inCallees := total(rec.Ops.InRange), total(rec.Ops.InCallees)
			fmt.Fprintf(&b, "  opcodes   %d on these lines, %d in functions they call\n", inRange, inCallees)
			writeTop(&b, rec.Ops.InRange)
		}
		if len(rec.Natives) > 0 {
			fmt.Fprintf(&b, "  natives   %d calls\n", total(rec.Natives))
			writeTop(&b, rec.Natives)
		}
		for _, c := range rec.JIT {
			fmt.Fprintf(&b, "  jit       %s ran natively %d times, %d deopts: %d instructions for these lines\n",
				c.Chunk, c.Entries, c.Deopts, len(c.Code))
			if len(c.Counters) > 0 {
				fmt.Fprintf(&b, "            whole chunk: %s\n", inline(c.Counters))
			}
		}
		r.writeSyscalls(&b, rec)
		r.writeCounters(&b, rec)
	}
	return b.String()
}

func (r Report) writeSyscalls(b *strings.Builder, rec RangeRecord) {
	if !r.Header.Syscalls.Available {
		fmt.Fprintf(b, "  syscalls  not measured: %s\n", r.Header.Syscalls.Reason)
		return
	}
	fmt.Fprintf(b, "  syscalls  %d (%s)\n", rec.Syscalls.Total, r.Header.Syscalls.Name)
	writeTop(b, rec.Syscalls.Calls)
}

func (r Report) writeCounters(b *strings.Builder, rec RangeRecord) {
	if !r.Header.Counters.Available {
		fmt.Fprintf(b, "  counters  not measured: %s\n", r.Header.Counters.Reason)
		return
	}
	fmt.Fprintf(b, "  counters  %s (%s, whole %s)\n", inline(rec.Counters), r.Header.Counters.Name, r.Header.Counters.Scope)
}

func writeTop(b *strings.Builder, counts []Count) {
	for i, c := range counts {
		if i == summaryTop {
			fmt.Fprintf(b, "    %10s and %d more\n", "", len(counts)-summaryTop)
			return
		}
		fmt.Fprintf(b, "    %10d %s\n", c.Count, c.Name)
	}
}

func inline(counts []Count) string {
	parts := make([]string, len(counts))
	for i, c := range counts {
		parts[i] = fmt.Sprintf("%s %d", c.Name, c.Count)
	}
	return strings.Join(parts, ", ")
}

func total(counts []Count) uint64 {
	var n uint64
	for _, c := range counts {
		n += c.Count
	}
	return n
}

// sortedCounts turns a tally into the order every list in the record uses.
func sortedCounts(tally map[string]uint64) []Count {
	out := make([]Count, 0, len(tally))
	for name, n := range tally {
		out = append(out, Count{Name: name, Count: n})
	}
	slices.SortFunc(out, func(a, b Count) int {
		if c := cmp.Compare(b.Count, a.Count); c != 0 {
			return c
		}
		return cmp.Compare(a.Name, b.Name)
	})
	return out
}

func hexBytes(b []byte) string { return hex.EncodeToString(b) }
