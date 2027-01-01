package draw

// Block is exactly one of these.
type Block struct {
	Fact    *Fact
	Field   *Field
	Choice  *Choice
	Pairing *Pairing
	Shots   *Shots
	Live    *Live
}

// Pair is one label and its value.
type Pair struct {
	Label string `draw:"needed"`
	Value string `draw:"needed"`
}

// Link opens another record. Card is what a mouse resting there sees.
type Link struct {
	ID   string `draw:"needed"`
	Card []Pair
}

// Text is words that may lead somewhere: to a record, or to a web page at
// Address.
type Text struct {
	Said    string `draw:"needed"`
	Link    *Link
	Address string
}

// Fact is a value to read. None says there is no value, and Due that a person
// has to give one. Note is a quiet addition. Change takes the value's place.
type Fact struct {
	Label  Text `draw:"needed"`
	Value  Text `draw:"needed"`
	None   bool
	Due    bool
	Note   string
	Change *Change
	Act    *Action
}

// Kind is what a Field takes.
type Kind string

// The kinds of Field.
const (
	Words  Kind = "words"
	Number Kind = "number"
	Lines  Kind = "lines"
	OneOf  Kind = "choice"
	Secret Kind = "secret"
	Code   Kind = "code"
	File   Kind = "file"
)

// Option is one answer to pick. Value is what an Event carries for it.
type Option struct {
	ID    string
	Value string `draw:"needed"`
	Label string `draw:"needed"`
	Note  string
	On    bool
}

// Offer is a value a person can take for a Field, and where it comes from.
type Offer struct {
	Says string `draw:"needed"`
	Act  Action `draw:"needed"`
}

// Field is a value to give. Empty stands in for no value, and Wants says a
// person has to fill it. Accept is the kinds of file to offer. Enters and Exits
// are the ids to send as a person comes into it and leaves, or "". Guards says
// a sheet's answer waits for what is typed here.
type Field struct {
	// Set goes up when pine puts a Value here that a person did not type. What
	// is in the box is replaced only then.
	Set     int
	ID      string `draw:"needed"`
	Label   string `draw:"needed"`
	Kind    Kind   `draw:"needed"`
	Value   string
	Empty   string
	Wants   bool
	Guards  bool
	Options []Option
	Accept  string
	Offer   *Offer
	Enters  string
	Exits   string
}

// Choice is options all in view. Several says any number can be on. Name tells
// one choice from another on the same screen.
type Choice struct {
	Name    string `draw:"needed"`
	Label   string `draw:"needed"`
	Several bool
	Options []Option `draw:"needed"`
}

// Pairing brings another device in: Scan is for its camera, and Address and
// Code are typed by hand. Once Joined says so, the rest is empty.
type Pairing struct {
	Scan    Picture
	Says    string
	Visit   string
	Address string
	Enter   string
	Code    string
	Failing string
	Checks  []string
	Joined  string
}

// Shot is one picture a person takes. ID is on its name. Take and Choose are
// there while it is wanted. Total is what sending counts up to, and 0 when it
// is not being sent.
type Shot struct {
	ID      string `draw:"needed"`
	Name    string `draw:"needed"`
	Says    string
	State   string
	Failed  bool
	Picture Picture
	Loaded  int
	Total   int
	Take    *Action
	Choose  *Action
	Resend  *Action
	Remove  *Action
}

// Shots also offers pictures that belong to no one Shot yet. Its Choose takes
// several at once.
type Shots struct {
	All    []Shot
	Take   *Action
	Choose *Action
}

// Live is what the camera sees, or in Refused why there is none. Seen is the
// newest thing it read.
type Live struct {
	Wide    bool
	Seen    string
	Refused string
}
