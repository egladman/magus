package types

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func nestedAnnot(open, leaf, closing string, depth int) string {
	return strings.Repeat(open, depth) + leaf + strings.Repeat(closing, depth)
}

func TestParseAnnot_NestedToMaxDepth(t *testing.T) {
	list := ParseAnnot(nestedAnnot("[", "int", "]", MaxDepth))
	assert.Equal(t, nestedAnnot("[", "int", "]", MaxDepth), list.TypeName())
	assert.IsType(t, &FuncType{}, ParseAnnot(strings.Repeat("fun()>", MaxDepth)+"int"))
	assert.IsType(t, &NamedType{}, ParseAnnot(nestedAnnot("Box<", "int", ">", MaxDepth)))
}

func TestParseAnnot_PastMaxDepthIsUnknown(t *testing.T) {
	assert.Equal(t, Unknown, ParseAnnot(nestedAnnot("[", "int", "]", MaxDepth+1)))
	assert.Equal(t, Unknown, ParseAnnot(nestedAnnot("{str:", "int", "}", MaxDepth+1)))
	assert.Equal(t, Unknown, ParseAnnot("fun("+strings.Repeat("fun(", MaxDepth)+"int)"))
	assert.Equal(t, Unknown, ParseAnnot(nestedAnnot("Box<", "int", ">", MaxDepth+1)))
	assert.Equal(t, Unknown, ParseAnnot(nestedAnnot("fib<", "int", ",int>", MaxDepth+1)))
}

func TestParseAnnot_Primitives(t *testing.T) {
	for _, name := range []string{"int", "double", "str", "bool", "null", "void", "any"} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, name, ParseAnnot(name).TypeName())
		})
	}
}

func TestParseAnnot_EmptyReturnsAny(t *testing.T) {
	assert.Equal(t, "any", ParseAnnot("").TypeName())
}

func TestParseAnnot_ListType(t *testing.T) {
	assert.Equal(t, "[str]", ParseAnnot("[str]").TypeName())
}

func TestParseAnnot_MapType(t *testing.T) {
	assert.Equal(t, "{str:int}", ParseAnnot("{str:int}").TypeName())
}

func TestParseAnnot_FuncType(t *testing.T) {
	assert.Equal(t, "fun(int)str", ParseAnnot("fun(int)str").TypeName())
}

func TestParseAnnot_NamedType(t *testing.T) {
	assert.Equal(t, "MyRecord", ParseAnnot("MyRecord").TypeName())
}

func TestCompat_AnyIsCompatWithAnything(t *testing.T) {
	assert.True(t, Compat(Any, Int), "Compat(Any, Int)")
	assert.True(t, Compat(Str, Any), "Compat(Str, Any)")
}

func TestCompat_NullIsCompatWithAnything(t *testing.T) {
	assert.True(t, Compat(Null, Str), "Compat(Null, Str)")
}

func TestCompat_SameTypeName(t *testing.T) {
	assert.True(t, Compat(Int, Int), "Compat(Int, Int)")
	assert.True(t, Compat(Str, Str), "Compat(Str, Str)")
}

// A backed enum is open over its backing type; an unbacked one is closed, or every
// parameter typed with it would take any int.
func TestCompat_EnumBacking(t *testing.T) {
	backed := &EnumType{Name: "Layout", Cases: []string{"rfc3339"}, Backing: "str"}
	assert.True(t, Compat(Str, backed), "a str where a str-backed enum is expected")
	assert.False(t, Compat(Int, backed), "an int where a str-backed enum is expected")

	closed := &EnumType{Name: "Color", Cases: []string{"red", "green"}}
	assert.False(t, Compat(Int, closed), "an int where an unbacked enum is expected")
	assert.True(t, Compat(closed, closed))
}

func TestCompat_DifferentTypes(t *testing.T) {
	assert.False(t, Compat(Int, Str), "Compat(Int, Str)")
	assert.False(t, Compat(Bool, Double), "Compat(Bool, Double)")
}

// TestCompat_NilFuncReturn guards the structural recursion against nil leaves. A
// function type with no declared return (fun(any)) has Ret == nil; before the nil
// guard, comparing two such types nested in a map panicked with a nil deref.
func TestCompat_NilFuncReturn(t *testing.T) {
	funAny := func() *FuncType { return &FuncType{Params: []Type{Any}} }
	require.Nil(t, funAny().Ret, "setup: fun(any) should have nil Ret")
	assert.True(t, Compat(funAny(), funAny()), "Compat(fun(any), fun(any))")
	// The original crash shape: {str: fun(fun(any)) bool} compared to itself.
	mapOfFunc := func() Type {
		return &MapType{Key: Str, Val: &FuncType{
			Params: []Type{funAny()},
			Ret:    Bool,
		}}
	}
	assert.True(t, Compat(mapOfFunc(), mapOfFunc()), "Compat over nested nil-return func types")
}

