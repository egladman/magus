package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/egladman/magus/libs/proofread"
	"github.com/egladman/magus/libs/proofread/internal/calibrate"
)

// synthReplies are n short replies an invented author wrote.
func synthReplies(n int) []string {
	extra := []string{"", " It's close.", " We'll see.", " I'd keep it."}
	out := make([]string, n)

	for i := range out {
		out[i] = fmt.Sprintf("I think case %d works. Let's merge it after the build.%s", i, extra[i%len(extra)])
	}

	return out
}

func runVoiceArgs(t *testing.T, stdin string, args ...string) (code int, stdout, stderr string) {
	t.Helper()

	var out, errOut bytes.Buffer

	code = run(args, strings.NewReader(stdin), &out, &errOut)

	return code, out.String(), errOut.String()
}

func readVoice(t *testing.T, path string) *proofread.Voice {
	t.Helper()

	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	v, err := proofread.ReadVoice(f)
	if err != nil {
		t.Fatal(err)
	}

	return v
}

func TestVoiceBuildMeasuresFilesIntoAPrivateFile(t *testing.T) {
	dir := t.TempDir()
	args := []string{"voice", "build", "-kind", "review-reply", "--out", filepath.Join(dir, "out", "voice.json")}

	for i, text := range synthReplies(100) {
		args = append(args, writeFile(t, dir, fmt.Sprintf("r%d.md", i), text))
	}

	code, stdout, stderr := runVoiceArgs(t, "", args...)
	if code != exitOK || stdout != "" {
		t.Fatalf("voice build: code %d stdout %q stderr %q", code, stdout, stderr)
	}

	path := filepath.Join(dir, "out", "voice.json")
	if !strings.HasPrefix(stderr, "change-description: 100 texts (100 review-reply), ") || !strings.Contains(stderr, " windows\n") ||
		!strings.Contains(stderr, "commit-message: no texts, so judging commit-message with this voice refuses; "+
			"git log --author=\"$(git config user.email)\" --format=%B%x00 | proofread voice build --stdin --kind commit-message --out "+
			path+" builds it\n") ||
		!strings.HasSuffix(stderr, "wrote "+path+"\n") {
		t.Errorf("stderr = %q", stderr)
	}

	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("voice file: %v, %v, want mode 0600", info, err)
	}

	if v := readVoice(t, path); v.Kinds[proofread.KindChangeDescription].Windows == nil {
		t.Errorf("voice = %+v, want the replies pooled into change-description windows", v)
	}
}

func TestVoiceBuildReadsJSONLinesAndNULSeparatedStdin(t *testing.T) {
	dir := t.TempDir()

	var lines strings.Builder

	for i, text := range synthReplies(4) {
		kind := map[bool]string{true: "issue", false: ""}[i%2 == 0]
		data, err := json.Marshal(map[string]string{"body": text, "type": kind})
		if err != nil {
			t.Fatal(err)
		}

		lines.Write(append(data, '\n'))
	}

	jsonl := filepath.Join(dir, "jsonl.json")
	if code, _, stderr := runVoiceArgs(t, lines.String(), "voice", "build", "--stdin", "-kind", "review-reply",
		"-field", "body", "-kind-field", "type", "--out", jsonl); code != exitOK {
		t.Fatalf("voice build from JSON lines: %s", stderr)
	}

	if v := readVoice(t, jsonl); v.Kinds[proofread.KindChangeDescription].Texts != 4 {
		t.Errorf("voice from JSON lines = %+v, want two issues and two replies pooled", v.Kinds)
	}

	nul := filepath.Join(dir, "nul.json")
	if code, _, stderr := runVoiceArgs(t, "fix the build\n\nIt failed.\x00add a flag\x00\n", "voice", "build",
		"--stdin", "-kind", "commit-message", "--out", nul); code != exitOK ||
		!strings.Contains(stderr, "commit-message: 2 texts (2 commit-message), 8 words, under 1000, "+
			"so it has no reference and judging commit-message with this voice refuses\n") {
		t.Fatalf("voice build from stdin: code %d stderr %q", code, stderr)
	}

	if v := readVoice(t, nul); v.Kinds[proofread.KindCommitMessage].Texts != 2 {
		t.Errorf("voice from stdin = %+v, want two commit messages", v.Kinds)
	}

	named := filepath.Join(dir, "named.json")
	if code, _, stderr := runVoiceArgs(t, "", "voice", "build", "-kind", "commit-message", "--out", named,
		writeFile(t, dir, "stdin", "fix the build\n\nIt failed.\x00add a flag\x00\n")); code != exitOK {
		t.Fatalf("voice build from a file named stdin: %s", stderr)
	}

	if v := readVoice(t, named); v.Kinds[proofread.KindCommitMessage].Texts != 1 {
		t.Errorf("voice from a file named stdin = %+v, want one commit message: only stdin splits on NUL", v.Kinds)
	}
}

