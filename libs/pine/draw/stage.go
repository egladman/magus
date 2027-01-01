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

// Stage is one big thing a person glances at, with Controls that stay in
// reach. Before leads up to Says and After follows it. Only Heard and the
// Ask's Says are read aloud when they change.
type Stage struct {
	Name   string
	About  string
	Before []Line
	Says   Line `draw:"needed"`
	After  []Line
	// Passed is how much of Length has gone by. A Length of 0 draws nothing.
	Passed   int
	Length   int
	Note     string
	Heard    string
	Controls []Action
	Ask      *Ask
}
