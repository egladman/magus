package guard

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"mvdan.cc/sh/v3/syntax"

	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/libs/safetyscissors/job"
)

// denyRuleJobRecordRead names the refusal of a text tool printing a job record file.
const denyRuleJobRecordRead denyRuleName = "job-record-read"

// jobRecordReaders print or filter a file's text. Over a job record each prints escaped
// JSON, where `describe job --stdin` prints the job.
var jobRecordReaders = map[string]bool{
	"cat": true, "bat": true, "less": true, "more": true, "head": true, "tail": true, "tac": true, "nl": true,
	"grep": true, "egrep": true, "fgrep": true, "rg": true, "ag": true, "sed": true, "awk": true,
	"jq": true, "yq": true, "gron": true, "fx": true, "cut": true, "tr": true, "sort": true, "column": true,
}

// jobRecordSniffBytes bounds what the rule reads of a file, on the hook's deadline. A
// record names its api_version and id near the top.
const jobRecordSniffBytes = 64 << 10

// jobRecordVersionRe is a record's api_version in the job group, whatever its version. A
// job result's group is another one, so it does not match.
var jobRecordVersionRe = regexp.MustCompile(fmt.Sprintf(`"api_version"\s*:\s*"%s/[^"]*"`, regexp.QuoteMeta(job.APIVersion.Group())))

var jobRecordIDRe = regexp.MustCompile(`"id"\s*:\s*"`)

// readerVerdicts are the refusals of the line's readers. A reader nothing feeds comes
// first, then one over a job record.
func readerVerdicts(cmds []hint.Invocation, parsed bool, command string, d Dialect, dir string) []ShellVerdict {
	var out []ShellVerdict
	if tool, ok := unfedReader(command, d); ok {
		out = append(out, ShellVerdict{Deny: filterWithoutInputDeny(tool), Rule: denyRule{Name: denyRuleFilterWithoutInput, Arg: tool}})
	}
	if !parsed {
		return out
	}
	if path := jobRecordReadFires(cmds, command, d, dir); path != "" {
		deny := fmt.Sprintf("%s is a job record; print it as a job with `%s`.",
			path, hint.DescribeJob.With("--stdin", "<", shellWord(path)))
		out = append(out, ShellVerdict{Deny: deny, Why: jobRecordReadWhy, Rule: denyRule{Name: denyRuleJobRecordRead}})
	}
	return out
}

const jobRecordReadWhy = "A text tool prints the record as escaped JSON: the instructions on one line, every write path in full. " +
	"`describe job --stdin` renders it the way a live job reads, and lists what a fork would refuse it for, without forking it."

// jobRecordReadFires is the first job record a reader on the line names. A file operand
// or a `<` redirect counts, resolved against dir; "" when none does.
func jobRecordReadFires(cmds []hint.Invocation, command string, d Dialect, dir string) string {
	if jobReadersTransformOnly(command, d) {
		return ""
	}
	var operands []string
	for _, c := range cmds {
		if jobRecordReaders[filepath.Base(c.Name)] {
			operands = append(operands, fileOperands(c)...)
		}
	}
	operands = append(operands, readerRedirects(command, d)...)
	for _, word := range operands {
		path := word
		if !filepath.IsAbs(path) {
			if dir == "" {
				continue
			}
			path = filepath.Join(dir, path)
		}
		if isJobRecordFile(path) {
			return word
		}
	}
	return ""
}

// jobReadersTransformOnly checks the parsed statements before exempting readers.
// A redirect is still subject to the write rules.
func jobReadersTransformOnly(command string, d Dialect) bool {
	f, err := parseFile(command, d)
	if err != nil {
		return false
	}
	transformed := map[*syntax.Stmt]bool{}
	syntax.Walk(f, func(n syntax.Node) bool {
		b, ok := n.(*syntax.BinaryCmd)
		if !ok || b.Op != syntax.Pipe {
			return true
		}
		call, ok := b.Y.Cmd.(*syntax.CallExpr)
		if !ok {
			return true
		}
		var args []string
		for _, a := range call.Args {
			args = append(args, a.Lit())
		}
		if len(args) >= 4 && filepath.Base(args[0]) == "magus" {
			rest := strings.Join(args[1:], " ")
			if rest == "job fork --stdin" || rest == "job apply --stdin" || rest == "describe job --stdin" || rest == "job fork --stdin --dry-run" || rest == "job fork --dry-run --stdin" || rest == "job apply --stdin --dry-run" || rest == "describe job --stdin --dry-run" {
				transformed[b.X] = true
			}
		}
		return true
	})
	count, valid := 0, true
	syntax.Walk(f, func(n syntax.Node) bool {
		st, ok := n.(*syntax.Stmt)
		if !ok {
			return true
		}
		call, ok := st.Cmd.(*syntax.CallExpr)
		if !ok || len(call.Args) == 0 {
			return true
		}
		name := filepath.Base(call.Args[0].Lit())
		if !jobRecordReaders[name] {
			return true
		}
		count++
		eligible := name == "jq" || name == "yq" || name == "sed" || name == "awk"
		if name == "sed" {
			for _, a := range call.Args[1:] {
				if strings.HasPrefix(a.Lit(), "-i") {
					eligible = false
				}
			}
		}
		redirected := false
		for _, r := range st.Redirs {
			if r.Op == syntax.RdrOut && r.Word != nil {
				redirected = true
			}
		}
		if !eligible || (!redirected && !transformed[st]) {
			valid = false
		}
		return true
	})
	return count > 0 && valid
}

// readerRedirects are the literal `<` sources of the line's reader commands.
func readerRedirects(command string, d Dialect) []string {
	f, err := parseFile(command, d)
	if err != nil {
		return nil
	}
	var out []string
	syntax.Walk(f, func(n syntax.Node) bool {
		st, ok := n.(*syntax.Stmt)
		if !ok {
			return true
		}
		call, ok := st.Cmd.(*syntax.CallExpr)
		if !ok || len(call.Args) == 0 || !jobRecordReaders[filepath.Base(call.Args[0].Lit())] {
			return true
		}
		for _, r := range st.Redirs {
			if r.Op == syntax.RdrIn && r.Word != nil && r.Word.Lit() != "" {
				out = append(out, r.Word.Lit())
			}
		}
		return true
	})
	return out
}

// isJobRecordFile reports a .json or .jsonl file whose first value carries an id and an
// api_version in the job group. It reads content, never the path. A job store's first
// line is its header, which has no id.
func isJobRecordFile(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".json", ".jsonl":
	default:
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	head, err := io.ReadAll(io.LimitReader(f, jobRecordSniffBytes))
	if err != nil {
		return false
	}
	if strings.EqualFold(filepath.Ext(path), ".jsonl") {
		head, _, _ = bytes.Cut(head, []byte("\n"))
	}
	head = bytes.TrimSpace(head)
	return len(head) > 0 && head[0] == '{' && jobRecordVersionRe.Match(head) && jobRecordIDRe.Match(head)
}
