// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/tools/go/ssa"
)

// Gob erases the nil/empty distinction for slices. A State-owned slice must
// therefore never make that distinction load-bearing, even behind an alias
// or a helper. Op and event slices are not State and retain their nil meaning.
func TestStateSlicesCannotDistinguishNilFromEmpty(t *testing.T) {
	fset, files, _, pkg := loadFoldGuardPackage(t)
	imports := collectionGuardImports{}
	imports.add(pkg)
	program := buildCollectionGuard(t, fset, files, pkg.Path(), &types.Config{Importer: imports})
	for _, violation := range program.violations(fset) {
		t.Error(violation)
	}
}

type collectionGuardImports map[string]*types.Package

func (imports collectionGuardImports) add(pkg *types.Package) {
	if imports[pkg.Path()] != nil {
		return
	}
	imports[pkg.Path()] = pkg
	for _, imported := range pkg.Imports() {
		imports.add(imported)
	}
}

func (imports collectionGuardImports) Import(path string) (*types.Package, error) {
	if pkg := imports[path]; pkg != nil {
		return pkg, nil
	}
	return nil, fmt.Errorf("collection guard has no checked dependency %q", path)
}

type collectionGuard struct {
	fields         map[types.Object]bool
	funcs          map[*ssa.Function]bool
	origins        map[ssa.Value]bool
	memory         map[collectionLocation]bool
	returns        map[*ssa.Function]map[int]bool
	returnedFields map[collectionReturn]bool
	changed        bool
}

func buildCollectionGuard(t *testing.T, fset *token.FileSet, files []*ast.File, path string, config *types.Config) *collectionGuard {
	t.Helper()
	info := newFoldGuardInfo()
	info.Implicits = map[ast.Node]types.Object{}
	info.Instances = map[*ast.Ident]types.Instance{}
	info.Scopes = map[ast.Node]*types.Scope{}
	info.FileVersions = map[*ast.File]string{}
	checked, err := config.Check(path, fset, files, info)
	if err != nil {
		t.Fatal("build collection provenance:", err)
	}
	program := ssa.NewProgram(fset, ssa.InstantiateGenerics|ssa.SanityCheckFunctions)
	imports := collectionGuardImports{}
	imports.add(checked)
	for _, imported := range imports {
		if imported != checked {
			program.CreatePackage(imported, nil, nil, true)
		}
	}
	pkg := program.CreatePackage(checked, files, info, false)
	pkg.Build()
	g := &collectionGuard{
		fields: stateCollectionFields(pkg.Pkg), funcs: map[*ssa.Function]bool{},
		origins: map[ssa.Value]bool{}, memory: map[collectionLocation]bool{},
		returns: map[*ssa.Function]map[int]bool{}, returnedFields: map[collectionReturn]bool{},
	}
	for _, object := range info.Defs {
		if object, ok := object.(*types.Func); ok {
			g.addFunction(pkg.Prog.FuncValue(object))
		}
	}
	for _, member := range pkg.Members {
		if fn, ok := member.(*ssa.Function); ok {
			g.addFunction(fn)
		}
	}
	return g
}

func stateCollectionFields(pkg *types.Package) map[types.Object]bool {
	fields := map[types.Object]bool{}
	seen := map[types.Type]bool{}
	var visit func(types.Type)
	visit = func(typ types.Type) {
		typ = types.Unalias(typ)
		if seen[typ] {
			return
		}
		seen[typ] = true
		switch typ := typ.Underlying().(type) {
		case *types.Pointer:
			visit(typ.Elem())
		case *types.Slice:
			visit(typ.Elem())
		case *types.Array:
			visit(typ.Elem())
		case *types.Map:
			visit(typ.Elem())
		case *types.Struct:
			for i := range typ.NumFields() {
				field := typ.Field(i)
				if field.Exported() {
					fields[field] = true
					visit(field.Type())
				}
			}
		}
	}
	if state := pkg.Scope().Lookup("State"); state != nil {
		visit(state.Type())
	}
	return fields
}

func (g *collectionGuard) addFunction(fn *ssa.Function) {
	if fn == nil || g.funcs[fn] || len(fn.Blocks) == 0 {
		return
	}
	g.funcs[fn] = true
	g.changed = true
	for _, child := range fn.AnonFuncs {
		g.addFunction(child)
	}
}

func collectionCarrier(typ types.Type) bool {
	switch typ.Underlying().(type) {
	case *types.Slice, *types.Pointer, *types.Interface, *types.Map:
		return true
	}
	return false
}

func (g *collectionGuard) mark(value ssa.Value) {
	if value != nil && collectionCarrier(value.Type()) && !g.origins[value] {
		g.origins[value] = true
		if _, pointer := value.Type().Underlying().(*types.Pointer); pointer {
			g.memory[collectionAddress(value)] = true
		}
		g.changed = true
	}
}

// Distinct FieldAddr instructions can name the same local struct field.
// Track that memory by base and field path, not the instruction identity, and
// do not taint the entire struct (its event/Op sibling can have nil meaning).
type collectionLocation struct {
	base ssa.Value
	path string
}

