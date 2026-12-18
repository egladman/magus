package doctor

import (
	"github.com/egladman/magus/internal/service/identity"
	"github.com/egladman/magus/libs/spell"
	"github.com/egladman/magus/libs/spell/gen/catalog"
	"github.com/egladman/magus/types"
)

// dbProject builds a project whose one spell exposes a "db" service target
// rendering "docker run <args>".
func dbProject(path string, args ...string) *types.Project {
	return distinctDBProject(path, "", args...)
}

func distinctDBProject(path, reason string, args ...string) *types.Project {
	fixture := spell.New(catalog.Docker,
		spell.WithTargets("db"),
		spell.WithServiceTargets("db"),
		spell.Options{Operations: map[string]spell.Op{
			"db": {Command: spell.Command{Bin: "docker", Args: append([]string{"run"}, args...)}},
		}},
		spell.WithServiceView(func(target string) (*spell.ServiceView, bool) {
			if target != "db" || reason == "" {
				return nil, false
			}
			return &spell.ServiceView{Distinct: reason}, true
		}),
	)
	return &types.Project{Path: path, ResolvedSpells: []*spell.Spell{fixture}}
}

func (s *doctorSuite) TestCollectMembersRendersServiceTargets() {
	members := collectMembers([]*types.Project{
		dbProject("web", "-e", "POSTGRES_DB=api", "-p", "5432:5432", "postgres:15"),
	}, nil)
	s.Require().Len(members, 1)
	s.Equal("web:db", members[0].Name)
	s.Equal("docker", members[0].Service.Command.Bin)
}

func (s *doctorSuite) TestCollectMembersSkipsCommandTargets() {
	fixture := spell.New("go",
		spell.WithTargets("build"),
		spell.Options{Operations: map[string]spell.Op{
			"build": {Command: spell.Command{Bin: "go", Args: []string{"build"}}},
		}},
	)
	p := &types.Project{Path: "svc", ResolvedSpells: []*spell.Spell{fixture}}
	s.Empty(collectMembers([]*types.Project{p}, nil))
}

func (s *doctorSuite) TestNearDuplicatesFindsPostgres() {
	projects := []*types.Project{
		dbProject("web", "-e", "POSTGRES_DB=api", "-p", "5432:5432", "postgres:15"),
		dbProject("billing", "-e", "POSTGRES_DB=billing", "-p", "5432:5432", "postgres:15"),
	}
	clusters := NearDuplicates(projects, nil)
	s.Require().Len(clusters, 1)
	s.Equal("postgres", clusters[0].Image)
	s.Require().Len(clusters[0].Members, 2)
	s.Equal("billing:db", clusters[0].Members[0].Name)
	s.Equal("web:db", clusters[0].Members[1].Name)
}

func (s *doctorSuite) TestNearDuplicatesIgnoresIdenticalServices() {
	projects := []*types.Project{
		dbProject("a", "-e", "POSTGRES_DB=shared", "-p", "5432:5432", "postgres:15"),
		dbProject("b", "-e", "POSTGRES_DB=shared", "-p", "5432:5432", "postgres:15"),
	}
	s.Empty(NearDuplicates(projects, nil))
}

// The distinct reason lives on the op, so a member built from the argv alone drops it.
func (s *doctorSuite) TestCollectMembersCarriesTheDistinctReason() {
	members := collectMembers([]*types.Project{
		distinctDBProject("web", "pinned to 14 until the extension lands", "-p", "5432:5432", "postgres:15"),
	}, nil)
	s.Require().Len(members, 1)
	s.Equal("pinned to 14 until the extension lands", members[0].Service.Distinct)
}

// One member opted out leaves a cluster of one, which is not a near-duplicate.
func (s *doctorSuite) TestDistinctSilencesTheNearDuplicateWarning() {
	projects := []*types.Project{
		distinctDBProject("web", "api needs its own volume", "-e", "POSTGRES_DB=api", "-p", "5432:5432", "postgres:15"),
		dbProject("billing", "-e", "POSTGRES_DB=billing", "-p", "5432:5432", "postgres:15"),
	}
	s.Empty(NearDuplicates(projects, nil))
}

// A check over members without reasons can only find nothing, so the members must carry them.
func (s *doctorSuite) TestUnusedDistinctFindsAStaleSuppression() {
	projects := []*types.Project{
		distinctDBProject("solo", "kept separate while we migrate", "-p", "5432:5432", "postgres:15"),
	}
	s.Equal([]string{"solo:db"}, identity.UnusedDistinct(collectMembers(projects, nil)))
}
