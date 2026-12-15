package project

import (
	"os"
	"path/filepath"

	"github.com/egladman/magus/internal/file"
	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/spell"
	"github.com/egladman/magus/types"
)

const cacheAPIVersion types.APIVersion = "magus.workspace-cache/v1alpha1"

const wsCacheFile = ".magus/workspace.cache.json"

type wsCache struct {
	APIVersion cacheStamp               `json:"v"`
	Projects   map[string]cachedProject `json:"projects"`
	DirMtimes  map[string]int64         `json:"dir_mtimes"`
}

// cacheStamp is wsCache's version, reading the 1 an older magus wrote as
// cacheAPIVersion. compat(until: the next release): every worktree's
// binary rewrites the cache, and refusing the other's means a full walk.
type cacheStamp types.APIVersion

func (s *cacheStamp) UnmarshalJSON(b []byte) error {
	if string(b) == "1" {
		*s = cacheStamp(cacheAPIVersion)
		return nil
	}
	var v types.APIVersion
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	*s = cacheStamp(v)
	return nil
}

type cachedProject struct {
	Path   string   `json:"path"`
	Dir    string   `json:"dir"`
	Spells []string `json:"spells,omitempty"`
}

func loadWSCache(root string) (*wsCache, bool) {
	data, err := os.ReadFile(filepath.Join(root, wsCacheFile))
	if err != nil {
		return nil, false
	}
	var c wsCache
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, false
	}
	if c.APIVersion != cacheStamp(cacheAPIVersion) {
		return nil, false
	}
	return &c, true
}

// valid reports whether all recorded directory mtimes are still current.
func (c *wsCache) valid() bool {
	for path, expectedNs := range c.DirMtimes {
		info, err := os.Lstat(path)
		if err != nil || info.ModTime().UnixNano() != expectedNs {
			return false
		}
	}
	return true
}

// saveWSCache writes the workspace cache; errors are non-fatal (triggers full walk next time).
func saveWSCache(root string, ws *types.Workspace, dirMtimes map[string]int64) {
	projects := make(map[string]cachedProject, len(ws.Projects))
	for k, p := range ws.Projects {
		spells := make([]string, len(p.Spells))
		copy(spells, p.Spells)
		projects[k] = cachedProject{
			Path:   p.Path,
			Dir:    p.Dir,
			Spells: spells,
		}
	}
	c := wsCache{
		APIVersion: cacheStamp(cacheAPIVersion),
		Projects:   projects,
		DirMtimes:  dirMtimes,
	}
	data, err := json.Marshal(c)
	if err != nil {
		return
	}
	// Not fsync'd: a cache lost to a crash is a full walk, which costs less than a flush on
	// every load.
	_ = file.ReplaceFile(filepath.Join(root, wsCacheFile), data, 0o600)
}

// restoreFromCache reconstructs a *types.Workspace from c, re-binding spells from the registry.
func restoreFromCache(root string, c *wsCache) *types.Workspace {
	all := defaultRegistry.All()
	spellByName := make(map[string]*spell.Spell, len(all))
	for _, s := range all {
		spellByName[s.Name()] = s
	}

	ws := &types.Workspace{Root: root, Projects: make(map[string]*types.Project, len(c.Projects))}
	for key, cp := range c.Projects {
		// Only magusfile-discovered projects are cached: the walk is what this cache
		// replays, and a provider's projects are folded in after every open (they are
		// not part of the tree walk and have their own cache).
		p := &types.Project{Path: cp.Path, Dir: cp.Dir, Origin: types.OriginMagusfile}
		for _, name := range cp.Spells {
			if s, ok := spellByName[name]; ok {
				p.AttachSpell(s)
			}
		}
		ws.Projects[key] = p
	}
	return ws
}