func TestVoiceBuildRefusesADefaultPathInAWorkTree(t *testing.T) {
	config := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", config)

	if err := os.Mkdir(filepath.Join(config, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}

	code, _, stderr := runVoiceArgs(t, "It works.", "voice", "build", "--stdin", "-kind", "review-reply")
	if code != exitError || !strings.Contains(stderr, "is inside the git work tree") {
		t.Errorf("voice build in a work tree: code %d stderr %q, want a refusal", code, stderr)
	}

	named := filepath.Join(config, "named.json")
	if code, _, stderr := runVoiceArgs(t, "It works.", "voice", "build", "--stdin", "-kind", "review-reply", "--out", named); code != exitOK {
		t.Errorf("voice build with --out in a work tree: code %d stderr %q, want it written", code, stderr)
	}
}

func TestVoiceBuildWritesTheDefaultPathOutsideAWorkTree(t *testing.T) {
	config := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", config)

	if code, _, stderr := runVoiceArgs(t, "It works.", "voice", "build", "--stdin", "-kind", "review-reply"); code != exitOK {
		t.Fatalf("voice build: code %d stderr %q", code, stderr)
	}

	readVoice(t, filepath.Join(config, "proofread", "voice.json"))
}

// drafted is a reply far from the voice synthReplies builds.
var drafted = strings.Repeat("The change updates the cache layer (the part that keys every target) so that each key is "+
	"computed from the sorted inputs, and the test suite covers the path: the handler reads all of the inputs, "+
	"sorts them, and hashes the result; the ordering no longer affects the outcome, and the docs say so. ", 4)

func TestVoiceDefaultJudgesWithTheDefaultFileOrSaysThereIsNone(t *testing.T) {
	config := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", config)

	path := filepath.Join(config, "proofread", "voice.json")

	code, stdout, stderr := runVoiceArgs(t, drafted, "review-reply", "--stdin", "-voice", "default", "-only", "voice-drift")
	if want := "proofread: no voice file at " + path + ", so this text is judged with no voice; " +
		"proofread voice build writes one\n"; code != exitOK || stdout != "[]\n" || stderr != want {
		t.Errorf("-voice default with no file: code %d stdout %s stderr %q, want no finding and %q", code, stdout, stderr, want)
	}

	v, err := proofread.BuildVoice(map[proofread.Kind][]string{proofread.KindReviewReply: synthReplies(120)})
	if err != nil {
		t.Fatal(err)
	}

	if err := writeVoice(path, v); err != nil {
		t.Fatal(err)
	}

	code, stdout, stderr = runVoiceArgs(t, drafted, "review-reply", "--stdin", "-voice", "default", "-only", "voice-drift")
	if code != exitOK || stderr != "" || !strings.Contains(stdout, `"rule":"voice-drift"`) {
		t.Errorf("-voice default with a file: code %d stdout %s stderr %q, want a voice-drift finding", code, stdout, stderr)
	}
}

func TestVoiceBuildExitsTwoOnInputItCannotUse(t *testing.T) {
	cases := []struct {
		name, stdin string
		args        []string
		want        string
	}{
		{"no subcommand", "", []string{"voice"}, "proofread voice: a command is required, one of build, eval: `proofread voice -h` lists them\n"},
		{"no files and no --stdin", "It works.", []string{"voice", "build", "-kind", "issue"},
			"proofread: name the files to measure, or pass --stdin to read the texts from stdin\n"},
		{"--stdin beside a file", "It works.", []string{"voice", "build", "--stdin", "-kind", "issue", "a.md"},
			"proofread: --stdin reads the texts, so name no file\n"},
		{"no kind", "It works.", []string{"voice", "build", "--stdin"},
			"proofread: name the texts' kind with --kind, or with --kind-field for JSON lines\n"},
		{"a kind field alone", "It works.", []string{"voice", "build", "--stdin", "-kind-field", "type"},
			"proofread: --kind-field needs --field, since only JSON lines name a kind\n"},
		{"a kind with no voice", "It works.", []string{"voice", "build", "--stdin", "-kind", "guide"},
			"proofread: a voice measures change-description, review-summary, review-inline, review-reply, commit-message and issue, not guide\n"},
		{"no text", "\x00", []string{"voice", "build", "--stdin", "-kind", "issue"}, "proofread: no text has a prose word to measure\n"},
		{"a line with no text", `{"text":1}`, []string{"voice", "build", "--stdin", "-kind", "issue", "-field", "text"},
			"proofread: stdin:1: no string field \"text\"\n"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if code, _, stderr := runVoiceArgs(t, tc.stdin, tc.args...); code != exitError || stderr != tc.want {
				t.Errorf("run: code %d stderr %q, want code 2 stderr %q", code, stderr, tc.want)
			}
		})
	}
}

