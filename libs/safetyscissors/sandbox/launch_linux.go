//go:build linux

package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/egladman/magus/libs/safetyscissors/sandbox/filesystem"
)

// KeepsArgv0 is true: the launcher execs the command with the argv[0] it was handed.
const KeepsArgv0 = true

// requiredLevel is landlock ABI 3. Below it the kernel cannot deny truncation, so a
// confined child could empty any file its user owns
// (https://docs.kernel.org/userspace-api/landlock.html#file-truncation-abi-3).
const requiredLevel = 3

// remedy is what a person on this platform does to get a sandbox.
const remedy = "run on Linux 6.2 or newer with landlock enabled (/sys/kernel/security/landlock)"

func defaultProbe() (int, error) { return abi() }

// confine returns a launcher Cmd that applies p's ruleset to itself, then execs path
// with argv name, args. The ruleset rides in ExtraFiles[0].
func confine(ctx context.Context, p *Policy, path, name string, args []string) (*exec.Cmd, error) {
	level, err := abi()
	if err != nil {
		return nil, err
	}
	if err := createMissing(p.rules.Rules); err != nil {
		return nil, err
	}
	self, rest := procSelfRules(p.rules.Rules, os.Getpid())
	rulesetFD, err := buildRuleset(rest, level, handledScopes(level))
	if err != nil {
		return nil, err
	}

	// /proc/self/exe, not os.Executable: it names the running image even after a
	// rebuild replaces the file, so the launcher speaks this protocol.
	cmd := exec.CommandContext(ctx, "/proc/self/exe")
	cmd.ExtraFiles = []*os.File{os.NewFile(uintptr(rulesetFD), "landlock-ruleset")}
	cmd.Args = append([]string{p.launcher, "3", encodeRules(self), path, name}, args...)
	return cmd, nil
}

// launch is the launcher half of Command. args is the ruleset descriptor, the
// procSelfRules rules, the resolved path, then the command's argv.
func launch(args []string) error {
	if len(args) < 4 {
		return errors.New("sandbox: launcher: want a ruleset descriptor, its /proc/self rules, a path and an argv")
	}
	rulesetFD, err := strconv.Atoi(args[0])
	if err != nil {
		return fmt.Errorf("sandbox: launcher: ruleset descriptor: %w", err)
	}
	self, err := decodeRules(args[1])
	if err != nil {
		return err
	}
	path, argv := args[2], args[3:]

	// Only this thread is confined: it execs, and the new image keeps it alone.
	// Confining every thread fails under cgo and can deadlock the signal scope.
	runtime.LockOSThread()
	if len(self) > 0 {
		// The exec keeps this pid, so these /proc entries are the command's.
		level, err := abi()
		if err != nil {
			return err
		}
		if err := addPathRules(rulesetFD, self, handledAccessFS(level)); err != nil {
			return err
		}
	}
	if err := restrictSelf(rulesetFD); err != nil {
		return err
	}
	// A raw exec does no os/exec descriptor setup; close it so the command never
	// inherits descriptor 3.
	if err := unix.Close(rulesetFD); err != nil {
		return fmt.Errorf("sandbox: launcher: close ruleset descriptor: %w", err)
	}
	if err := unix.Exec(path, argv, os.Environ()); err != nil {
		return fmt.Errorf("sandbox: launcher: exec %s: %w", path, err)
	}
	return nil
}

// procSelfRules splits rules into those on process pid's own procfs entries, rewritten
// under /proc/self, and the rest. Rule paths resolve at build time, so /proc/self names
// the builder's pid. The launcher grants the child its own entries instead.
func procSelfRules(rules []filesystem.Rule, pid int) (self, rest []filesystem.Rule) {
	own := "/proc/" + strconv.Itoa(pid)
	for _, r := range rules {
		if tail, ok := strings.CutPrefix(r.Path, own); ok && (tail == "" || tail[0] == '/') {
			r.Path = "/proc/self" + tail
			self = append(self, r)
			continue
		}
		rest = append(rest, r)
	}
	return self, rest
}

// encodeRules renders rules for the launcher's argv as "rwx:/path" words joined by
// commas, a dash for an access not granted. Backslashes and commas in a path are
// escaped, or a path holding ",rwx:/" would inject a rule.
func encodeRules(rules []filesystem.Rule) string {
	escaper := strings.NewReplacer(`\`, `\\`, `,`, `\,`)
	words := make([]string, 0, len(rules))
	for _, r := range rules {
		flag := func(on bool, c string) string {
			if on {
				return c
			}
			return "-"
		}
		words = append(words, fmt.Sprintf("%s%s%s:%s", flag(r.Read, "r"), flag(r.Write, "w"), flag(r.Exec, "x"), escaper.Replace(r.Path)))
	}
	return strings.Join(words, ",")
}

func splitRuleWords(s string) ([]string, error) {
	var words []string
	var w strings.Builder
	for i := 0; i < len(s); i++ {
		switch c := s[i]; c {
		case '\\':
			if i+1 == len(s) || (s[i+1] != '\\' && s[i+1] != ',') {
				return nil, fmt.Errorf("sandbox: launcher: malformed escape at byte %d of %q", i, s)
			}
			i++
			w.WriteByte(s[i])
		case ',':
			words = append(words, w.String())
			w.Reset()
		default:
			w.WriteByte(c)
		}
	}
	return append(words, w.String()), nil
}

// decodeRules undoes encodeRules.
func decodeRules(s string) ([]filesystem.Rule, error) {
	if s == "" {
		return nil, nil
	}
	words, err := splitRuleWords(s)
	if err != nil {
		return nil, err
	}
	var rules []filesystem.Rule
	for _, w := range words {
		flags, path, ok := strings.Cut(w, ":")
		if !ok || len(flags) != 3 || !strings.HasPrefix(path, "/") {
			return nil, fmt.Errorf("sandbox: launcher: malformed rule %q", w)
		}
		rules = append(rules, filesystem.Rule{Path: path, Read: flags[0] == 'r', Write: flags[1] == 'w', Exec: flags[2] == 'x'})
	}
	return rules, nil
}
