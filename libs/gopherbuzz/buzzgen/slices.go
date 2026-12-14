package buzzgen

import (
	"go/ast"
	"go/token"
	"go/types"
)

func slicesFamily() family {
	return family{
		name: "slices",
		gaps: []Gap{gapExpression, gapValueCopy},
		calls: map[string]stdRule{
			"slices.Min":        slicesMin,
			"slices.Max":        slicesMax,
			"slices.DeleteFunc": slicesDeleteFunc,
			"slices.Sorted":     slicesSorted,
			"slices.Values": func(f *fn, x *ast.CallExpr) (callText, error) {
				return callText{}, refuseAt(x.Pos(), gapStatement, "slices.Values returns an iterator: Buzz has no iterator protocol here")
			},
		},
		support: slicesSupport,
	}
}

func slicesMin(f *fn, x *ast.CallExpr) (callText, error) {
	elem, err := f.elemType(x.Args[0])
	if err != nil {
		return callText{}, err
	}
	if elem == "double" {
		return callText{}, refuseAt(x.Pos(), gapExpression, "slices.Min requires signed zero and NaN semantics")
	}
	args, err := f.exprs(x.Args)
	if err != nil {
		return callText{}, err
	}
	f.u.helper("slices")
	return callText{
		code: f.u.shim + `\min::<` + elem + ">(" + args[0] + ", less: fun (a: " + elem + ", b: " + elem + ") > bool => a < b)",
		rule: resultRule{Type: elem},
	}, nil
}

func slicesMax(f *fn, x *ast.CallExpr) (callText, error) {
	elem, err := f.elemType(x.Args[0])
	if err != nil {
		return callText{}, err
	}
	if elem == "double" {
		return callText{}, refuseAt(x.Pos(), gapExpression, "slices.Max requires signed zero and NaN semantics")
	}
	args, err := f.exprs(x.Args)
	if err != nil {
		return callText{}, err
	}
	f.u.helper("slices")
	return callText{
		code: f.u.shim + `\min::<` + elem + ">(" + args[0] + ", less: fun (a: " + elem + ", b: " + elem + ") > bool => a > b)",
		rule: resultRule{Type: elem},
	}, nil
}

func slicesDeleteFunc(f *fn, x *ast.CallExpr) (callText, error) {
	_, fresh := ast.Unparen(x.Args[0]).(*ast.CompositeLit)
	if call, ok := ast.Unparen(x.Args[0]).(*ast.CallExpr); ok {
		if selector, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok {
			obj := f.info.Uses[selector.Sel]
			fresh = obj != nil && obj.Pkg() != nil && obj.Pkg().Path() == "strings" && obj.Name() == "Fields"
		}
	}
	if !fresh {
		return callText{}, refuseAt(x.Pos(), gapValueCopy, "slices.DeleteFunc requires a fresh slice literal or strings.Fields result: aliases can observe compaction and cleared tail elements")
	}
	elem, err := f.elemType(x.Args[0])
	if err != nil {
		return callText{}, err
	}
	args, err := f.exprs(x.Args)
	if err != nil {
		return callText{}, err
	}
	f.u.helper("slices")
	return callText{
		code: f.u.shim + `\deleteFunc::<` + elem + ">(" + args[0] + ", remove: " + args[1] + ")",
		rule: resultRule{Type: "mut [" + elem + "]"},
	}, nil
}

func slicesSorted(f *fn, x *ast.CallExpr) (callText, error) {
	sequence, ok := ast.Unparen(x.Args[0]).(*ast.CallExpr)
	if !ok {
		return callText{}, refuseAt(x.Pos(), gapStatement, "slices.Sorted over an iterator: Buzz has no iterator protocol here")
	}
	fun, ok := ast.Unparen(sequence.Fun).(*ast.SelectorExpr)
	if !ok {
		return callText{}, refuseAt(x.Pos(), gapStatement, "slices.Sorted over an iterator: Buzz has no iterator protocol here")
	}
	obj := f.info.Uses[fun.Sel]
	if obj == nil || obj.Pkg() == nil || obj.Pkg().Path() != "slices" || obj.Name() != "Values" {
		return callText{}, refuseAt(x.Pos(), gapStatement, "slices.Sorted over an iterator: Buzz has no iterator protocol here")
	}
	elem, err := f.elemType(sequence.Args[0])
	if err != nil {
		return callText{}, err
	}
	if elem == "double" {
		return callText{}, refuseAt(x.Pos(), gapExpression, "slices.Sorted requires NaN ordering")
	}
	args, err := f.exprs(sequence.Args)
	if err != nil {
		return callText{}, err
	}
	bt, err := f.buzzType(f.exprType(x))
	if err != nil {
		return callText{}, err
	}
	f.u.helper("slices")
	return callText{
		code: f.u.shim + `\sorted::<` + elem + ">(" + args[0] + ", less: fun (a: " + elem + ", b: " + elem + ") > bool => a < b)",
		rule: resultRule{Type: "mut " + bt.Name},
	}, nil
}

func (f *fn) sameLocal(expr ast.Expr, obj types.Object) bool {
	id, ok := expr.(*ast.Ident)
	return ok && obj != nil && f.info.Uses[id] == obj
}