// jsonLines is a JSON-lines file in dir holding each text under "text" and,
// when kind is not empty, its kind under "kind".
func jsonLines(t *testing.T, dir, name, kind string, texts []string) string {
	t.Helper()

	var b strings.Builder

	for _, text := range texts {
		record := map[string]string{"text": text}
		if kind != "" {
			record["kind"] = kind
		}

		line, err := json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}

		b.Write(append(line, '\n'))
	}

	return writeFile(t, dir, name, b.String())
}

func evalFiles(t *testing.T) (owner, other string) {
	t.Helper()

	dir := t.TempDir()
	semis := make([]string, 5)
	commas := make([]string, 5)

	// The two sets differ only in the mark joining the clauses.
	for i := range semis {
		semis[i] = fmt.Sprintf("Case %d builds; the cache holds it.", i)
		commas[i] = fmt.Sprintf("Case %d builds, the cache holds it.", i)
	}

	return jsonLines(t, dir, "owner.jsonl", "review-reply", semis), jsonLines(t, dir, "other.jsonl", "", commas)
}

func TestVoiceEvalPrintsEachFeatureBySeparation(t *testing.T) {
	owner, other := evalFiles(t)

	code, stdout, stderr := runVoiceArgs(t, "", "voice", "eval", "-owner", owner, "-other", other, "-kind", "review-reply")
	if code != exitOK || stderr != "" {
		t.Fatalf("voice eval: code %d stderr %q", code, stderr)
	}

	lines := strings.Split(stdout, "\n")
	if lines[0] != "review-reply: 5 owner texts, 5 other texts" {
		t.Errorf("header = %q", lines[0])
	}

	rows := map[string][]string{}

	for _, line := range lines[1:] {
		if fields := strings.Fields(line); len(fields) > 0 {
			rows[fields[0]] = fields[1:]
		}
	}

	want := map[string][]string{
		"punctuation.comma":     {"0.000", "5", "5", "owner", "lower"},
		"punctuation.semicolon": {"1.000", "5", "5", "owner", "higher"},
		"layout.bold":           {"0.500", "5", "5", "no", "difference"},
	}
	for feature, w := range want {
		if !slices.Equal(rows[feature], w) {
			t.Errorf("%s = %q, want %q", feature, rows[feature], w)
		}
	}
}

func TestVoiceEvalWritesJSONPerKind(t *testing.T) {
	owner, other := evalFiles(t)

	code, stdout, stderr := runVoiceArgs(t, "", "voice", "eval", "-owner", owner, "-other", other, "-kind", "review-reply",
		"-o", "json")
	if code != exitOK || stderr != "" {
		t.Fatalf("voice eval: code %d stderr %q", code, stderr)
	}

	var got map[proofread.Kind][]calibrate.Separation
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatalf("decode %q: %v", stdout, err)
	}

	semicolon := calibrate.Separation{Feature: "punctuation.semicolon", AUC: 1, OwnerTexts: 5, OtherTexts: 5}
	if len(got) != 1 || !slices.Contains(got[proofread.KindReviewReply], semicolon) {
		t.Errorf("separations = %+v, want review-reply alone, holding %+v", got, semicolon)
	}
}

func TestVoiceEvalPoolsTextsIntoChunks(t *testing.T) {
	owner, other := evalFiles(t)

	// Seven words a text: chunks of 14 or more take two, so 5 texts make 2 chunks.
	code, stdout, stderr := runVoiceArgs(t, "", "voice", "eval", "-owner", owner, "-other", other, "-kind", "review-reply",
		"-pool", "14", "-seed", "5")
	if code != exitOK || stderr != "" {
		t.Fatalf("voice eval: code %d stderr %q", code, stderr)
	}

	if first, _, _ := strings.Cut(stdout, "\n"); first != "review-reply: 2 owner chunks, 2 other chunks, chunks of 14+ words" {
		t.Errorf("header = %q", first)
	}

	_, again, _ := runVoiceArgs(t, "", "voice", "eval", "-owner", owner, "-other", other, "-kind", "review-reply",
		"-pool", "14", "-seed", "5")
	if again != stdout {
		t.Errorf("one seed wrote\n%s\nthen\n%s", stdout, again)
	}
}

