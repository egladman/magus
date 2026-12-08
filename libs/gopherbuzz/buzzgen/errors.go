package buzzgen

import "go/ast"

func errorsFamily() family {
	return family{
		name:    "errors",
		gaps:    []Gap{gapAddress},
		calls:   errorCalls(),
		members: CallTable{
			// One value in support, so errors.Is finds it by identity.
			"database/sql.ErrNoRows": {Expr: supportName + `\errNoRows`, Support: "errors"},
		},
		support: errorsSupport,
	}
}

func errorCalls() map[string]stdRule {
	boolean := resultRule{Type: "bool"}
	return map[string]stdRule{
		"errors.New": func(f *fn, x *ast.CallExpr) (callText, error) {
			msg, err := f.expr(x.Args[0])
			f.u.helper("errors")
			return callText{code: supportName + `\newError(` + msg + ")", rule: resultRule{Type: "any?"}}, err
		},
		"errors.Is": func(f *fn, x *ast.CallExpr) (callText, error) {
			args, err := f.exprs(x.Args)
			if err != nil {
				return callText{}, err
			}
			f.u.helper("errors")
			return callText{code: supportName + `\matches(` + args[0] + ", target: " + args[1] + ")", rule: boolean}, nil
		},
		"errors.As": func(f *fn, x *ast.CallExpr) (callText, error) {
			return callText{}, refuseAt(x.Pos(), gapAddress, "errors.As writes its match through a pointer: Buzz has no pointer")
		},
	}
}

const errorsSupport = `
// Error is a Go error value: its text and the errors it wraps.
export object Error {
    message: str = "",
    wrapped: [any?] = [],
}

export fun newError(message: str) > Error {
    return Error{ message = message };
}

export fun wrap(message: str, wrapped: [any?]) > Error {
    return Error{ message = message, wrapped = wrapped };
}

export final errNoRows = newError("sql: no rows in result set");

// text is err.Error(). A thrown str is its own text.
export fun text(err: any?) > str {
    if (err as? Error -> known) {
        return known.message;
    }
    if (err as? str -> plain) {
        return plain;
    }
    if (err == null) {
        return "<nil>";
    }
    return "{err}";
}

// matches is errors.Is: err is target, or wraps it.
export fun matches(err: any?, target: any?) > bool {
    if (err == target) {
        return true;
    }
    if (err as? Error -> known) {
        foreach (inner in known.wrapped) {
            if (matches(inner, target: target)) {
                return true;
            }
        }
    }
    return false;
}
`
