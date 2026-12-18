package tool

import (
	"cmp"
	"slices"
	"time"

	spells "github.com/egladman/magus/libs/spell"
	"github.com/egladman/magus/types"
)

// Sort breaks ties on spell because two spells can declare the same binary.
func Sort(statuses []types.ToolStatus) {
	slices.SortFunc(statuses, func(a, b types.ToolStatus) int {
		return cmp.Or(cmp.Compare(a.Project, b.Project), cmp.Compare(a.Bin, b.Bin), cmp.Compare(a.Spell, b.Spell))
	})
}

// Status distinguishes a failed probe from a missing binary.
func Status(project, bin, spell string, t spells.Tool, projBounds spells.VersionBounds, raw string, probeErr error) types.ToolStatus {
	window := t.Supported.Intersect(projBounds)
	row := types.ToolStatus{
		Project: project, Bin: bin, Spell: spell,
		SpellBounds:     t.Supported.Window(),
		WorkspaceBounds: projBounds.Window(),
		Effective:       window.Window(),
		Lifecycle:       t.Lifecycle,
	}
	if probeErr != nil {
		// Could not run at all: the only outcome that means "not installed".
		row.Verdict, row.ProbeError = types.ToolVerdictUnprobed, probeErr.Error()
		return row
	}
	v, ok := spells.ExtractVersion(raw)
	if !ok {
		// It ran and said something unreadable. "not found" would be a claim about a
		// binary that is demonstrably present.
		row.Verdict = types.ToolVerdictUnreadable
		return row
	}
	row.InstalledVersion = v
	switch window.Check(row.InstalledVersion) {
	case spells.VerdictTooOld:
		row.Verdict, row.DiagnosticCode = types.ToolVerdictTooOld, string(types.ToolTooOld)
	case spells.VerdictTooNew:
		row.Verdict, row.DiagnosticCode = types.ToolVerdictTooNew, string(types.ToolTooNew)
	case spells.VerdictInside:
		row.Verdict = types.ToolVerdictInside
	case spells.VerdictUnknown:
		// An unparsed bound leaves nothing to compare. Explicit rather than defaulting to
		// inside: "could not check" must not read as "fine".
		row.Verdict = types.ToolVerdictUnknown
	}
	return row
}

// JoinLifecycle leaves unwired rows blank and marks unmatched releases unknown.
func JoinLifecycle(row *types.ToolStatus, state string, lifecycles []spells.Lifecycle, now time.Time) {
	if row.Lifecycle == "" || state == types.LifecycleUnwired {
		return
	}
	row.Support = string(spells.SupportUnknown)
	i := slices.IndexFunc(lifecycles, func(l spells.Lifecycle) bool { return l.Key == row.Lifecycle })
	if i < 0 || row.InstalledVersion == "" {
		return
	}
	c, support := lifecycles[i].PlaceVersion(row.InstalledVersion, now)
	row.Cycle, row.EOL, row.Support = c.Cycle, c.EOL, string(support)
}
