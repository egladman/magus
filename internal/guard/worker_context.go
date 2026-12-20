package guard

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/egladman/magus/internal/file"
	"github.com/egladman/magus/internal/guard/builtin"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/types"
)

const advisoryModelTierContextCap hint.MarkerKind = "model-tier-context-cap"

func adviseModelTierContext(ctx context.Context, deps Dependencies, at location, who hookAttribution, facts hint.Gate, lease string) advice {
	if lease == "" || at.cacheDir == "" {
		return advice{}
	}
	if s, _ := deps.setting(string(advisoryModelTierContextCap)); s.Decision == builtin.Off {
		return advice{}
	}
	// Taking a job changes the main thread's write scope. Its context still
	// belongs to the integrating session, even while the worker row is live.
	thread, _, usage := callerCost(at, who, lease, facts)
	if thread == types.AgentThreadMain {
		return advice{}
	}
	tokens := int64(0)
	if usage != nil {
		tokens = usage.Tokens
	} else if thread == types.AgentThreadUnknown {
		tokens = readCostState(facts).Tokens
	}
	if tokens <= 0 {
		return advice{}
	}
	me, ok := leaseRow(ctx, at, lease)
	if !ok || !me.State.Live() || me.ModelTier == nil {
		return advice{}
	}
	limit := tierContextCap(deps, facts, me)
	if limit <= 0 || tokens <= limit {
		return advice{}
	}
	if thread == types.AgentThreadUnknown {
		return advice{
			Say: fmt.Sprintf("magus workspace: cannot attribute the session context to a worker on lease %s. The session has %s tokens and the %s tier caps workers at %s.", me.ID, kTokens(tokens), me.ModelTier.Name, kTokens(limit)),
			Why: "This host supplied no worker identity. Use an identified worker for this lease so its own context can be measured.",
		}
	}
	return advice{
		Say: fmt.Sprintf("magus workspace: %s uses %s tokens of context, above the %s limit of %s. Report progress and stop.",
			me.ID, kTokens(tokens), me.ModelTier.Name, kTokens(limit)),
		Why: "The coordinator can split the remaining work or assign it to a tier with a larger context window.",
	}
}

// Cache the limit per job and tier to avoid loading the workspace on every write.
// Retry a failed lookup on the next write.
func tierContextCap(deps Dependencies, facts hint.Gate, row job.Job) int64 {
	kind := agentMarkerKind("model-tier-cap-", fmt.Sprintf("%s\x00%s\x00%s", row.ID, row.ModelTier.Name, strconv.Itoa(row.ModelTier.Rank)))
	path := ""
	if facts.CacheDir() != "" {
		path = hint.MarkerPath(facts.CacheDir(), facts.Session(), kind)
		if body, err := os.ReadFile(path); err == nil {
			if n, err := strconv.ParseInt(strings.TrimSpace(string(body)), 10, 64); err == nil {
				return n
			}
		}
	}
	if deps.ModelTiers == nil {
		return 0
	}
	set := deps.ModelTiers()
	if set == nil {
		return 0
	}
	var limit int64
	if forked, ok := tierIn(set, row); ok {
		// tierIn takes the tier from set itself, so Bounds cannot refuse it as foreign.
		bounds, _ := forked.set.Bounds(forked.tier)
		limit = bounds.MaxContext
	}
	if path != "" {
		_ = file.ReplaceFile(path, []byte(strconv.FormatInt(limit, 10)), 0o644)
	}
	return limit
}