func TestCompat_ContainerElementAny(t *testing.T) {
	listAny := &ListType{Elem: Any}
	listDouble := &ListType{Elem: Double}
	listStr := &ListType{Elem: Str}

	// The top-level Any-escape rule applies element-wise: [any] <-> [double].
	assert.True(t, Compat(listAny, listDouble), "Compat([any], [double])")
	assert.True(t, Compat(listDouble, listAny), "Compat([double], [any])")
	// Concrete element mismatches are still rejected.
	assert.False(t, Compat(listStr, listDouble), "Compat([str], [double])")

	mapAny := &MapType{Key: Str, Val: Any}
	mapDouble := &MapType{Key: Str, Val: Double}
	assert.True(t, Compat(mapAny, mapDouble), "Compat({str:any}, {str:double})")
}

func TestCompat_FuncTypes(t *testing.T) {
	f1 := &FuncType{Params: []Type{Int}, Ret: Str}
	f2 := &FuncType{Params: []Type{Int}, Ret: Str}
	f3 := &FuncType{Params: []Type{Str}, Ret: Int}

	assert.True(t, Compat(f1, f2), "Compat(identical FuncTypes)")
	assert.False(t, Compat(f1, f3), "Compat(different FuncTypes)")
}

func TestParseAnnot_GenericInstance(t *testing.T) {
	got, ok := ParseAnnot("Result::<[int],str>?").(*NamedType)
	require.True(t, ok)
	assert.Equal(t, "Result", got.Name)
	assert.Equal(t, "Result::<[int], str>", got.TypeName())
}

func TestInstantiate_SubstitutesFieldsAndMethods(t *testing.T) {
	box := &ObjectType{
		Name:       "Box",
		TypeParams: []string{"T"},
		Fields:     map[string]Type{"item": &NamedType{Name: "T"}, "all": &ListType{Elem: &NamedType{Name: "T"}}},
		Methods:    map[string]*FuncType{"get": {Ret: &NamedType{Name: "T"}}},
	}
	inst := Instantiate(box, []Type{Int})
	assert.Equal(t, "Box::<int>", inst.TypeName())
	assert.Equal(t, Int, inst.Fields["item"])
	assert.Equal(t, "[int]", inst.Fields["all"].TypeName())
	assert.Equal(t, Int, inst.Methods["get"].Ret)
	assert.Equal(t, "T", box.Fields["item"].TypeName(), "the declaration is left unchanged")
}

// Upstream interns a protocol on its module's qualifier and its name, so two
// modules' Named are two protocols and conformance is to one of them.
func TestCompat_ProtocolConformanceIsByDeclaringModule(t *testing.T) {
	cats := &ObjectType{Name: "Named", Module: "cats", IsProtocol: true}
	dogs := &ObjectType{Name: "Named", Module: "dogs", IsProtocol: true}
	entry := &ObjectType{Name: "Named", IsProtocol: true}
	assert.Equal(t, `cats\Named`, cats.ProtocolName())
	assert.Equal(t, "Named", entry.ProtocolName(), "the entry's protocol keeps its bare name")

	cat := &ObjectType{Name: "Cat", Conforms: []string{cats.ProtocolName()}}
	assert.True(t, Compat(cat, cats))
	assert.False(t, Compat(cat, dogs), "conformance to one module's Named is not to another's")
	assert.False(t, Compat(cat, entry))
	assert.True(t, Compat(&ObjectType{Name: "Mine", Conforms: []string{"Named"}}, entry))

	assert.True(t, Compat(cats, cats))
	assert.False(t, Compat(cats, dogs), "one module's protocol is not another's")
	assert.False(t, Compat(cats, entry))
	assert.False(t, Compat(&ObjectType{Name: "Named"}, entry), "an object named like a protocol does not conform to it")
	assert.False(t, Compat(entry, &ObjectType{Name: "Named"}))
}

func TestCompat_GenericInstances(t *testing.T) {
	box := &ObjectType{Name: "Box", TypeParams: []string{"T"}, Fields: map[string]Type{}}
	ofInt, ofStr := Instantiate(box, []Type{Int}), Instantiate(box, []Type{Str})
	assert.True(t, Compat(ofInt, Instantiate(box, []Type{Int})))
	assert.False(t, Compat(ofStr, ofInt))
	assert.True(t, Compat(box, ofInt), "a raw use matches any instance")
	assert.True(t, Compat(Instantiate(box, []Type{&NamedType{Name: "T"}}), ofInt), "an erased argument matches")
}
