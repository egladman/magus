package review

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	codeclines "github.com/egladman/magus/libs/codec/json/lines"
	"github.com/egladman/magus/types/vcs"
)

// TestReceiptCarriesNoIdentity pins the standing refusal in the package doc: a receipt names
// no reader, so a read count cannot be attributed to a person and therefore cannot become
// somebody's performance metric.
//
// Structural rather than behavioural on purpose. "Nothing reports this to a second person"
// is a property of every future caller, which no test can assert; that no field exists to
// report is a property of the type, and it is the one that makes the rest hard to undo by
// accident. Adding a field here should be a decision somebody argues for, not a diff that
// slips through.
func TestReceiptCarriesNoIdentity(t *testing.T) {
	var fields []string
	rt := reflect.TypeOf(Receipt{})
	for i := range rt.NumField() {
		fields = append(fields, rt.Field(i).Name)
	}
	assert.Equal(t, []string{"Path", "Digest", "At", "Source", "Reason"}, fields,
		"a receipt names no reader; see the package doc before adding a field")

	// Source is a type this package does not own, so the list above stops being sufficient:
	// a person added to VCSCheckpoint for some unrelated caller would arrive here silently
	// and hand the store the attributable field the package doc spent itself refusing.
	// Argued for and admitted because a checkpoint answers "which revision", never "whose".
	var checkpoint []string
	ct := reflect.TypeOf(vcs.Checkpoint{})
	for i := range ct.NumField() {
		checkpoint = append(checkpoint, ct.Field(i).Name)
	}
	// UntrackedDigest joined the struct on 2026-09-08 and is admitted on the same test the
	// rest pass: it is a hash of paths and content, so it answers "which tree" and cannot
	// answer "whose". A field that named an author would fail here, which is the point.
	//
	// Preserved is admitted on the same ground and is worth arguing separately, because it
	// is the one field a checkpoint MINTS rather than reads. It is a backend-native handle
	// to a captured tree (a commit id, a shelf name), so it identifies CONTENT. The commit
	// object behind a git handle does carry an author, but that is the repository's own
	// identity in the repository's own store, which every commit already carries and this
	// package neither adds to nor publishes. What lands in a receipt is the handle.
	assert.Equal(t, []string{"Revision", "Branch", "Dirty", "PatchDigest", "UntrackedDigest", "VCS", "Preserved"}, checkpoint,
		"a receipt embeds this: it must keep naming a revision and never a person")
}

func TestLoadMissingStoreIsEmptyNotAnError(t *testing.T) {
	s, err := Load(t.TempDir())
	require.NoError(t, err)
	assert.Empty(t, s)
}

func TestRecordMerges(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()

	require.NoError(t, Record(dir, []Receipt{{Path: "a.go", Digest: "aaa", At: now}}))
	require.NoError(t, Record(dir, []Receipt{{Path: "b.go", Digest: "bbb", At: now}}))

	s, err := Load(dir)
	require.NoError(t, err)
	// Acknowledging b must not withdraw a: a reviewer working through a large change in
	// several sittings is the normal case.
	assert.True(t, s.Covers("a.go", "aaa"))
	assert.True(t, s.Covers("b.go", "bbb"))
}

// The server and the CLI both record receipts; overlapping writers must not drop each
// other's.
func TestRecordConcurrentWritersKeepEveryReceipt(t *testing.T) {
	dir := t.TempDir()
	const writers, each = 8, 10
	var wg sync.WaitGroup
	for w := range writers {
		wg.Go(func() {
			for i := range each {
				assert.NoError(t, Record(dir, []Receipt{{Path: fmt.Sprintf("%d-%d.go", w, i), Digest: "d", At: time.Now()}}))
			}
		})
	}
	wg.Wait()

	s, err := Load(dir)
	require.NoError(t, err)
	assert.Len(t, s, writers*each)
}

// What a reader has reviewed is theirs alone; see the package doc.
func TestRecordStoreIsOwnerOnly(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no POSIX modes")
	}
	dir := t.TempDir()
	require.NoError(t, Record(dir, []Receipt{{Path: "a.go", Digest: "d", At: time.Now()}}))

	fi, err := os.Stat(filepath.Join(dir, filepath.FromSlash(receiptFile)))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm())
}

