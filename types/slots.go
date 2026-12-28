package types

import (
	"context"
	"fmt"
)

// SlotPolicy is a slot policy as core calls it. A nil SlotPolicy does not answer, so
// resolution asks the next layer.
type SlotPolicy func(ctx context.Context, m SlotMeasures) (SlotClaim, error)

// SlotMeasures is what core hands a slot policy, `fun(m: SlotMeasures) > SlotClaim`.
// Live load is never a measure.
//
// A target's claim folds one policy call per op its body reaches. Ops lists the fold
// and Op is the one this call sizes; both are empty when the body reaches no op.
// DeclaredSlots is the magusfile's `slots` cap, 0 when none.
type SlotMeasures struct {
	Cores       int `json:"cores"`
	BudgetSlots int `json:"budget_slots"`
	// A cap answers before any policy is asked, so a policy reads 0 here.
	DeclaredSlots int         `json:"declared_slots,omitzero"`
	Target        string      `json:"target"`
	Op            string      `json:"op,omitempty"`
	Ops           []string    `json:"ops,omitempty"`
	History       SlotHistory `json:"history"`
}

// SlotHistory is a step's measured past. Runs is 0 for a step with none, and the
// other fields are then zero. P75CPUPerWall is the 75th percentile of CPU time over
// wall time, in cores. Saturated reports that the last run used every slot of
// LastGrant, its grant.
type SlotHistory struct {
	Runs          int     `json:"runs,omitzero"`
	P75CPUPerWall float64 `json:"p75_cpu_per_wall,omitzero"`
	Saturated     bool    `json:"saturated,omitzero"`
	LastGrant     int     `json:"last_grant,omitzero"`
}

// SlotClaim is a slot policy's answer: the fewest slots a step may start with and the
// most it may take. Core clamps both to the budget; [SlotClaim.Validate] refuses a
// claim no clamp can repair.
type SlotClaim struct {
	Floor   int `json:"floor"`
	Ceiling int `json:"ceiling"`
}

// Validate refuses a floor or ceiling of zero or less, and a floor above its ceiling,
// as MGS1081.
func (c SlotClaim) Validate() error {
	if c.Floor < 1 || c.Ceiling < 1 {
		return DiagnosticErrorf(SlotClaimInvalid, "slot claim %s: a floor and a ceiling are each at least 1", c)
	}
	if c.Floor > c.Ceiling {
		return DiagnosticErrorf(SlotClaimInvalid, "slot claim %s: the floor is above the ceiling", c)
	}
	return nil
}

// String renders c as floor..ceiling.
func (c SlotClaim) String() string {
	return fmt.Sprintf("%d..%d", c.Floor, c.Ceiling)
}
