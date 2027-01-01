package draw

// Line is one line of words on a Stage. A person can press one that has an ID,
// and a screen reader then says Spoken in place of Text.
type Line struct {
	ID     string
	Text   string `draw:"needed"`
	Spoken string
}

// Ask is a question that is answered while a person types. Says is about what
// they typed so far, and Answers is what it could mean.
type Ask struct {
	Field   Field `draw:"needed"`
	Says    string
	Answers []Action
}

// Card is one scanned thing, open. ID is on its name, and Problem is beside its
// fields.
type Card struct {
	ID      string `draw:"needed"`
	Name    string `draw:"needed"`
	About   string
	Blocks  []Block
	Problem string
	Next    *Action
}

// Stack is scanned things. Open is drawn first and the Closed ones under it, in
// this order. Empty says why there are none.
type Stack struct {
	Open   *Card
	Closed []Line
	Empty  string
}

// Stage is one big thing a person glances at, with Controls that stay in
// reach. Before leads up to Says and After follows it. With a Live or a Stack
// it has none of those words, and a strip holds Problem or Said. Heard, Said,
// Problem and the Ask's Says are read aloud when they change.
type Stage struct {
	Live    *Live
	Stack   *Stack
	Problem string
	Said    string
	Name    string
	About   string
	Before  []Line
	Says    Line `draw:"needed"`
	After   []Line
	// Passed is how much of Length has gone by. A Length of 0 draws nothing.
	Passed   int
	Length   int
	Note     string
	Heard    string
	Controls []Action
	Ask      *Ask
}
