package types

import (
	"testing"

	"github.com/egladman/magus/libs/codec/json"
	"github.com/stretchr/testify/suite"
)

type slotClaimSuite struct {
	suite.Suite
}

func TestSlotClaimSuite(t *testing.T) {
	suite.Run(t, new(slotClaimSuite))
}

func (s *slotClaimSuite) requireInvalid(c SlotClaim, reason string) {
	err := c.Validate()
	s.Require().ErrorIs(err, SlotClaimInvalid, reason)
	var de *DiagnosticError
	s.Require().ErrorAs(err, &de)
	s.Equal(SlotClaimInvalid, de.Code)
}

func (s *slotClaimSuite) TestAcceptsAFloorAtOrBelowItsCeiling() {
	s.NoError(SlotClaim{Floor: 1, Ceiling: 1}.Validate())
	s.NoError(SlotClaim{Floor: 2, Ceiling: 8}.Validate())
}

func (s *slotClaimSuite) TestRefusesAZeroFloor() {
	s.requireInvalid(SlotClaim{Floor: 0, Ceiling: 4}, "a floor of zero")
}

func (s *slotClaimSuite) TestRefusesANegativeCeiling() {
	s.requireInvalid(SlotClaim{Floor: 1, Ceiling: -1}, "a ceiling below zero")
}

func (s *slotClaimSuite) TestRefusesAFloorAboveItsCeiling() {
	s.requireInvalid(SlotClaim{Floor: 4, Ceiling: 2}, "a floor above the ceiling")
}

func (s *slotClaimSuite) TestRendersAsARange() {
	s.Equal("2..8", SlotClaim{Floor: 2, Ceiling: 8}.String())
}

type slotMeasuresSuite struct {
	suite.Suite
}

func TestSlotMeasuresSuite(t *testing.T) {
	suite.Run(t, new(slotMeasuresSuite))
}

func (s *slotMeasuresSuite) TestRoundTripsThroughJSON() {
	in := SlotMeasures{
		Cores: 10, BudgetSlots: 8, DeclaredSlots: 2, Target: "test", Op: "go-test",
		Ops:     []string{"go-test", "go-vet"},
		History: SlotHistory{Runs: 3, P75CPUPerWall: 3.5, Saturated: true, LastGrant: 4},
	}
	b, err := json.Marshal(in)
	s.Require().NoError(err)
	var out SlotMeasures
	s.Require().NoError(json.Unmarshal(b, &out))
	s.Equal(in, out)
}

func (s *slotMeasuresSuite) TestAStepWithNoHistoryWritesNone() {
	b, err := json.Marshal(SlotMeasures{Cores: 4, BudgetSlots: 4, Target: "build"})
	s.Require().NoError(err)
	s.JSONEq(`{"cores":4,"budget_slots":4,"target":"build","history":{}}`, string(b))
}
