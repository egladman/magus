package types

// CommandTree is one CLI command and its subcommands, which the magus commands a
// docs page cites are judged against. A Usage that enumerates subcommands as
// <a|b> makes a word outside them unknown.
type CommandTree struct {
	Name     string
	Usage    string
	Flags    []CommandFlag
	Children []CommandTree
}

// CommandFlag is one flag of a CommandTree. A flag that takes a value consumes
// the word after it.
type CommandFlag struct {
	Name       string
	TakesValue bool
}
