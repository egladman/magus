package draw

// Screen is what is on screen at one moment. It shows a List with its Detail,
// a Home, a Guide or a Stage. Enter and Leave are the ids the Enter and Escape
// keys mean. Open says the detail is what a narrow window shows. Tally counts
// what has not been sent yet. Broken replaces everything.
type Screen struct {
	Broken string
	// Opening is true until the program has a first view. Nothing else is set
	// then but Title, the app's own name.
	Opening bool
	// Focus is set when the keyboard focus has to move, to the first of these
	// ids that can take it. Only pine sets it.
	Focus []string
	// FocusElse is where the focus goes when none of Focus can take it and the
	// control that had it is gone. Its last is always "title", the Title.
	FocusElse []string
	// Microphone is what the sign over everything says, and is empty while it
	// is off. Only pine sets it.
	Microphone string
	// Hears is why, in the app's own words, such as "to hear you move". It is
	// shown with Microphone, and is set only beside it.
	Hears   string
	Title   string
	Tally   string
	Places  *Places
	Actions []Action
	Period  *Period
	List    *List
	Detail  *Detail
	Home    *Home
	Guide   *Guide
	Stage   *Stage
	Status  Status
	Sheet   *Sheet
	Review  *Review
	Enter   string
	Leave   string
	Open    bool
	// Can is the ID of each Command that can be used now.
	Can []string
}

// Symbol is a meaning. Each renderer has its own picture for it.
type Symbol string

// The meanings a Symbol can have.
const (
	None    Symbol = ""
	Back    Symbol = "back"
	Add     Symbol = "add"
	AtHome  Symbol = "home"
	Tray    Symbol = "tray"
	Tag     Symbol = "tag"
	Box     Symbol = "box"
	Done    Symbol = "done"
	Grid    Symbol = "grid"
	People  Symbol = "people"
	Cart    Symbol = "cart"
	Crate   Symbol = "crate"
	Coin    Symbol = "coin"
	Share   Symbol = "share"
	Plug    Symbol = "plug"
	Barcode Symbol = "barcode"
	Phone   Symbol = "phone"
	Help    Symbol = "help"
)

// Action is one thing to press. Label holds its ellipsis already. Spoken is
// what a screen reader says in place of Label, and Hint is what a mouse
// resting there is told.
type Action struct {
	ID          string `draw:"needed"`
	Label       string `draw:"needed"`
	Spoken      string
	Hint        string
	Symbol      Symbol
	Filled      bool
	Destructive bool
	Disabled    bool
}

// Picture is an address to fetch. One with no Source is still to be taken.
// Face says pine drew it for a person.
type Picture struct {
	Source string
	Alt    string
	Face   bool
}

// Place is somewhere to go. Here is the one a person is in.
type Place struct {
	ID     string `draw:"needed"`
	Label  string `draw:"needed"`
	Symbol Symbol `draw:"needed"`
	Group  string
	Count  *int
	Here   bool
}

// Places is all of them. Open says they cover the screen, which is then out of
// reach. Menu opens them, Close puts them away, and More does either.
type Places struct {
	All   []Place
	Open  bool
	Menu  Action `draw:"needed"`
	Close Action `draw:"needed"`
	More  Action `draw:"needed"`
}

// Period is the stretch of time on screen, and the ones either side.
type Period struct {
	Name    string `draw:"needed"`
	Earlier Action `draw:"needed"`
	Later   Action `draw:"needed"`
}

// Row is one thing in a List or on a Home. A part the list has no heading for
// is empty. Spoken is the whole row as one line. A row with no Picture leaves
// the room for one.
type Row struct {
	ID      string `draw:"needed"`
	Name    string `draw:"needed"`
	Picture *Picture
	More    string
	Code    string
	Who     string
	Where   string
	Next    string
	Due     bool
	Value   string
	Floor   string
	Date    string
	Spoken  string
	On      bool
}

// Headings are over a List's columns. A column with no heading is not shown.
type Headings struct {
	Name  string
	Code  string
	Who   string
	Where string
	Next  string
	Value string
	Floor string
	Date  string
}

// Part is rows under a heading, or why there are none.
type Part struct {
	Heading string `draw:"needed"`
	Rows    []Row
	Why     string
}