func (f *fn) dropsLast(slice *ast.SliceExpr, obj types.Object) bool {
	if slice.Low != nil || slice.Slice3 || !f.sameLocal(slice.X, obj) {
		return false
	}
	if _, ok := obj.Type().Underlying().(*types.Slice); !ok {
		return false
	}
	diff, ok := slice.High.(*ast.BinaryExpr)
	if !ok || diff.Op != token.SUB {
		return false
	}
	one, ok := diff.Y.(*ast.BasicLit)
	if !ok || one.Kind != token.INT || one.Value != "1" {
		return false
	}
	length, ok := diff.X.(*ast.CallExpr)
	return ok && isBuiltin(f.info, length, "len") && f.sameLocal(length.Args[0], obj)
}

// appendValue is an append whose result is used as a value.
func (f *fn) appendValue(x *ast.CallExpr) (string, error) {
	return "", refuseAt(x.Pos(), gapExpression, "append whose result is not assigned back to its first argument: Go may copy, Buzz appends in place")
}

// appendCopies is y = append(x, v), where y is not x.
func (f *fn) appendCopies(call *ast.CallExpr) error {
	return refuseAt(call.Pos(), gapExpression, "append whose result is not assigned back to its first argument: Go may copy, Buzz appends in place")
}

func (f *fn) capValue(x *ast.CallExpr) (string, error) {
	return "", refuseAt(x.Pos(), gapExpression, "cap: Buzz lists have no capacity")
}

func (f *fn) copyValue(x *ast.CallExpr) (string, error) {
	return "", refuseAt(x.Pos(), gapExpression, "builtin copy")
}

func (f *fn) copyStmt(x *ast.CallExpr) (string, error) {
	return "", refuseAt(x.Pos(), gapExpression, "builtin copy as a statement")
}

func (f *fn) clearStmt(x *ast.CallExpr) (string, error) {
	return "", refuseAt(x.Pos(), gapExpression, "builtin clear as a statement")
}

func (f *fn) makeLen(x *ast.CallExpr) (string, error) {
	elem, err := f.buzzType(f.exprType(x).Underlying().(*types.Slice).Elem())
	if err != nil {
		return "", err
	}
	if elem.Zero == "" {
		return "", refuseAt(x.Pos(), gapExpression, "make: no zero value for %s", elem.Name)
	}
	size, err := f.expr(x.Args[1])
	if err != nil {
		return "", err
	}
	capacity := "null"
	if len(x.Args) == 3 {
		capacity, err = f.expr(x.Args[2])
		if err != nil {
			return "", err
		}
	}
	f.u.helper("slices")
	args := "::<" + elem.Name + ">(" + size + ", capacity: " + capacity + ", zero: "
	if elem.Mutable {
		return f.u.shim + `\makeFreshSlice` + args + "fun () > " + elem.Name + " => " + elem.Zero + ")", nil
	}
	return f.u.shim + `\makeSlice` + args + elem.Zero + ")", nil
}

// fullSlice is s[low:high:max].
func (f *fn) fullSlice(x *ast.SliceExpr) (string, error) {
	return "", refuseAt(x.Pos(), gapExpression, "three-index slice: Buzz lists have no capacity")
}

// sparseLiteral is a slice literal that sets an element by index.
func (f *fn) sparseLiteral(elt ast.Expr) (string, error) {
	return "", refuseAt(elt.Pos(), gapExpression, "indexed element in a slice literal")
}

func (f *fn) arrayEqual(x *ast.BinaryExpr) (string, error) {
	return "", refuseAt(x.Pos(), gapValueCopy, "comparing arrays: Go compares elements, Buzz compares lists by identity")
}

const slicesSupport = `
export fun popSlice::<T>(items: mut [T]) > void {
    if (items.len() == 0) {
        std\panic("slice bounds out of range [:-1]");
    }
    _ = items.pop();
}

export fun makeSlice::<T>(size: int, capacity: int?, zero: T) > mut [T] {
    if (size < 0 or size > (capacity ?? size)) {
        std\panic("make: invalid slice length or capacity");
    }
    var result: mut [T] = mut [];
    while (result.len() < size) {
        result.append(zero);
    }
    return result;
}

export fun makeFreshSlice::<T>(size: int, capacity: int?, zero: fun () > T) > mut [T] {
    if (size < 0 or size > (capacity ?? size)) {
        std\panic("make: invalid slice length or capacity");
    }
    var result: mut [T] = mut [];
    while (result.len() < size) {
        result.append(zero());
    }
    return result;
}

export fun min::<T>(items: [T], less: fun (p0: T, p1: T) > bool) > T {
    var minimum = items[0];
    foreach (item in items) {
        if (less(item, p1: minimum)) {
            minimum = item;
        }
    }
    return minimum;
}

export fun deleteFunc::<T>(items: [T], remove: fun (p0: T) > bool) > mut [T] {
    var result: mut [T] = mut [];
    foreach (item in items) {
        if (!remove(item)) {
            result.append(item);
        }
    }
    return result;
}

export fun sorted::<T>(items: [T], less: fun (p0: T, p1: T) > bool) > mut [T] {
    var result = items.cloneMutable();
    result.sort(fun (a: T, b: T) > bool => less(a, p1: b));
    return result;
}
`
