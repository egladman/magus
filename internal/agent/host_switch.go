package agent

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/egladman/magus/types"
)

// HostSwitches is what install writes beside every installed skill so that no host loads
// one because its description matched the user's words. Frontmatter holds front matter
// keys and Files whole files in the skill directory. Each comes from a harness spell, so
// core names no host format.
type HostSwitches struct {
	Frontmatter map[string]string
	Files       map[string]string
}

// ShippedSkillsLoader returns what mgs_getSkills declares on each harness spell the binary
// embeds, keyed by the spell's directory.
type ShippedSkillsLoader func() (map[string]types.HarnessSkills, error)

var (
	shippedSkillsLoaderMu sync.RWMutex
	shippedSkillsLoader   ShippedSkillsLoader
)

// RegisterShippedSkillsLoader installs the loader of the embedded harness spells' skill
// declarations and returns the one it replaced. The bindings layer calls it from init,
// since this package cannot run Buzz.
func RegisterShippedSkillsLoader(fn ShippedSkillsLoader) (previous ShippedSkillsLoader) {
	shippedSkillsLoaderMu.Lock()
	defer shippedSkillsLoaderMu.Unlock()
	previous, shippedSkillsLoader = shippedSkillsLoader, fn
	return previous
}

// ShippedHostSwitches is the union of the switches every embedded harness spell declares,
// wired or not. Every destination and every tar then receive identical bytes, whichever
// host reads them.
func ShippedHostSwitches() (HostSwitches, error) {
	shippedSkillsLoaderMu.RLock()
	loader := shippedSkillsLoader
	shippedSkillsLoaderMu.RUnlock()
	if loader == nil {
		return HostSwitches{}, errors.New("agent: no harness spell loader is registered, so install cannot tell which switch keeps each host from loading a skill on its description")
	}
	declared, err := loader()
	if err != nil {
		return HostSwitches{}, fmt.Errorf("agent: read the skill switches the harness spells declare: %w", err)
	}
	if len(declared) == 0 {
		return HostSwitches{}, errors.New("agent: this binary embeds no harness spell, so no host switch is known")
	}
	return UnionHostSwitches(declared)
}

// UnionHostSwitches merges what each harness spell declares. Two spells giving one key or
// one file different values is an error naming both: nothing picks a winner.
func UnionHostSwitches(declared map[string]types.HarnessSkills) (HostSwitches, error) {
	out := HostSwitches{Frontmatter: map[string]string{}, Files: map[string]string{}}
	keyOwner, fileOwner := map[string]string{}, map[string]string{}
	for _, spell := range slices.Sorted(maps.Keys(declared)) {
		skills := declared[spell]
		if err := skills.Check(); err != nil {
			return HostSwitches{}, fmt.Errorf("harness spell %s: %w", spell, err)
		}
		for key, value := range skills.Frontmatter {
			if key == "" || strings.ContainsAny(key, ":\n") || strings.Contains(value, "\n") {
				return HostSwitches{}, fmt.Errorf("harness spell %s: skills frontmatter %q: %q is not one front matter line", spell, key, value)
			}
			if err := mergeSwitch(out.Frontmatter, keyOwner, "skills frontmatter key", key, value, spell); err != nil {
				return HostSwitches{}, err
			}
		}
		for file, body := range skills.Files {
			if err := mergeSwitch(out.Files, fileOwner, "skills file", file, body, spell); err != nil {
				return HostSwitches{}, err
			}
		}
	}
	return out, nil
}

func mergeSwitch(into, owner map[string]string, what, name, value, spell string) error {
	prior, ok := into[name]
	if ok && prior != value {
		return fmt.Errorf("harness spells %s and %s both declare %s %q, as %q and %q", owner[name], spell, what, name, prior, value)
	}
	if !ok {
		into[name], owner[name] = value, spell
	}
	return nil
}

// WithHarnessSkills returns a copy of c whose installs carry s in place of the switches the
// embedded harness spells declare.
func (c *Catalog) WithHarnessSkills(s HostSwitches) *Catalog {
	derived := *c
	derived.switches = &HostSwitches{Frontmatter: maps.Clone(s.Frontmatter), Files: maps.Clone(s.Files)}
	return &derived
}

// hostSwitches is what this catalog's installs write beside every skill.
func (c *Catalog) hostSwitches() (HostSwitches, error) {
	if c.switches != nil {
		return *c.switches, nil
	}
	return ShippedHostSwitches()
}

// installSwitches is hostSwitches for the callers that return no error. SkillTar,
// InstallSkillTree, installHarnessSkillPath and gradeDest return that error before
// any of them writes or grades a file, so none reaches the empty answer.
func (c *Catalog) installSwitches() HostSwitches {
	s, err := c.hostSwitches()
	if err != nil {
		return HostSwitches{}
	}
	return s
}

// withFrontmatter adds the switch keys, sorted so the bytes are stable, as the last lines
// of rendered's front matter. RenderSkill quotes the description, so the first line that
// is only --- after the opening one closes the front matter.
func (s HostSwitches) withFrontmatter(rendered []byte) []byte {
	if len(s.Frontmatter) == 0 {
		return rendered
	}
	var lines bytes.Buffer
	for _, key := range slices.Sorted(maps.Keys(s.Frontmatter)) {
		fmt.Fprintf(&lines, "%s: %s\n", key, s.Frontmatter[key])
	}
	end := bytes.Index(rendered[len("---\n"):], []byte("\n---\n")) + len("---\n") + 1
	return slices.Concat(rendered[:end], lines.Bytes(), rendered[end:])
}

// fileNames is the switch files' paths, sorted.
func (s HostSwitches) fileNames() []string { return slices.Sorted(maps.Keys(s.Files)) }

// missing names each switch an installed skill lacks. A front matter line must be in
// body, and a file under skillDir must hold the declared bytes.
func (s HostSwitches) missing(skillDir string, body []byte) []string {
	front, _, _ := strings.Cut(strings.TrimPrefix(string(body), "---\n"), "\n---\n")
	lines := strings.Split(front, "\n")
	var out []string
	for _, key := range slices.Sorted(maps.Keys(s.Frontmatter)) {
		if !slices.Contains(lines, key+": "+s.Frontmatter[key]) {
			out = append(out, fmt.Sprintf("front matter %s: %s", key, s.Frontmatter[key]))
		}
	}
	for _, file := range slices.Sorted(maps.Keys(s.Files)) {
		got, err := os.ReadFile(filepath.Join(skillDir, filepath.FromSlash(file)))
		if err != nil || string(got) != s.Files[file] {
			out = append(out, file)
		}
	}
	return out
}
