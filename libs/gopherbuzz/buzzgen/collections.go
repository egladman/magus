package buzzgen

import "go/ast"

func collectionsFamily() family {
	return family{
		name:  "collections",
		gaps:  []Gap{stdGap("slices"), stdGap("cmp")},
		calls: collectionCalls(),
		rewrites: CallTable{
			"slices.Contains": {Expr: "($1.indexOf($2) != null)"},
			"slices.Index":    {Expr: "($1.indexOf($2) ?? -1)"},
		},
		support: collectionsSupport,
	}
}

func collectionCalls() map[string]stdRule {
	return map[string]stdRule{
		"cmp.Compare": compare,
		"slices.Clone": func(f *fn, x *ast.CallExpr) (callText, error) {
			v, err := f.expr(x.Args[0])
			bt, terr := f.buzzType(f.exprType(x))
			if terr != nil {
				return callText{}, terr
			}
			return callText{code: paren(v) + ".cloneMutable()", rule: resultRule{Type: bt.Name}}, err
		},
		"slices.Sort": func(f *fn, x *ast.CallExpr) (callText, error) {
			v, err := f.expr(x.Args[0])
			if err != nil {
				return callText{}, err
			}
			elem, err := f.elemType(x.Args[0])
			if err != nil {
				return callText{}, err
			}
			return callText{code: "_ = " + paren(v) + ".sort(fun (a: " + elem + ", b: " + elem + ") > bool => a < b)", rule: resultRule{Type: "void"}}, nil
		},
		"slices.SortFunc":     helper("sortFunc", "compare", resultRule{Type: "void"}),
		"slices.ContainsFunc": helper("containsFunc", "predicate", resultRule{Type: "bool"}),
		"slices.IndexFunc":    helper("indexFunc", "predicate", resultRule{Type: "int"}),
	}
}

func compare(f *fn, x *ast.CallExpr) (callText, error) {
	if !pure(x.Args[0]) || !pure(x.Args[1]) {
		return callText{}, refuseAt(x.Pos(), stdGap("cmp"), "comparing operands that are not plain names or literals: each is read twice")
	}
	args, err := f.exprs(x.Args)
	if err != nil {
		return callText{}, err
	}
	a, b := args[0], args[1]
	return callText{code: "(if (" + a + " < " + b + ") -1 else if (" + a + " > " + b + ") 1 else 0)", rule: resultRule{Type: "int"}}, nil
}

// helper lowers a slices call to a generic function the support module
// declares, instantiated at the slice's element type.
func helper(name, label string, rule resultRule) stdRule {
	return func(f *fn, x *ast.CallExpr) (callText, error) {
		elem, err := f.elemType(x.Args[0])
		if err != nil {
			return callText{}, err
		}
		args, err := f.exprs(x.Args)
		if err != nil {
			return callText{}, err
		}
		f.u.helper("collections")
		return callText{code: supportName + `\` + name + "::<" + elem + ">(" + args[0] + ", " + label + ": " + args[1] + ")", rule: rule}, nil
	}
}

const collectionsSupport = `
export fun containsFunc::<T>(items: [T], predicate: fun (p0: T) > bool) > bool {
    foreach (item in items) {
        if (predicate(item)) {
            return true;
        }
    }
    return false;
}

export fun indexFunc::<T>(items: [T], predicate: fun (p0: T) > bool) > int {
    foreach (i, item in items) {
        if (predicate(item)) {
            return i;
        }
    }
    return -1;
}

export fun sortFunc::<T>(items: mut [T], compare: fun (p0: T, p1: T) > int) > void {
    _ = items.sort(fun (a: T, b: T) > bool => compare(a, p1: b) < 0);
}
`
