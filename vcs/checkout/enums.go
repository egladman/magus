package checkout

import "github.com/egladman/magus/libs/reagent/enum"

var (
	kinds    = enum.Set[Kind]{"primary", "magus", "managed", "other"}
	policies = enum.Set[Policy]{"remove", "keep"}
	phases   = enum.Set[Phase]{"used", "unused"}
)

func (v Kind) Values() []string { return kinds.Strings() }
func (v Kind) Valid() bool      { return kinds.Valid(v) }
func (v Kind) String() string   { return enum.String(v) }

func (v Policy) Values() []string { return policies.Strings() }
func (v Policy) Valid() bool      { return policies.Valid(v) }
func (v Policy) String() string   { return enum.String(v) }

func (v Phase) Values() []string { return phases.Strings() }
func (v Phase) Valid() bool      { return phases.Valid(v) }
func (v Phase) String() string   { return enum.String(v) }