// A receipt is a line a person can grep, appended when a path is acked again, and the last
// line for a path is its receipt.
func TestReceiptsAreAppendedAsJSONLines(t *testing.T) {
	dir := t.TempDir()
	at := time.Date(2026, 10, 14, 9, 30, 0, 0, time.UTC)
	cp := vcs.Checkpoint{Revision: "abc123", Branch: "feat", Dirty: true, PatchDigest: "p", UntrackedDigest: "u", VCS: "git", Preserved: "stash"}
	require.NoError(t, Record(dir, []Receipt{
		{Path: "a b/c.go", Digest: "d1", At: at, Source: cp, Reason: "line one\nline two"},
		{Path: "other.go", Digest: "d2", At: at},
	}))
	require.NoError(t, Record(dir, []Receipt{{Path: "other.go", Digest: "d3", At: at}}))

	b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(receiptFile)))
	require.NoError(t, err)
	lines := bytes.Split(bytes.TrimSuffix(b, []byte("\n")), []byte("\n"))
	require.Len(t, lines, 3, "the re-ack is a third line; the first two are untouched")
	assert.Contains(t, string(lines[0]), `"path":"a b/c.go"`)
	assert.Contains(t, string(lines[2]), `"digest":"d3"`)

	s, err := Load(dir)
	require.NoError(t, err)
	require.Len(t, s, 2)
	assert.Equal(t, Receipt{Path: "a b/c.go", Digest: "d1", At: at, Source: cp, Reason: "line one\nline two"}, s["a b/c.go"])
	assert.Equal(t, "d3", s["other.go"].Digest)
}

// Re-acking one path over and over cannot grow the file without bound: once it is
// codeclines.CompactDue, it is rewritten to the last line for each path.
func TestReceiptsCompactPastTheirBound(t *testing.T) {
	dir := t.TempDir()
	for i := range 100 {
		require.NoError(t, Record(dir, []Receipt{{Path: "a.go", Digest: fmt.Sprint(i), At: time.Now()}}))
	}

	b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(receiptFile)))
	require.NoError(t, err)
	assert.False(t, codeclines.CompactDue(bytes.Count(b, []byte("\n")), 1))
	s, err := Load(dir)
	require.NoError(t, err)
	assert.True(t, s.Covers("a.go", "99"))
}

func TestRecordRefusesToCompactAnUnknownReceipt(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, filepath.FromSlash(receiptFile))
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	line := []byte(`{"path":"a.go","digest":"d","source":{"revision":"r","future":true}}` + "\n")
	before := bytes.Repeat(line, codeclines.CompactSlack+3)
	require.NoError(t, os.WriteFile(path, before, 0o600))

	err := Record(dir, []Receipt{{Path: "b.go", Digest: "new"}})
	require.ErrorContains(t, err, "future")
	after, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, before, after)
}

// The JSON document an older magus kept is named, not read and not skipped: skipping it
// would report every file it covered as unread.
func TestOldReceiptsJSONIsNamedNotRead(t *testing.T) {
	dir := t.TempDir()
	old := filepath.Join(dir, filepath.FromSlash(oldReceiptFile))
	require.NoError(t, os.MkdirAll(filepath.Dir(old), 0o755))
	require.NoError(t, os.WriteFile(old, []byte(`[{"path":"a.go","digest":"d"}]`), 0o600))

	_, err := Load(dir)
	require.ErrorIs(t, err, codeclines.ErrLegacyStore)
	require.ErrorContains(t, err, "preserve it")
	require.ErrorContains(t, err, old)
	require.Error(t, Record(dir, []Receipt{{Path: "b.go", Digest: "d", At: time.Now()}}))
}

func TestRecordReplacesTheSamePath(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()

	require.NoError(t, Record(dir, []Receipt{{Path: "a.go", Digest: "old", At: now}}))
	require.NoError(t, Record(dir, []Receipt{{Path: "a.go", Digest: "new", At: now}}))

	s, err := Load(dir)
	require.NoError(t, err)
	require.Len(t, s, 1)
	assert.True(t, s.Covers("a.go", "new"))
	assert.False(t, s.Covers("a.go", "old"))
}

// The receipt is a claim about CONTENT, not about a path. Without this the first
// acknowledgement of a file would silently cover every later edit to it, which is the one
// way this feature could actively mislead a reader.
func TestCoversVoidsWhenTheContentMoves(t *testing.T) {
	s := Store{"a.go": {Path: "a.go", Digest: "aaa"}}

	assert.True(t, s.Covers("a.go", "aaa"))
	assert.False(t, s.Covers("a.go", "bbb"))
	assert.False(t, s.Covers("never-read.go", "aaa"))
}

