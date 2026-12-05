package std

import "fmt"

// resultTwin returns m at the import path `<path>/result`, where each method that
// raises returns a result\Result instead. A script leaves the raising calls one file
// at a time by importing the twin under m's name: `import "vcs/result" as vcs`.
//
// compat(until: no script imports a module that has a twin): m's own methods then
// return the Result, and the twin and this function are deleted.
func resultTwin(m Module) Module {
	twin := m.WithTags()
	twin.Name = m.Name + "result"
	twin.TwinOf = m.Name
	twin.Path = m.ImportPath() + "/result"
	twin.Doc = m.Doc + " Each failure is returned as a result\\Result in place of being raised."
	methods := make([]Method, len(twin.Methods))
	for i, meth := range twin.Methods {
		methods[i] = resultMethod(meth)
	}
	twin.Methods = methods
	return twin
}

// resultMethod returns meth with its error as a value. A method that does not raise,
// or that returns more than one value, is returned as it is.
func resultMethod(meth Method) Method {
	if !meth.Raises || len(meth.Returns) > 1 {
		return meth
	}
	payload := TypeBool.BuzzName()
	if len(meth.Returns) == 1 {
		payload = resultPayload(meth.Returns[0])
	}
	meth.Raises = false
	meth.Returns = []Ret{{Object: fmt.Sprintf(`result\Result::<%s>`, payload)}}
	return meth
}

// resultPayload names the Buzz type ret crosses as inside a Result.
func resultPayload(ret Ret) string {
	if ret.Object != "" {
		return ret.Object
	}
	if ret.Nullable {
		return ret.Type.BuzzName() + "?"
	}
	return ret.Type.BuzzName()
}