func TestVoiceEvalExitsTwoOnInputItCannotUse(t *testing.T) {
	owner, other := evalFiles(t)

	cases := []struct {
		name string
		args []string
		want string
	}{
		{"no other file", []string{"-owner", owner}, "proofread: voice eval needs --owner and --other\n"},
		{"an operand", []string{"-owner", owner, "-other", other, "x.md"}, "proofread: voice eval reads --owner and --other, not x.md\n"},
		{"an unknown format", []string{"-owner", owner, "-other", other, "-o", "sarif"},
			"proofread: unknown -o \"sarif\": write text or json\n"},
		{"no kind for a line", []string{"-owner", owner, "-other", other},
			fmt.Sprintf("proofread: %s:1: no string field \"kind\" names a kind, and --kind gives none\n", other)},
		{"a negative pool", []string{"-owner", owner, "-other", other, "-pool", "-1"},
			"proofread: --pool is -1: name a word count, or 0 to pool nothing\n"},
		{"an unknown kind", []string{"-owner", owner, "-other", other, "-kind", "poem"},
			fmt.Sprintf("proofread: %s: unknown kind \"poem\"\n", other)},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, stdout, stderr := runVoiceArgs(t, "", append([]string{"voice", "eval"}, tc.args...)...)
			if code != exitError || stdout != "" || stderr != tc.want {
				t.Errorf("run: code %d stdout %q stderr %q, want code 2 stderr %q", code, stdout, stderr, tc.want)
			}
		})
	}
}

func TestRunJudgesWithAVoiceFile(t *testing.T) {
	dir := t.TempDir()

	v, err := proofread.BuildVoice(map[proofread.Kind][]string{proofread.KindReviewReply: synthReplies(120)})
	if err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(dir, "voice.json")
	if err := writeVoice(path, v); err != nil {
		t.Fatal(err)
	}

	code, stdout, stderr := runVoiceArgs(t, drafted, "review-reply", "--stdin", "-voice", path, "-only", "voice-drift")
	if code != exitOK || !strings.Contains(stdout, `"rule":"voice-drift"`) || !strings.Contains(stdout, `"decision":"advise"`) {
		t.Errorf("review-reply -voice: code %d stdout %s stderr %q, want one advise voice-drift finding", code, stdout, stderr)
	}

	if _, stdout, _ := runVoiceArgs(t, drafted, "review-reply", "--stdin", "-only", "voice-drift"); stdout != "[]\n" {
		t.Errorf("review-reply with no voice = %s, want no finding", stdout)
	}

	bad := writeFile(t, dir, "bad.json", `{"api_version":"other"}`)
	code, stdout, stderr = runVoiceArgs(t, drafted, "review-reply", "--stdin", "-voice", bad, "-only", "voice-drift")
	if want := "proofread: voice " + bad + `: api_version "other" is not ` + proofread.VoiceSchema +
		": rebuild it from your texts with proofread voice build\n"; code != exitError || stdout != "" || stderr != want {
		t.Errorf("a bad voice file: code %d stdout %s stderr %q, want a refusal %q", code, stdout, stderr, want)
	}

	missing := filepath.Join(dir, "missing.json")
	if code, _, stderr := runVoiceArgs(t, drafted, "review-reply", "--stdin", "-voice", missing); code != exitError ||
		!strings.Contains(stderr, missing) {
		t.Errorf("a named voice file that is missing: code %d stderr %q, want an error naming it", code, stderr)
	}

	old := writeFile(t, dir, "old.json", `{"schema":"proofread-voice/1","kinds":{"issue":{"ranges":{}}}}`)
	code, stdout, stderr = runVoiceArgs(t, drafted, "review-reply", "--stdin", "-voice", old, "-only", "voice-drift")
	if want := "proofread: voice " + old + ": voice file is from an earlier proofread: schema \"proofread-voice/1\": " +
		"rerun `proofread voice build` to rebuild the voice file\n"; code != exitError || stdout != "" || stderr != want {
		t.Errorf("a voice file from an earlier proofread: code %d stdout %s stderr %q, want a refusal %q", code, stdout, stderr, want)
	}
}