// An unreadable file digests to "", and "" must never satisfy a receipt: otherwise a
// deleted file would read as acknowledged forever.
func TestCoversRejectsAnEmptyDigest(t *testing.T) {
	s := Store{"a.go": {Path: "a.go", Digest: ""}}
	assert.False(t, s.Covers("a.go", ""))
}

func TestDigestFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.go")
	require.NoError(t, os.WriteFile(path, []byte("package a\n\nfunc F() {}\n"), 0o644))

	first := DigestFile(path)
	assert.NotEmpty(t, first)

	require.NoError(t, os.WriteFile(path, []byte("package a\n\nfunc G() {}\n"), 0o644))
	assert.NotEqual(t, first, DigestFile(path))

	assert.Empty(t, DigestFile(filepath.Join(dir, "gone.go")))
}

// TestDigestFileIsByteExact is the property a receipt turns on, and it is the opposite of
// what the notes store wants.
//
// A note asks whether prose still describes code, so reformatting must not fire. A receipt
// asks whether a person saw these bytes, and in Python, YAML, or a Makefile, whitespace IS
// the change. An earlier version reused the notes digest and a receipt survived every one
// of the edits below, attesting to content nobody had seen.
func TestDigestFileIsByteExact(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.py")
	write := func(body string) string {
		require.NoError(t, os.WriteFile(path, []byte(body), 0o644))
		return DigestFile(path)
	}

	base := write("def f():\n    return 1\n")
	for name, body := range map[string]string{
		"a trailing newline":      "def f():\n    return 1\n\n",
		"a trailing space":        "def f():\n    return 1 \n",
		"a changed indent":        "def f():\n        return 1\n",
		"a tab instead of spaces": "def f():\n\treturn 1\n",
	} {
		assert.NotEqual(t, base, write(body), "%s must void the receipt", name)
	}
}

// A re-ack must not silently drop the note explaining why a file was covered in bulk.
// Losing it turns a stamped receipt into one that reads as though somebody sat down with
// the file, the exact conflation the reason exists to prevent.
func TestRecordKeepsAnEarlierReasonWhenTheNewOneIsBlank(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()

	require.NoError(t, Record(dir, []Receipt{{Path: "a.go", Digest: "one", At: now, Reason: "codemod output"}}))
	require.NoError(t, Record(dir, []Receipt{{Path: "a.go", Digest: "two", At: now}}))

	s, err := Load(dir)
	require.NoError(t, err)
	assert.Equal(t, "codemod output", s["a.go"].Reason)
	assert.True(t, s.Covers("a.go", "two"), "the digest still moves to the new content")
}

// ...but an explicit new reason replaces the old one: the reader said something newer.
func TestRecordReplacesAnEarlierReasonWhenGivenOne(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()

	require.NoError(t, Record(dir, []Receipt{{Path: "a.go", Digest: "one", At: now, Reason: "codemod output"}}))
	require.NoError(t, Record(dir, []Receipt{{Path: "a.go", Digest: "two", At: now, Reason: "read it properly"}}))

	s, err := Load(dir)
	require.NoError(t, err)
	assert.Equal(t, "read it properly", s["a.go"].Reason)
}

func TestReviewedAt(t *testing.T) {
	dir := t.TempDir()
	early := time.Now().Add(-2 * time.Hour)
	late := time.Now()
	require.NoError(t, Record(dir, []Receipt{
		{Path: "a.go", Digest: "a1", At: late, Source: vcs.Checkpoint{Revision: "rev-new", VCS: "git"}},
		{Path: "b.go", Digest: "b1", At: early, Source: vcs.Checkpoint{Revision: "rev-old", VCS: "git"}},
		// A working-tree receipt names no revision and cannot answer the question.
		{Path: "c.go", Digest: "c1", At: late},
	}))
	s, err := Load(dir)
	require.NoError(t, err)

	t.Run("the oldest pass wins, so nothing read earlier is hidden", func(t *testing.T) {
		at, covered := s.ReviewedAt([]string{"a.go", "b.go", "c.go"})

		assert.Equal(t, "rev-old", at.Revision)
		assert.Equal(t, 2, covered, "c.go carries no revision and is not covered")
	})

	t.Run("paths nobody reviewed have no earlier pass to subtract", func(t *testing.T) {
		at, covered := s.ReviewedAt([]string{"never.go"})

		assert.Zero(t, at)
		assert.Zero(t, covered)
	})

	t.Run("a working-tree-only review names no revision", func(t *testing.T) {
		at, covered := s.ReviewedAt([]string{"c.go"})

		assert.Zero(t, at, "a working tree has no revision to diff from")
		assert.Zero(t, covered)
	})
}