// Empty is why a List has nothing in it, and what to do about it.
type Empty struct {
	Why string `draw:"needed"`
	Act *Action
}

// List is rows in parts, or Empty. Cursor is the id of the row the arrow keys
// leave. Down, Up and All are ids too: the next row, the one before and every
// row. All is "" where only one can be. A toolkit that selects rows itself
// sends Chosen with Rows. Pictured is false when none has a picture.
type List struct {
	Name      string `draw:"needed"`
	Headings  Headings
	Parts     []Part
	Cursor    string
	Selecting bool
	Pictured  bool
	Down      string
	Up        string
	All       string
	Chosen    string
	Empty     *Empty
}

// Paused is a guide a person left, and the way back into it.
type Paused struct {
	Says string `draw:"needed"`
	Act  Action `draw:"needed"`
}

// Home is where a person starts: what waits on them, and the way on.
type Home struct {
	Says     string `draw:"needed"`
	Jobs     []Job
	More     *Action
	Blocks   []Block
	Problem  string
	Next     *Action
	Paused   *Paused
	Parts    []Part
	Pictured bool
}

// Job is one thing that waits on a person, drawn as a card. Opens is the ID to
// send when Name is pressed, or "". Problem is why the last try failed.
type Job struct {
	Name    string `draw:"needed"`
	Opens   string
	Picture *Picture
	Why     string `draw:"needed"`
	Problem string
	Act     Action `draw:"needed"`
	Other   *Action
}

// Progress is a run of steps, of which Steps[At] is the current one. Needed
// says that step waits on a person.
type Progress struct {
	Steps  []string `draw:"needed"`
	At     int      `draw:"needed"`
	Needed bool
}

// Guide is one step at a time. Count says which, for a screen reader.
type Guide struct {
	Title    string   `draw:"needed"`
	Progress Progress `draw:"needed"`
	Count    string   `draw:"needed"`
	Asks     string   `draw:"needed"`
	Says     string
	Blocks   []Block
	Problem  string
	Act      *Action
	Leave    Action `draw:"needed"`
	Back     *Action
	Next     Action `draw:"needed"`
}

// Status is the line at the foot. News says it holds something a person has
// not seen, so it is shown where there is little room. Opens opens the Sheet
// that waits, which Says names.
type Status struct {
	Says    string
	Opens   *Action
	Waiting string
	Review  *Action
	Undo    *Action
	News    bool
}

// LineList is lines to pick one from. At is the id of the marked one. Cursor is
// the id of the line the arrow keys leave, and Down and Up are what those mean.
type LineList struct {
	Lines  []Line
	At     string
	Cursor string
	Down   string
	Up     string
}

// Sheet is over the rest of the screen, which is then out of reach. Answer is
// its filled one. Answers stand beside it, or are equal where it is nil. Word
// is one to type or say, and is read aloud whole where Code is spelled. Holds
// says what a destroying answer waits for.
type Sheet struct {
	Title    string `draw:"needed"`
	About    string
	Code     string
	Word     string
	Text     string
	Lines    *LineList
	Blocks   []Block
	Holds    string
	Progress *Progress
	Problem  string
	// Urgent is an alert, which a screen reader says at once.
	Urgent bool
	// Coming is shown, takes no press or key, and leaves the focus and the
	// page under it alone.
	Coming  bool
	Cancel  *Action
	Back    *Action
	Answers []Action
	Answer  *Action
}

// Waiting is one change not applied yet. Problem is why it could not be, and
// Asks what a person has to settle first, with its Answers.
type Waiting struct {
	Change  *Change
	Problem string
	Asks    string
	Answers []Action
}

// Reviewed is the changes waiting on one record. Goes says what else they
// reach.
type Reviewed struct {
	Picture *Picture
	Name    string `draw:"needed"`
	Goes    string `draw:"needed"`
	Stored  []Stored
	Changes []Waiting
}

// Review is over the screen as a Sheet is.
type Review struct {
	Title   string     `draw:"needed"`
	Modes   []Mode     `draw:"needed"`
	Records []Reviewed `draw:"needed"`
	Discard Action     `draw:"needed"`
	Cancel  Action     `draw:"needed"`
	Apply   Action     `draw:"needed"`
}
