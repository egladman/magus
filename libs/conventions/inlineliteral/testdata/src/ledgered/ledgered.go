package ledgered // want `for gone in ledgered/ledgered.go names nothing this rule reports`

type point struct{ x int }

func kept() point { return point{} }

func use() point { return kept() }

func limit() int { return 3 }

func size() int { return limit() * 2 } // want `limit returns one literal and has one use site: inline it`
