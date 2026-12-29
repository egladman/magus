package proofread

import "testing"

func TestProcedureAmbiguities(t *testing.T) {
	runDecisionCases(t, RuleProcedure, []textCase{
		{"temperature", KindGuide, "1. Preheat the oven to 180.", []string{"1:180:advise"}},
		{"quantity", KindGuide, "Add 3 of flour.", []string{"1:3:advise"}},
		{"time", KindGuide, "Wait for 15.", []string{"1:15:advise"}},
		{"vague amount", KindGuide, "Add a little oil.", []string{"1:a little:advise"}},
		{"stop", KindGuide, "Stir until ready.", []string{"1:until ready:advise"}},
		{"object", KindGuide, "Restart it.", []string{"1:it:advise"}},
		{"rollout", KindGuide, "Monitor the rollout for a while.", []string{"1:for a while:advise"}},
		{"adjust", KindAgentBrief, "Increase traffic slightly.", []string{"1:slightly:advise"}},
		{"temperature unit", KindGuide, "Bake at 180°C for 25 minutes.", nil},
		{"amount", KindGuide, "Add 2 cups of flour.", nil},
		{"visible stop", KindGuide, "Stir until the sauce coats the spoon.", nil},
		{"target", KindGuide, "Increase traffic by 5% every 10 minutes.", nil},
		{"rollback", KindGuide, "Roll back if errors exceed 2% for 5 minutes.", nil},
		{"antecedent", KindGuide, "Drain the worker. Restart it.", nil},
		{"terse", KindAgentBrief, "Run tests. Retry once. Stop.", nil},
		{"destination", KindGuide, "Pour some water into the bowl.", []string{"1:some:advise"}},
		{"fraction", KindGuide, "Route a small amount of traffic to the canary.", []string{"1:a small amount:advise"}},
		{"two targets", KindGuide, "Start the client and the server. Stop it.", []string{"1:it:advise"}},
		{"two targets named", KindGuide, "Start the client and the server. Stop the client.", nil},
		{"two targets plural", KindGuide, "Start the client and the server. Stop them.", nil},
		{"sensory", KindGuide, "Season to taste.", nil},
		{"measured pour", KindGuide, "Pour 150 ml of water into the bowl.", nil},
		{"technical noun", KindGuide, "Add a bit flag.", nil},
		{"amount with of", KindGuide, "Add a bit of oil.", []string{"1:a bit:advise"}},
		{"relative amount", KindGuide, "Increase the timeout a bit.", []string{"1:a bit:advise"}},
		{"ordinary prose", KindGuide, "They wait for a while.", nil},
		{"literal", KindGuide, "`Wait for 15.`", nil},
		{"quote", KindGuide, "> Wait for 15.", nil},
	})
}
