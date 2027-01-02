package draw

// Detail is a Record, its History, or in Says what to do to see one.
type Detail struct {
	Bar     Bar `draw:"needed"`
	Says    string
	Record  *Record
	History *History
}

// Mode is one way to show changes. On is the one in use.
type Mode struct {
	ID    string `draw:"needed"`
	Label string `draw:"needed"`
	On    bool
}

// Bar is over the detail. Doing names what a person is in the middle of. Ways
// lead around, and Acts are what the record itself offers.
type Bar struct {
	Doing string
	Modes []Mode
	Ways  []Action
	Acts  []Action
}

// Thumb is a small picture that shows itself large when pressed.
type Thumb struct {
	ID      string  `draw:"needed"`
	Spoken  string  `draw:"needed"`
	Picture Picture `draw:"needed"`
}

// Pictures is one large and the rest small, or a Fan of one for each record
// selected.
type Pictures struct {
	Fan   []Picture
	Large *Picture
	Rest  []Thumb
	Adds  *Action
}

// Group is blocks under a heading.
type Group struct {
	Heading string
	Blocks  []Block
	Note    string
}

// Record is one thing, or several selected at once.
type Record struct {
	Pictures *Pictures
	Face     *Picture
	Name     string `draw:"needed"`
	Code     *Action
	Date     string
	About    string
	Warnings []string
	Acts     []Action
	Progress *Progress
	Groups   []Group
	Note     string
}

// Piece is a run of words. Marked says the other side does not have them.
type Piece struct {
	Said   string `draw:"needed"`
	Marked bool
}

// Change is a value before and after. A long one needs lines of its own, and
// has no pieces on a side with no value. A short one has a single piece on
// each side. By says how far a number went.
type Change struct {
	Label string  `draw:"needed"`
	Was   []Piece `draw:"needed"`
	Now   []Piece `draw:"needed"`
	Long  bool
	By    string
	Undo  *Action
}

// Side is which half of a change has a line.
type Side string

// The sides a line can be on.
const (
	Both Side = ""
	Was  Side = "was"
	Now  Side = "now"
)

// Stored is one line of a record as it is stored, and which side has it.
type Stored struct {
	Said string `draw:"needed"`
	Side Side
}

// Entry is one thing that happened: in Said, in Changes, or in Stored.
type Entry struct {
	When    string `draw:"needed"`
	Who     string `draw:"needed"`
	Said    string
	Changes []Change
	Stored  []Stored
	Back    *Action
}

// History is newest first.
type History struct {
	Name    string  `draw:"needed"`
	Entries []Entry `draw:"needed"`
}
