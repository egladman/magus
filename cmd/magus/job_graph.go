package main

import (
	"context"
	"flag"
	"os"
	"time"

	internalci "github.com/egladman/magus/internal/ci"
	"github.com/egladman/magus/internal/commands"
	"github.com/egladman/magus/internal/graph/knowledge"
	"github.com/egladman/magus/internal/jobs"
	"github.com/egladman/magus/internal/jobs/evidence"
	"github.com/egladman/magus/libs/clikit/exit"
	"github.com/egladman/magus/libs/clikit/output"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/types"

	"github.com/egladman/magus"
	flaggen "github.com/egladman/magus/cmd/magus/gen"
)

// jobEvidenceEnv is what internal/job/evidence asks of the command line.
func jobEvidenceEnv() evidence.Env {
	return evidence.Env{
		Config:  globalCfg,
		Version: version,
		Options: cliOptions(),
		LoadMagus: func(ctx context.Context, root string) (*magus.Magus, error) {
			return loadMagus(ctx, root)
		},
		RootStale: staleIndexes,
		FindStale: func(ctx context.Context, m *magus.Magus) []types.KnowledgeStaleIndex {
			return findStaleIndexes(ctx, m)
		},
		RootRefsGraph: func(ctx context.Context, root string) (*knowledge.Graph, error) {
			return loadKnowledgeGraphForRefs(ctx, root, false, "")
		},
		RootDomainGraph: func(ctx context.Context, root string) (*knowledge.Graph, error) {
			return loadKnowledgeGraph(ctx, root, false, false, false)
		},
		RefsGraph: func(ctx context.Context, m *magus.Magus) (*knowledge.Graph, error) {
			return loadRefsGraph(ctx, m, globalCfg, false, "")
		},
		DomainGraph: func(ctx context.Context, m *magus.Magus) (*knowledge.Graph, error) {
			return graphReads.LoadGraph(ctx, m, globalCfg, false, false, false)
		},
		Notes: func(ctx context.Context, m *magus.Magus, row jobtypes.Job) ([]jobs.RegeneratedOutput, []jobs.UnrunGate) {
			notes := jobs.RowNotesWith(ctx, m.Root(), m.All(), row, hostForegroundMax(ctx, m), m.CheckGrader())
			return notes.RegeneratedOutside, notes.UnrunGates
		},
		HolderCell:         jobs.HolderCell,
		GateMergeScanLimit: internalci.GateMergeScanLimit,
	}
}

func newJobGraph(root string, rebuild bool) *evidence.Graph {
	return evidence.New(root, rebuild, jobEvidenceEnv())
}

func jobRefusesTheGate(ctx context.Context, root string, row jobtypes.Job) error {
	return evidence.RefusesTheGate(ctx, root, row, jobEvidenceEnv())
}

func graphsByTree(root string, rootGraph *evidence.Graph, rebuild bool) func(tree string) *evidence.Graph {
	return evidence.ByTree(root, rootGraph, rebuild, jobEvidenceEnv())
}

func jobObserver(root string, graphIn func(tree string) *evidence.Graph) jobs.Observer {
	return evidence.Observer(root, graphIn, jobEvidenceEnv())
}

// jobGraphCommand is `magus job graph`: the live plan as diagrams that fit
// magus/diagram's budgets. -o svg writes them and prints each path.
func jobGraphCommand(ctx context.Context, root string, args []string) error {
	var gf *flaggen.JobGraphFlags
	pos, err := commandParse("job graph", args, func(fs *flag.FlagSet) {
		gf = flaggen.BindJobGraph(fs)
		fs.Usage = func() { commands.WriteJobGraphUsage(os.Stderr, func() { printOwnDefaults(fs) }) }
	})
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return exit.Usagef("magus job graph: takes no arguments (got %q)", pos[0])
	}
	opts, err := output.Parse(global.output, outputSVG)
	if err != nil {
		return exit.Usagef("magus job graph: %s", err)
	}
	if gf.Dir != "" && opts.Format != outputSVG {
		return exit.Usagef("magus job graph: --dir names where -o svg writes; add -o svg")
	}
	root = resolveRootOrEmpty(root)
	store, err := openJobs(ctx, root, jobOpen{})
	if err != nil {
		return err
	}
	list, err := store.Report(ctx, time.Now().Unix(), globalCfg.Jobs.StaleAfter)
	if err != nil {
		return err
	}
	list, _ = jobs.WithoutEnded(list)
	plan := jobs.NewPlan(list.Jobs)
	figs := plan.Diagrams()
	switch opts.Format {
	case outputSVG:
		dir, err := evidence.PlanSVGDir(root, gf.Dir, globalCfg)
		if err != nil {
			return err
		}
		paths, err := evidence.WritePlanSVGs(ctx, plan, figs, dir, jobs.HolderCell)
		if err != nil {
			return err
		}
		return emitNames(os.Stdout, paths)
	case outputName:
		ids := make([]string, len(figs))
		for i, f := range figs {
			ids[i] = f.ID
		}
		return emitNames(os.Stdout, ids)
	case outputText:
		plan.Print(os.Stdout, figs, jobs.HolderCell)
		return nil
	case outputJSON, outputJSONL, outputTemplate, outputYAML:
	}
	return emitFormatted(opts, figs)
}

// outputSVG is `magus job graph`'s own -o format.
const outputSVG output.Format = "svg"
