package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"

	"github.com/egladman/magus/libs/clikit/command"
	"github.com/egladman/magus/libs/proofread"
)

func glossaryCommand() command.Command {
	var stdin bool

	return command.Command{
		Name:  "glossary",
		Short: "report project terms and exact matches in a separate text's findings",
		Usage: "proofread glossary --stdin",
		Flags: []command.Flag{
			{Name: "stdin", Kind: command.Bool, Default: false, Doc: "read one JSON object with documents, optional symbols, kind and text", Target: &stdin},
		},
		Run: func(_ context.Context, inv command.Invocation) error {
			if !stdin || len(inv.Args) != 0 {
				return reported(failure(inv.Stderr, errors.New("use proofread glossary --stdin")))
			}

			return reported(runGlossary(inv.Stdin, inv.Stdout, inv.Stderr))
		},
	}
}

type termReport struct {
	SymbolsAvailable bool                      `json:"symbols_available"`
	Candidates       []proofread.TermCandidate `json:"candidates"`
	Findings         []finding                 `json:"findings"`
	Matches          []proofread.TermMatch     `json:"matches"`
}

func runGlossary(stdin io.Reader, stdout, stderr io.Writer) int {
	var in struct {
		proofread.GlossarySources
		Kind     string  `json:"kind"`
		Language string  `json:"language"`
		Text     *string `json:"text"`
	}

	dec := json.NewDecoder(stdin)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return failure(stderr, err)
	}

	if dec.Decode(new(any)) != io.EOF {
		return failure(stderr, errors.New("expected one JSON object"))
	}

	kind, ok := proofread.ParseKind(in.Kind)
	if !ok || in.Text == nil || len(in.Documents) == 0 {
		return failure(stderr, errors.New("supply documents, a built-in kind and a separate text"))
	}

	opts, err := inputOptions(kind, &kindOptions{stdin: true, language: in.Language})
	if err != nil {
		return failure(stderr, err)
	}

	terms := proofread.BuildGlossary(in.GlossarySources)
	found := proofread.JudgeText(*in.Text, kind, opts...)
	report := termReport{
		SymbolsAvailable: in.Symbols != nil,
		Candidates:       terms.Candidates(),
		Findings:         make([]finding, len(found)),
		Matches:          terms.Review(found),
	}
	for i, f := range found {
		report.Findings[i] = toFinding("stdin", "stdin", kind, f)
	}

	if err := writeJSON(stdout, report); err != nil {
		return failure(stderr, err)
	}

	return exitOK
}
