package buzz

import (
	"fmt"
	"slices"
	"strings"

	"github.com/egladman/magus/libs/gopherbuzz/ast"
	"github.com/egladman/magus/libs/gopherbuzz/types"
)

// buildObjectType is v's type. An instance and the type value share it, so an
// instance can name a static field too.
func (c *checker) buildObjectType(v *ast.ObjectDecl) *types.ObjectType {
	home, _ := c.resolveHome(v)
	ot := &types.ObjectType{
		Name: v.Name, Module: home.qualifier, IsProtocol: v.IsProtocol, TypeParams: v.TypeParams,
		Fields:  make(map[string]types.Type, len(v.Fields)+len(v.StaticFields)),
		Methods: make(map[string]*types.FuncType, len(v.Methods)),
	}
	var required []string
	for _, f := range v.Fields {
		ot.Fields[f.Name] = c.fieldType(f.TypeAnnot)
		noteOptionalField(ot, f.Name, f.TypeAnnot)
		if f.Default == nil && !isNullable(f.TypeAnnot) {
			required = append(required, f.Name)
		}
	}
	if len(required) > 0 && !v.IsProtocol {
		// A cached namespace outlives this check, and so must what it built.
		if c.typeRefs != nil {
			c.base.required[ot] = required
		} else {
			c.required[ot] = required
		}
	}
	for _, f := range v.StaticFields {
		ot.Fields[f.Name] = c.fieldType(f.TypeAnnot)
	}
	for _, m := range v.Methods {
		ot.Methods[m.Name] = c.funDeclType(m)
	}
	return ot
}

func isNullable(annot string) bool { return strings.HasSuffix(strings.TrimSpace(annot), "?") }

func noteOptionalField(object *types.ObjectType, member, annot string) {
	if !isNullable(annot) {
		return
	}
	if object.OptionalFields == nil {
		object.OptionalFields = map[string]bool{}
	}
	object.OptionalFields[member] = true
}

// fieldType is a field's declared type, left for its reader to resolve by name.
// Another module's type resolves now, since only this module's imports know it.
func (c *checker) fieldType(annot string) types.Type {
	if c.declImports[c.building.name] != nil && qualifiedTypeNames(annot) != nil {
		return c.resolveAnnot(annot)
	}
	return types.ParseAnnot(annot)
}

// requiredFields is what a literal of ot must set.
func (c *checker) requiredFields(ot *types.ObjectType) []string {
	if r, ok := c.required[ot]; ok {
		return r
	}
	return c.base.required[ot]
}

func (c *checker) checkObjectDecl(v *ast.ObjectDecl) {
	if v.IsProtocol {
		return // its members are signatures, which have no body
	}
	c.checkDuplicateMembers(v)
	ot := c.declaredObject(v)
	c.checkProtocolConformance(v, ot)
	for _, f := range slices.Concat(v.Fields, v.StaticFields) {
		if f.Default == nil {
			continue
		}
		// Inferred so a bare enum case resolves. A mismatch goes unreported.
		c.inferExpected(f.Default, c.resolveAnnot(f.TypeAnnot))
		c.checkMutableDefault(v.Pos, "field "+f.Name, f.TypeAnnot)
	}
	for _, m := range v.Methods {
		// Rebuilt, since the first pass could not resolve a type declared further down.
		sig := c.funDeclType(m)
		ot.Methods[m.Name] = sig
		c.checkReservedMethodSig(m, sig)
		if !m.IsExtern {
			c.checkBody(m, sig, ot)
		}
	}
}

// declaredObject is the type v declares, in a form this check may rewrite.
func (c *checker) declaredObject(v *ast.ObjectDecl) *types.ObjectType {
	if ot, ok := c.types[v.Name].(*types.ObjectType); ok {
		return ot
	}
	if ot := c.ownBaseObject(v.Name); ot != nil {
		return ot
	}
	ot := c.buildObjectType(v)
	ot.Conforms = c.conformance(v)
	return ot
}

// checkDuplicateMembers reports a member that reuses an earlier one's name,
// upstream's E55.
func (c *checker) checkDuplicateMembers(v *ast.ObjectDecl) {
	seen := make(map[string]bool, len(v.Fields)+len(v.StaticFields)+len(v.Methods))
	add := func(pos ast.Pos, name string) {
		if seen[name] {
			c.errorf(pos, "a member with that name already exists: %q", name)
		}
		seen[name] = true
	}
	for _, f := range v.Fields {
		add(v.Pos, f.Name)
	}
	for _, f := range v.StaticFields {
		add(v.Pos, f.Name)
	}
	for _, m := range v.Methods {
		add(m.Pos, m.Name)
	}
}

func (c *checker) inferObjectLit(v *ast.ObjectLit) types.Type {
	if c.unboundQualifier(v.Namespace) {
		c.unimportedNamespace(v.Pos, v.Namespace, fmt.Sprintf(`undefined type "%s\%s"`, v.Namespace, v.TypeName))
		return types.Unknown
	}
	resolved, ok := c.namedType(v.TypeName)
	if v.Namespace != "" {
		if member, _ := c.namespaceMemberType(v.Namespace, v.TypeName); member != nil {
			resolved, ok = member, true
		}
	}
	if !ok {
		c.errorfc(v.Pos, UndefinedType, "undefined type %q", v.TypeName)
		return types.Any
	}
	ot, ok := resolved.(*types.ObjectType)
	if !ok {
		c.errorf(v.Pos, "%s is not an object type", v.TypeName)
		return types.Any
	}
	if v.TypeArgs != "" {
		ot = types.Instantiate(ot, c.literalTypeArgs(v.TypeArgs))
	}
	for i := range v.Keys {
		c.checkLiteralField(v, i, ot)
	}
	for _, name := range c.requiredFields(ot) {
		if !slices.Contains(v.Keys, name) {
			c.errorfc(v.Pos, ArgumentError, "Property `%s` was not initialized and has no default value", name)
		}
	}
	return ot
}

// checkLiteralField checks the field that v sets at index i.
func (c *checker) checkLiteralField(v *ast.ObjectLit, i int, ot *types.ObjectType) {
	key := v.Keys[i]
	field, exists := ot.Fields[key]
	if !exists {
		c.errorfc(v.Pos, ArgumentError, "object %s has no field %q", v.TypeName, key)
	}
	if i >= len(v.Values) {
		return
	}
	value := v.Values[i]
	if !exists {
		c.infer(value)
		return
	}
	want := c.resolveType(field)
	got := c.inferExpected(value, want)
	if _, erased := want.(*types.NamedType); erased {
		return
	}
	if !c.compat(got, want) || c.enumGotPrimitive(want, got) {
		c.errorfc(ast.NodePos(value), TypeMismatch, "wrong property type: field %s.%s is %s, got %s", v.TypeName, key, want.TypeName(), got.TypeName())
	}
}
