package spell

import (
	"fmt"
	"io/fs"
	"os"
	"path"
	"strings"
	"testing"

	"github.com/egladman/magus/spells"
	"github.com/egladman/magus/types"
	"github.com/stretchr/testify/suite"
)

type SlotPolicySuite struct {
	suite.Suite
}

func TestSlotPolicySuite(t *testing.T) {
	suite.Run(t, new(SlotPolicySuite))
}

func (s *SlotPolicySuite) TestSpellModuleDeclaresTheSlotTypes() {
	for _, name := range []string{"SlotHistory", "SlotMeasures", "SlotClaim"} {
		s.Contains(slotTypesSource, fmt.Sprintf("export object %s {", name), "magus/spell declares %s", name)
	}
	s.Contains(SpellModuleSource, slotTypesSource)
}

func (s *SlotPolicySuite) TestAMagusfilePolicyAnswersFromItsMeasures() {
	const module = `import "magus";
export fun policy(m: magus\SlotMeasures) > magus\SlotClaim {
    return magus\SlotClaim{ floor = m.cores, ceiling = m.cores * 2 };
}`
	policy, err := LoadSlotPolicy(s.T().Context(), "slots.buzz", module, "policy")
	s.Require().NoError(err)
	claim, err := policy(s.T().Context(), types.SlotMeasures{Cores: 3, Target: "build"})
	s.Require().NoError(err)
	s.Equal(types.SlotClaim{Floor: 3, Ceiling: 6}, claim)
}

func (s *SlotPolicySuite) TestASpellPolicyReadsItsOpAndHistory() {
	const module = `import "magus/spell";
export fun policy(m: SlotMeasures) > SlotClaim {
    if (m.op == "test" and m.history.runs > 0) {
        return SlotClaim{ floor = 4, ceiling = 8 };
    }
    return SlotClaim{ floor = 1, ceiling = 1 };
}`
	policy, err := LoadSlotPolicy(s.T().Context(), "spell go", module, "policy")
	s.Require().NoError(err)
	claim, err := policy(s.T().Context(), types.SlotMeasures{Op: "test", History: types.SlotHistory{Runs: 3}})
	s.Require().NoError(err)
	s.Equal(types.SlotClaim{Floor: 4, Ceiling: 8}, claim)
	claim, err = policy(s.T().Context(), types.SlotMeasures{Op: "lint"})
	s.Require().NoError(err)
	s.Equal(types.SlotClaim{Floor: 1, Ceiling: 1}, claim, "a serial op claims one slot on purpose")
}

func (s *SlotPolicySuite) TestAModuleThatImportsAHostModuleIsRefused() {
	const module = `import "magus";
import "fs";
export fun policy(m: magus\SlotMeasures) > magus\SlotClaim {
    return magus\SlotClaim{ floor = 1, ceiling = 1 };
}`
	_, err := LoadSlotPolicy(s.T().Context(), "slots.buzz", module, "policy")
	s.Require().ErrorIs(err, types.SlotPolicyImportsHostModule, "the whole module runs without host modules, even where the policy reads none")
	s.Contains(err.Error(), `"fs"`)
}

func (s *SlotPolicySuite) TestAnInvalidClaimFailsTheCall() {
	const module = `import "magus";
export fun policy(m: magus\SlotMeasures) > magus\SlotClaim {
    return magus\SlotClaim{ floor = 3, ceiling = 2 };
}`
	policy, err := LoadSlotPolicy(s.T().Context(), "slots.buzz", module, "policy")
	s.Require().NoError(err)
	_, err = policy(s.T().Context(), types.SlotMeasures{})
	s.Require().ErrorIs(err, types.SlotClaimInvalid)
}

func (s *SlotPolicySuite) TestAMissingFunIsNamed() {
	_, err := LoadSlotPolicy(s.T().Context(), "slots.buzz", `import "magus";`, "policy")
	s.Require().Error(err)
	s.Contains(err.Error(), "defines no top-level fun policy")
}

