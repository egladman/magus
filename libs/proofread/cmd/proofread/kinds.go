package main

import (
	"errors"
	"fmt"

	"github.com/egladman/magus/libs/proofread"
)

// withUserKinds adds the user's kinds to t; from is t's file.
func withUserKinds(t table, from string) (table, error) {
	kinds, err := proofread.WithUserKinds(t.kinds, from)
	if err != nil {
		return table{}, err
	}

	t.kinds = kinds

	return t, nil
}

// inputOptions reads --language, which code-comment alone takes, and
// --budgets, which code-comment and skill-template take.
func inputOptions(kind proofread.Kind, o *kindOptions) ([]proofread.Option, error) {
	switch {
	case kind == proofread.KindCodeComment:
		return codeCommentOptions(o)
	case o.language != "":
		return nil, fmt.Errorf("--language judges code-comment, not %s", kind)
	case o.budgets == "":
		return nil, nil
	case kind != proofread.KindSkillTemplate:
		return nil, fmt.Errorf("--budgets judges code-comment and skill-template, not %s", kind)
	}

	b, err := proofread.ParseSkillBudgets([]byte(o.budgets))
	if err != nil {
		return nil, fmt.Errorf("--budgets: %w", err)
	}

	return []proofread.Option{proofread.WithSkillBudgets(b)}, nil
}

// codeCommentOptions reads code-comment's flags. Source on stdin names its
// language; a file's comes from its extension.
func codeCommentOptions(o *kindOptions) ([]proofread.Option, error) {
	var opts []proofread.Option

	if o.budgets != "" {
		b, err := proofread.ParseCommentBudgets([]byte(o.budgets))
		if err != nil {
			return nil, fmt.Errorf("--budgets: %w", err)
		}

		opts = append(opts, proofread.WithCommentBudgets(b))
	}

	switch {
	case o.stdin && o.language == "":
		return nil, errors.New("code-comment --stdin needs --language go, ts or buzz")
	case !o.stdin && o.language != "":
		return nil, errors.New("--language names the language of stdin, and a file's comes from its extension")
	case o.stdin:
		lang, ok := proofread.ParseLanguage(o.language)
		if !ok {
			return nil, fmt.Errorf("unknown --language %q: want go, ts or buzz", o.language)
		}

		opts = append(opts, proofread.WithLanguage(lang))
	}

	return opts, nil
}