func TestRunRefusesAVoiceWithNoReferenceForTheKind(t *testing.T) {
	dir := t.TempDir()

	commits := make([]string, 200)
	for i := range commits {
		commits[i] = fmt.Sprintf("fix case %d in the build\n\nIt failed on the second run, so it runs once now.", i)
	}

	v, err := proofread.BuildVoice(map[proofread.Kind][]string{proofread.KindCommitMessage: commits})
	if err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(dir, "voice.json")
	if err := writeVoice(path, v); err != nil {
		t.Fatal(err)
	}

	sources := "change-description, review-summary, review-inline, review-reply or issue"
	if got := orList(proofread.VoiceSources(proofread.KindChangeDescription)); got != sources {
		t.Fatalf("change-description pools %s, want %s", got, sources)
	}

	for _, kind := range []string{"review-reply", "change-description"} {
		code, stdout, stderr := runVoiceArgs(t, drafted, kind, "--stdin", "-voice", path, "--minimum", "0")
		if want := "proofread: voice " + path + ": proofread voice build --kind change-description --out " + path +
			" FILE..., one file per " + sources + " you wrote, builds what it lacks: " +
			"it holds no change-description texts, which " + kind + " is judged against\n"; code != exitError || stdout != "" || stderr != want {
			t.Errorf("%s with a commit-message voice: code %d stdout %s stderr %q, want a refusal %q", kind, code, stdout, stderr, want)
		}
	}

	if code, _, stderr := runVoiceArgs(t, "fix the build\n\nIt failed.\n", "commit-message", "--stdin", "-voice", path,
		"--minimum", "0"); code != exitOK {
		t.Errorf("commit-message with a commit-message voice: code %d stderr %q, want it judged", code, stderr)
	}

	short, err := proofread.BuildVoice(map[proofread.Kind][]string{proofread.KindReviewReply: synthReplies(5)})
	if err != nil {
		t.Fatal(err)
	}

	shortPath := filepath.Join(dir, "short.json")
	if err := writeVoice(shortPath, short); err != nil {
		t.Fatal(err)
	}

	code, _, stderr := runVoiceArgs(t, drafted, "review-reply", "--stdin", "-voice", shortPath)
	if code != exitError || !strings.Contains(stderr, "words of change-description, under 1000, so review-reply has no reference") {
		t.Errorf("review-reply with a short voice: code %d stderr %q, want a refusal", code, stderr)
	}
}

func TestVoiceBuildKeepsTheKindsItDidNotBuild(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "voice.json")

	if code, _, stderr := runVoiceArgs(t, "fix the build\n\nIt failed.\x00add a flag\x00", "voice", "build", "--stdin",
		"-kind", "commit-message", "--out", out); code != exitOK {
		t.Fatalf("voice build of commit messages: code %d stderr %q", code, stderr)
	}

	args := []string{"voice", "build", "-kind", "review-reply", "--out", out}
	for i, text := range synthReplies(100) {
		args = append(args, writeFile(t, dir, fmt.Sprintf("r%d.md", i), text))
	}

	code, _, stderr := runVoiceArgs(t, "", args...)
	if code != exitOK || !strings.Contains(stderr, "commit-message: kept from "+out+", 2 texts, 8 words, under 1000") ||
		!strings.HasPrefix(stderr, "change-description: 100 texts (100 review-reply), ") {
		t.Fatalf("voice build of replies into a commit-message voice: code %d stderr %q", code, stderr)
	}

	if v := readVoice(t, out); v.Kinds[proofread.KindCommitMessage].Texts != 2 ||
		v.Kinds[proofread.KindChangeDescription].Windows == nil {
		t.Errorf("voice = %+v, want the commit messages kept beside the replies' windows", v.Kinds)
	}

	stale := writeFile(t, dir, "stale.json", `{"schema":"proofread-voice/4","kinds":{}}`)

	code, _, stderr = runVoiceArgs(t, "It works.", "voice", "build", "--stdin", "-kind", "review-reply", "--out", stale)
	if want := "replaced " + stale + ", which did not read: voice " + stale + ": voice file is from an earlier proofread"; code != exitOK ||
		!strings.HasPrefix(stderr, want) {
		t.Errorf("voice build over a stale file: code %d stderr %q, want it to start %q", code, stderr, want)
	}

	if v := readVoice(t, stale); len(v.Kinds) != 1 {
		t.Errorf("voice built over a stale file = %+v, want the one kind built", v.Kinds)
	}
}