func (s *SlotPolicySuite) TestPolicyModuleFindsTheDefiningModule() {
	module, own, err := PolicyModule(`export fun policy(m: SlotMeasures) > SlotClaim { return SlotClaim{ floor = 1, ceiling = 1 }; }`, "policy")
	s.Require().NoError(err)
	s.True(own)
	s.Empty(module)

	module, own, err = PolicyModule(`import "./slots" as slots;
export fun mgs_getSlotPolicy() > fun (m: SlotMeasures) > SlotClaim { return slots\policy; }`, "policy")
	s.Require().NoError(err)
	s.False(own)
	s.Equal("./slots", module)
}

func (s *SlotPolicySuite) TestPolicyModuleRefusesWhatItCannotRead() {
	_, _, err := PolicyModule(`import "spells/golang/spell" as go;
export fun mgs_getSlotPolicy() > fun (m: SlotMeasures) > SlotClaim { return go\policy; }`, "policy")
	s.Require().Error(err)
	s.Contains(err.Error(), "not a local module")

	_, _, err = PolicyModule(`export fun x() > void {}`, "")
	s.Require().Error(err)
	s.Contains(err.Error(), "anonymous fun")
}

func (s *SlotPolicySuite) TestResolveLocatesTheSpellsPolicy() {
	const src = `import "magus/spell";
export fun mgs_getName() > str { return "serial"; }
fun serial(m: SlotMeasures) > SlotClaim { return SlotClaim{ floor = 1, ceiling = 1 }; }
export fun mgs_getSlotPolicy() > fun (m: SlotMeasures) > SlotClaim { return serial; }`
	spec, err := resolve(s.T(), src)
	s.Require().NoError(err)
	s.Equal(&spells.SlotPolicySource{Func: "serial", Source: src}, spec.SlotPolicy)
}

// A built-in's policy is loaded only once a step claims slots. This test loads each the
// same way, so a policy module importing a host module fails here first.
func (s *SlotPolicySuite) TestEveryBuiltinPolicyLoads() {
	for name, spec := range Builtins() {
		src := spec.SlotPolicy
		if len(spec.Ops) == 0 {
			continue
		}
		if !s.NotNilf(src, "spell %s declares ops and no slot policy", name) {
			continue
		}
		module := src.Source
		if module == "" {
			dir, ok := ShippedDir(name)
			s.Require().True(ok, name)
			data, err := fs.ReadFile(spells.Shipped(), path.Join(dir, strings.TrimPrefix(src.Module, "./")+".buzz"))
			s.Require().NoError(err, name)
			module = string(data)
		}
		policy, err := LoadSlotPolicy(s.T().Context(), "spell "+name, module, src.Func)
		s.Require().NoErrorf(err, "spell %s", name)
		_, err = policy(s.T().Context(), types.SlotMeasures{Cores: 16, Op: "probe"})
		s.NoErrorf(err, "spell %s answers", name)
	}
}

// experimental/nx is not embedded, so Builtins never reaches its policy.
func (s *SlotPolicySuite) TestTheExperimentalNxPolicyLoads() {
	data, err := os.ReadFile("../../spells/experimental/nx/slots.buzz")
	s.Require().NoError(err)
	policy, err := LoadSlotPolicy(s.T().Context(), "spell nx", string(data), "slotPolicy")
	s.Require().NoError(err)
	claim, err := policy(s.T().Context(), types.SlotMeasures{Cores: 16, Op: "build"})
	s.Require().NoError(err)
	s.Equal(4, claim.Floor)
}

func (s *SlotPolicySuite) TestResolveRefusesAPolicyThatIsNotAFun() {
	const src = `import "magus/spell";
export fun mgs_getName() > str { return "wrong"; }
export fun mgs_getSlotPolicy() > SlotClaim { return SlotClaim{ floor = 1, ceiling = 1 }; }`
	_, err := resolve(s.T(), src)
	s.Require().ErrorIs(err, types.SpellContractViolated)
}
