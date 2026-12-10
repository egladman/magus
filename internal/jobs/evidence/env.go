package evidence

import (
	"context"

	"github.com/egladman/magus"
	"github.com/egladman/magus/internal/config"
	"github.com/egladman/magus/internal/graph/knowledge"
	"github.com/egladman/magus/internal/jobs"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/types"
)

// Env is what the caller supplies: the loaded config, and the loaders that live with the
// command line. A field a read never reaches may stay nil.
//
// Graph evidence stays outside internal/job because cache, guard, bindings and workspace
// already depend on job.
type Env struct {
	Config  config.Config
	Version string
	// Options are what every workspace the CLI opens is given.
	Options []magus.Option
	// LoadMagus opens the workspace at root.
	LoadMagus func(ctx context.Context, root string) (*magus.Magus, error)
	// RootStale and FindStale judge the stale symbol indexes of the workspace at root and
	// of an opened one.
	RootStale func(ctx context.Context, root string) []types.KnowledgeStaleIndex
	FindStale func(ctx context.Context, m *magus.Magus) []types.KnowledgeStaleIndex
	// RootRefsGraph and RootDomainGraph load the symbol graph and the domain graph of the
	// workspace at root; RefsGraph and DomainGraph do the same for an opened one.
	RootRefsGraph   func(ctx context.Context, root string) (*knowledge.Graph, error)
	RootDomainGraph func(ctx context.Context, root string) (*knowledge.Graph, error)
	RefsGraph       func(ctx context.Context, m *magus.Magus) (*knowledge.Graph, error)
	DomainGraph     func(ctx context.Context, m *magus.Magus) (*knowledge.Graph, error)
	// Notes are the regenerated outputs and unrun gates of row in m.
	Notes func(ctx context.Context, m *magus.Magus, row jobtypes.Job) ([]jobs.RegeneratedOutput, []jobs.UnrunGate)
	// HolderCell names a row's holder in a plan diagram.
	HolderCell func(row jobtypes.Job) string
	// GateMergeScanLimit is how many commits the green-gate scan reads for a merge.
	GateMergeScanLimit int
}