// pairedFiles writes 25 owner replies and a rewrite of each that joins its
// clauses with a semicolon, plus one rewrite whose original is missing.
func pairedFiles(t *testing.T) (owner, other string) {
	t.Helper()

	dir := t.TempDir()

	var owners, others strings.Builder

	for i := range 25 {
		id := fmt.Sprintf("r%d", i)
		fmt.Fprintf(&owners, `{"id":%q,"kind":"review-reply","text":"Case %d builds, the cache holds it."}`+"\n", id, i)
		fmt.Fprintf(&others, `{"id":%q,"kind":"review-reply","text":"Case %d builds; the cache holds it."}`+"\n", id, i)
	}

	others.WriteString(`{"id":"orphan","kind":"review-reply","text":"No original."}` + "\n")

	return writeFile(t, dir, "owner.jsonl", owners.String()), writeFile(t, dir, "other.jsonl", others.String())
}

func TestVoiceEvalPairedPrintsHowEachFeatureMoves(t *testing.T) {
	owner, other := pairedFiles(t)

	code, stdout, stderr := runVoiceArgs(t, "", "voice", "eval", "-paired", "-owner", owner, "-other", other)
	if code != exitOK || stderr != "" {
		t.Fatalf("voice eval -paired: code %d stderr %q", code, stderr)
	}

	lines := strings.Split(stdout, "\n")
	if lines[0] != "review-reply: 25 pairs, 1 texts unpaired; cut at 5% owner false alarms" {
		t.Errorf("header = %q", lines[0])
	}

	for _, line := range lines[2:] {
		if fields := strings.Fields(line); len(fields) > 0 && fields[0] == "punctuation.semicolon" {
			if want := []string{"25", "1.000", "0", "0.000", "1.000", "yes"}; strings.Join(fields[1:], " ") != strings.Join(want, " ") {
				t.Errorf("semicolon row = %q, want %q", fields[1:], want)
			}

			return
		}
	}

	t.Errorf("no semicolon row in %q", stdout)
}

func TestVoiceEvalPairedWritesJSON(t *testing.T) {
	owner, other := pairedFiles(t)

	_, stdout, _ := runVoiceArgs(t, "", "voice", "eval", "-paired", "-owner", owner, "-other", other, "-o", "json")

	var got map[string][]struct {
		Feature   string `json:"feature"`
		Separates bool   `json:"separates"`
	}
	if err := json.Unmarshal([]byte(stdout), &got); err != nil || len(got["review-reply"]) < 3 {
		t.Fatalf("voice eval -paired -o json = %s, %v", stdout, err)
	}

	// The comma falls as the semicolon rises, and nothing else moves.
	for i, s := range got["review-reply"] {
		if want := i < 2; s.Separates != want {
			t.Errorf("row %d %s separates = %v, want %v", i, s.Feature, s.Separates, want)
		}
	}
}

func TestVoiceEvalPairedRefusesAnIDTwice(t *testing.T) {
	dir := t.TempDir()
	twice := writeFile(t, dir, "twice.jsonl", `{"id":"a","kind":"issue","text":"One."}`+"\n"+`{"id":"a","kind":"issue","text":"Two."}`+"\n")

	code, _, stderr := runVoiceArgs(t, "", "voice", "eval", "-paired", "-owner", twice, "-other", twice)
	if code != exitError || !strings.Contains(stderr, `issue "a" appears twice`) {
		t.Errorf("an id twice: code %d stderr %q", code, stderr)
	}
}

func TestVoiceEvalPairedRefusesALineWithNoID(t *testing.T) {
	dir := t.TempDir()
	bare := writeFile(t, dir, "bare.jsonl", `{"kind":"issue","text":"One."}`+"\n")

	code, _, stderr := runVoiceArgs(t, "", "voice", "eval", "-paired", "-owner", bare, "-other", bare)
	if code != exitError || !strings.Contains(stderr, `no string field "id" holds an id`) {
		t.Errorf("a line with no id: code %d stderr %q", code, stderr)
	}
}

func TestVoiceEvalPairedPoolsPairsTogether(t *testing.T) {
	owner, other := pairedFiles(t)

	_, stdout, _ := runVoiceArgs(t, "", "voice", "eval", "-paired", "-pool", "20", "-owner", owner, "-other", other)
	if !strings.HasPrefix(stdout, "review-reply: 8 chunk pairs of 20+ owner words, 1 texts unpaired") {
		t.Errorf("pooled header = %q", strings.SplitN(stdout, "\n", 2)[0])
	}
}