func collectionAddress(value ssa.Value) collectionLocation {
	if field, ok := value.(*ssa.FieldAddr); ok {
		address := collectionAddress(field.X)
		address.path += "." + strconv.Itoa(field.Field)
		return address
	}
	return collectionLocation{base: value}
}

func (g *collectionGuard) copyMemory(from, into ssa.Value) {
	source, target := collectionAddress(from), collectionAddress(into)
	g.copyMemoryLocations(source, target)
}

func (g *collectionGuard) copyMemoryLocations(source, target collectionLocation) {
	for address := range g.memory {
		if address.base != source.base || address.path != source.path && !strings.HasPrefix(address.path, source.path+".") {
			continue
		}
		copy := collectionLocation{target.base, target.path + strings.TrimPrefix(address.path, source.path)}
		if !g.memory[copy] {
			g.memory[copy] = true
			g.changed = true
		}
	}
}

func (g *collectionGuard) stateSlice(typ types.Type, index int) bool {
	if ptr, ok := typ.Underlying().(*types.Pointer); ok {
		typ = ptr.Elem()
	}
	owner, ok := typ.Underlying().(*types.Struct)
	if !ok {
		return false
	}
	field := owner.Field(index)
	_, slice := field.Type().Underlying().(*types.Slice)
	return slice && g.fields[field]
}

func (g *collectionGuard) propagate(fn *ssa.Function, instruction ssa.Instruction) {
	if value, ok := instruction.(ssa.Value); ok && g.memory[collectionAddress(value)] {
		g.mark(value)
	}
	switch instruction := instruction.(type) {
	case *ssa.FieldAddr:
		if g.stateSlice(instruction.X.Type(), instruction.Field) {
			g.mark(instruction)
		}
	case *ssa.Field:
		source := collectionAddress(instruction.X)
		source.path += "." + strconv.Itoa(instruction.Field)
		g.copyMemoryLocations(source, collectionAddress(instruction))
		if g.stateSlice(instruction.X.Type(), instruction.Field) {
			g.mark(instruction)
		}
	case *ssa.Store:
		g.copyMemory(instruction.Val, instruction.Addr)
		if g.origins[instruction.Val] {
			g.mark(instruction.Addr)
		}
	case *ssa.UnOp:
		if instruction.Op == token.MUL {
			g.copyMemory(instruction.X, instruction)
		}
	case *ssa.Phi:
		for _, edge := range instruction.Edges {
			g.copyMemory(edge, instruction)
		}
	case *ssa.MapUpdate:
		if g.origins[instruction.Value] {
			g.mark(instruction.Map)
		}
	case *ssa.Return:
		g.recordReturns(fn, instruction)
	case *ssa.MakeClosure:
		g.closure(instruction)
	case ssa.CallInstruction:
		g.call(instruction)
		return // call results require a return/argument rule, not arbitrary operands
	case *ssa.Extract:
		g.extract(instruction)
		return // tuple positions must not taint unrelated Op/event results
	}
	if value, ok := instruction.(ssa.Value); ok && collectionCarrier(value.Type()) {
		for _, operand := range instruction.Operands(nil) {
			if operand != nil && g.origins[*operand] {
				g.mark(value)
			}
		}
	}
}

func (g *collectionGuard) recordReturns(fn *ssa.Function, ret *ssa.Return) {
	for i, result := range ret.Results {
		g.recordReturnedFields(fn, i, result)
		if !g.origins[result] || g.returns[fn][i] {
			continue
		}
		if g.returns[fn] == nil {
			g.returns[fn] = map[int]bool{}
		}
		g.returns[fn][i] = true
		g.changed = true
	}
}

func (g *collectionGuard) closure(closure *ssa.MakeClosure) {
	fn := closure.Fn.(*ssa.Function)
	g.addFunction(fn)
	for i, bound := range closure.Bindings {
		if g.origins[bound] {
			g.mark(fn.FreeVars[i])
		}
	}
}

func (g *collectionGuard) violations(fset *token.FileSet) []string {
	for g.changed = true; g.changed; {
		g.changed = false
		for fn := range g.funcs {
			for _, block := range fn.Blocks {
				for _, instruction := range block.Instrs {
					g.propagate(fn, instruction)
				}
			}
		}
	}
	found := map[token.Pos]string{}
	for fn := range g.funcs {
		for _, block := range fn.Blocks {
			for _, instruction := range block.Instrs {
				if check, ok := instruction.(*ssa.BinOp); ok && g.nilSliceCheck(check) {
					found[check.Pos()] = fmt.Sprintf("%s: %s distinguishes nil from empty in a State-owned slice; use len", fset.Position(check.Pos()), fn.Name())
				}
			}
		}
	}
	var out []string
	for _, violation := range found {
		out = append(out, violation)
	}
	slices.Sort(out)
	return out
}

func (g *collectionGuard) nilSliceCheck(check *ssa.BinOp) bool {
	if check.Op != token.EQL && check.Op != token.NEQ {
		return false
	}
	value, constant := check.X, check.Y
	if nilValue, ok := constant.(*ssa.Const); !ok || !nilValue.IsNil() {
		value, constant = check.Y, check.X
	}
	nilValue, ok := constant.(*ssa.Const)
	_, slice := value.Type().Underlying().(*types.Slice)
	return ok && nilValue.IsNil() && slice && g.origins[value]
}
