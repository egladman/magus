package types

// ReclaimDiskCommand is the shipped command a person or an agent runs to trim
// declared caches and remove finished worktrees, printing what really happened.
const ReclaimDiskCommand = `magus buzz -e 'import "std"; import "magus/disk"; final tick = disk\tick(disk\DiskTickOptions{ force = true }); if (tick.error -> e) { std\print("magus: the reclaim stopped: {e.message}"); } else { std\print(if (tick.value!.line == "") "magus: disk reclaim had nothing to do." else tick.value!.line); }'`

// DiskUsage mirrors fs\diskUsage's record: the filesystem holding Path. FreeBytes is
// what an unprivileged process may still write, which on most filesystems is less than
// the blocks the kernel reports free, because some are reserved for root.
type DiskUsage struct {
	Path       string
	TotalBytes int64
	FreeBytes  int64
}

// TrimReport mirrors fs\trimOldest's record. Sizes are in bytes and times in Unix
// milliseconds.
type TrimReport struct {
	Dir          string
	BeforeBytes  int64
	AfterBytes   int64
	RemovedFiles int
	RemovedBytes int64
	// CutoffMs is the modification time older than which files were removed, 0 when the
	// directory was already within budget and nothing was.
	CutoffMs float64
	// Stopped is why the trim ended before reaching the budget: "" when it did, else the
	// timeout, or the fence that keeps every file modified within keepWithin.
	Stopped string
}

// SpellCache is one cache a spell the workspace resolves declares a trim budget for, where
// this process's environment locates it.
type SpellCache struct {
	Spell string `json:"spell"`
	Env   string `json:"env"`
	Dir   string `json:"dir"`
	// TrimMB is the size in MiB a reclaim trims it back to, never below 1: a cache declared
	// with no budget is left out.
	TrimMB int `json:"trim_mb" buzz:"trimMb"`
}

// DiskReclaim is what a reclaim reads off the workspace: the caches it may trim, and the
// command a person runs to see what it left for them.
type DiskReclaim struct {
	Caches []SpellCache `json:"caches"`
	// ListCommand is the script serving event:disk-low here, "" when none does.
	ListCommand string `json:"list_command" buzz:"listCommand"`
}

// DiskSample is one line of the disk store the reclaim hook appends to: the free space it
// saw, and what it started or finished. At is Unix milliseconds. The disk module
// and doctor use these JSON keys for the shared history.
type DiskSample struct {
	At         float64 `json:"at"`
	Path       string  `json:"path"`
	TotalBytes int64   `json:"total_bytes"`
	FreeBytes  int64   `json:"free_bytes"`
	// Action is "sample" for a reading alone, "started" when the hook began a reclaim
	// chunk, and "reclaimed" when a chunk finished; Detail says what that chunk did.
	Action string `json:"action"`
	Detail string `json:"detail"`
}

// DiskPlanOptions selects the base revision and additional worktree roots.
// Caches requests a trim of workspace-declared caches on apply.
type DiskPlanOptions struct {
	Base         string
	KeepRecentMs float64
	Include      []string `json:",omitempty"`
	Measure      bool
	Caches       bool
	KeepWithinMs float64
}

// DiskPlan is the inventory shown for confirmation or returned after apply.
type DiskPlan struct {
	Root      string
	Base      string
	Options   DiskPlanOptions
	Worktrees []DiskWorktree `json:",omitempty"`
	Branches  []DiskBranch   `json:",omitempty"`
	Totals    DiskTotals
	Applied   bool
	Trimmed   string
	Seal      string
}

// DiskWorktree retains the checkout's identity, protections and outcome.
// KiB is -1 if not measured. Caches are included in that measurement.
type DiskWorktree struct {
	Path     string
	Name     string
	Branch   string
	Tip      string
	Identity string
	Class    string
	Reasons  []string    `json:",omitempty"`
	Keys     []string    `json:",omitempty"`
	KiB      int64       `buzz:"kib"`
	Caches   []DiskCache `json:",omitempty"`
	Result   string
}

// DiskBranch is an agent branch and its expected tip. Path identifies
// the checkout to remove first, or is empty for a branch with no holder.
type DiskBranch struct {
	Name     string
	Tip      string
	Identity string
	Path     string
	Class    string
	Reasons  []string `json:",omitempty"`
	Result   string
}

// DiskCache is ignored build state measured inside a worktree.
type DiskCache struct {
	Path string
	Kind string
	KiB  int64 `buzz:"kib"`
}

// DiskTotals summarizes eligibility before removal.
type DiskTotals struct {
	Worktrees          int
	RemovableWorktrees int
	RemovableKiB       int64 `buzz:"removableKib"`
	Branches           int
	Kept               int
	KeptBy             map[string]int `json:",omitempty"`
}

// DiskTickOptions allows a direct request to bypass the pressure triggers.
type DiskTickOptions struct {
	Force bool
}

// DiskTickReport describes a bounded maintenance run.
type DiskTickReport struct {
	Ran  bool
	Line string
}

// DiskPending reports whether to schedule a tick and what to tell the user.
type DiskPending struct {
	Due  bool
	Line string
}
