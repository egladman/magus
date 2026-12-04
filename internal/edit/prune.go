package edit

// prunes are the directories the plan empties, innermost first,
// which [Plan.Apply] removes once every file is published.
//
// TODO: not built. A directory every file of which the plan removes
// or moves away is pruned, and so is each parent it empties in turn.
func (p *Plan) prunes() []string { return nil }
