package types

// ReclaimDiskSnippet runs one foreground reclaim and reports its outcome.
const ReclaimDiskSnippet = `import "std"; import "magus/io" as disk; fun main() > void !> any { final tick = disk\tick(disk\DiskTickOptions{ force = true }); if (tick.error -> e) { throw e.message; } std\print(if (tick.value!.line == "") "magus: disk reclaim had nothing to do." else tick.value!.line); }`

// ReclaimDiskCommand is the command printed in disk pressure diagnostics.
const ReclaimDiskCommand = "magus buzz -e '" + ReclaimDiskSnippet + "'"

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
	Base         string   `json:"base"`
	KeepRecentMs float64  `json:"keep_recent_ms"`
	Include      []string `json:"include,omitempty"`
	Measure      bool     `json:"measure"`
	Caches       bool     `json:"caches"`
	KeepWithinMs float64  `json:"keep_within_ms"`
}

// DiskPlan is the inventory shown for confirmation or returned after apply.
type DiskPlan struct {
	Root      string          `json:"root"`
	Base      string          `json:"base"`
	Options   DiskPlanOptions `json:"options"`
	Worktrees []DiskWorktree  `json:"worktrees,omitempty"`
	Branches  []DiskBranch    `json:"branches,omitempty"`
	Totals    DiskTotals      `json:"totals"`
	Applied   bool            `json:"applied"`
	Trimmed   string          `json:"trimmed"`
	Seal      string          `json:"seal"`
}

// DiskWorktree retains the checkout's identity, protections and outcome.
// KiB is -1 if not measured. Caches are included in that measurement.
type DiskWorktree struct {
	Path     string      `json:"path"`
	Name     string      `json:"name"`
	Branch   string      `json:"branch"`
	Tip      string      `json:"tip"`
	Identity string      `json:"identity"`
	Class    string      `json:"class"`
	Reasons  []string    `json:"reasons,omitempty"`
	Keys     []string    `json:"keys,omitempty"`
	KiB      int64       `json:"kib" buzz:"kib"`
	Caches   []DiskCache `json:"caches,omitempty"`
	Result   string      `json:"result"`
}

// DiskBranch is an agent branch and its expected tip. Path identifies
// the checkout to remove first, or is empty for a branch with no holder.
type DiskBranch struct {
	Name     string   `json:"name"`
	Tip      string   `json:"tip"`
	Identity string   `json:"identity"`
	Path     string   `json:"path"`
	Class    string   `json:"class"`
	Reasons  []string `json:"reasons,omitempty"`
	Result   string   `json:"result"`
}

// DiskCache is ignored build state measured inside a worktree.
type DiskCache struct {
	Path string `json:"path"`
	Kind string `json:"kind"`
	KiB  int64  `json:"kib" buzz:"kib"`
}

// DiskTotals summarizes eligibility before removal.
type DiskTotals struct {
	Worktrees          int            `json:"worktrees"`
	RemovableWorktrees int            `json:"removable_worktrees"`
	RemovableKiB       int64          `json:"removable_kib" buzz:"removableKib"`
	Branches           int            `json:"branches"`
	Kept               int            `json:"kept"`
	KeptBy             map[string]int `json:"kept_by,omitempty"`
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
