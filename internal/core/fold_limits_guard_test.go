// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// This is a static rule, not a claim that a wire carries current. Behavioural
// tests independently prove stamping, nil compatibility and replay equality.
// Traverse references, not just calls: callbacks, aliases and method values
// must not make a new Limits read invisible. Typed selections catch State
// aliases and whole-policy escapes as well as s.Limits.SomeField.
func TestApplyPathCannotReadUnrecordedLimits(t *testing.T) {
	fset, files, info, pkg := loadFoldGuardPackage(t)
	boundaries := map[string]foldLimitBoundary{
		"(*Op).postRetention.PostRetention":           {1, "legacy nil retention carrier"},
		"(*Op).mailboxRetention.MaxMailboxDepth":      {1, "legacy nil retention carrier"},
		"(*Op).sweepRetention.*":                      {1, "legacy nil sweep carrier"},
		"(*BlobAdmission).policy.*":                   {1, "legacy nil blob carrier"},
		"(*Op).sendFoldInputs.DefaultDeadline":        {1, "legacy nil send carrier"},
		"(*Op).sendFoldInputs.MaxDeadline":            {1, "legacy nil send carrier"},
		"(*Op).sendFoldInputs.MaxDeadlineDormant":     {1, "legacy nil send carrier"},
		"(*Op).linkedDeadline.MaxDeadlineDormant":     {1, "legacy nil linked receipt carrier"},
		"(*Op).registerTTL.AgentTTL":                  {1, "legacy nil registration carrier"},
		"(*State).contactStillNeeded.MaxMailboxDepth": {2, "legacy capacity contact after transfer"},
		"(*State).sleepingNote.ArchiveRetention":      {1, "reply-only presentation, never state or events"},
	}
	violations, used := auditFoldLimitReads(fset, files, info, pkg, boundaries)
	for _, violation := range violations {
		t.Error(violation)
	}
	for name, boundary := range boundaries {
		if used[name] != boundary.Count {
			t.Errorf("replay limit boundary %s: got %d reads, want %d (%s); do not silently broaden an exception", name, used[name], boundary.Count, boundary.Reason)
		}
	}
}

// Reuse Go's own compiled dependency exports, not a spelling-based resolver
// or a hand-built model of the standard library. The package being checked
// excludes tests, so the guard never follows its own I/O into the core fold.
func loadFoldGuardPackage(t *testing.T) (*token.FileSet, []*ast.File, *types.Info, *types.Package) {
	t.Helper()
	cmd := exec.Command("go", "list", "-deps", "-export", "-json", ".")
	output, err := cmd.Output()
	if err != nil {
		t.Fatalf("load compiled core dependencies: %v", err)
	}
	exports := map[string]string{}
	var sourceFiles []string
	decoder := json.NewDecoder(strings.NewReader(string(output)))
	for {
		var item struct {
			ImportPath, Export, Dir string
			GoFiles                 []string
		}
		if err := decoder.Decode(&item); err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		exports[item.ImportPath] = item.Export
		if item.ImportPath == "github.com/agenxy/dibs/internal/core" {
			for _, name := range item.GoFiles {
				sourceFiles = append(sourceFiles, filepath.Join(item.Dir, name))
			}
		}
	}
	if len(sourceFiles) == 0 {
		t.Fatal("guard did not find the production core package")
	}
	fset := token.NewFileSet()
	var files []*ast.File
	for _, name := range sourceFiles {
		file, err := parser.ParseFile(fset, name, nil, parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, file)
	}
	info := newFoldGuardInfo()
	config := types.Config{Importer: importer.ForCompiler(fset, "gc", func(path string) (io.ReadCloser, error) {
		return os.Open(exports[path])
	})}
	pkg, err := config.Check("github.com/agenxy/dibs/internal/core", fset, files, info)
	if err != nil {
		t.Fatal("type-check production core:", err)
	}
	return fset, files, info, pkg
}

func newFoldGuardInfo() *types.Info {
	return &types.Info{
		Types: map[ast.Expr]types.TypeAndValue{},
		Defs:  map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{},
		Selections: map[*ast.SelectorExpr]*types.Selection{},
	}
}

func foldGuardName(object types.Object) string {
	fn, ok := object.(*types.Func)
	if !ok {
		return object.Name()
	}
	if recv := fn.Type().(*types.Signature).Recv(); recv != nil {
		return "(" + types.TypeString(recv.Type(), func(*types.Package) string { return "" }) + ")." + fn.Name()
	}
	return fn.Name()
}

type foldLimitBoundary struct {
	Count  int
	Reason string
}

func auditFoldLimitReads(
	fset *token.FileSet, files []*ast.File, info *types.Info, pkg *types.Package, boundaries map[string]foldLimitBoundary,
) ([]string, map[string]int) {
	nodes := map[types.Object]ast.Node{}
	docs := map[types.Object]string{}
	parents := map[ast.Node]ast.Node{}
	var root types.Object
	for _, file := range files {
		var stack []ast.Node
		ast.Inspect(file, func(node ast.Node) bool {
			if node == nil {
				stack = stack[:len(stack)-1]
				return true
			}
			if len(stack) != 0 {
				parents[node] = stack[len(stack)-1]
			}
			stack = append(stack, node)
			return true
		})
		for _, decl := range file.Decls {
			switch decl := decl.(type) {
			case *ast.FuncDecl:
				object := info.Defs[decl.Name]
				nodes[object], docs[object] = decl.Body, decl.Doc.Text()
				if foldGuardName(object) == "(*State).Apply" {
					root = object
				}
			case *ast.GenDecl:
				for _, spec := range decl.Specs {
					if spec, ok := spec.(*ast.ValueSpec); ok {
						for _, name := range spec.Names {
							nodes[info.Defs[name]] = spec
						}
					}
				}
			}
		}
	}
	used, seen := map[string]int{}, map[types.Object]bool{}
	if root == nil {
		return []string{"guard did not find (*State).Apply"}, used
	}
	state := pkg.Scope().Lookup("State").Type().Underlying().(*types.Struct)
	var limitsField *types.Var
	for i := range state.NumFields() {
		field := state.Field(i)
		if field.Name() == "Limits" {
			limitsField = field
		}
	}
	if limitsField == nil {
		return []string{"guard did not find the State.Limits field"}, used
	}
	queue := []types.Object{root}
	var violations []string
	for len(queue) != 0 {
		object := queue[0]
		queue = queue[1:]
		if seen[object] || nodes[object] == nil {
			continue
		}
		seen[object] = true
		name := foldGuardName(object)
		ast.Inspect(nodes[object], func(node ast.Node) bool {
			if ident, ok := node.(*ast.Ident); ok {
				queue = append(queue, foldGuardTargets(info.Uses[ident], ident, parents[ident], pkg, nodes)...)
			}
			selector, ok := node.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			selection := info.Selections[selector]
			if selection == nil || selection.Kind() != types.FieldVal || selection.Obj() != limitsField {
				return true
			}
			field := "*" // a whole Limits copy or escape is a read too
			if parent, ok := parents[selector].(*ast.SelectorExpr); ok && parent.X == selector {
				field = parent.Sel.Name
			}
			key := name + "." + field
			if boundary := boundaries[key]; boundary.Reason != "" && strings.Contains(docs[object], "replay-limit-boundary:") {
				used[key]++
			} else {
				violations = append(violations, fmt.Sprintf("%s: Apply reaches %s reading/escaping State.Limits; record the input or justify a narrow boundary", fset.Position(selector.Pos()), name))
			}
			return true
		})
	}
	slices.Sort(violations)
	return violations, used
}

// Resolve both direct references and conservative interface dispatch. A new
// adapter passed to an imported interface must not hide its package methods.
func foldGuardTargets(target types.Object, ident *ast.Ident, parent ast.Node, pkg *types.Package, nodes map[types.Object]ast.Node) []types.Object {
	if target == nil || target.Pkg() != pkg {
		return nil
	}
	var targets []types.Object
	if nodes[target] != nil {
		targets = append(targets, target)
	}
	if fn, ok := target.(*types.Func); ok && nodes[fn] == nil {
		recv := fn.Type().(*types.Signature).Recv()
		if recv == nil {
			return targets
		}
		iface, ok := recv.Type().Underlying().(*types.Interface)
		if !ok {
			return targets
		}
		for candidate := range nodes {
			method, ok := candidate.(*types.Func)
			if !ok || method.Name() != fn.Name() {
				continue
			}
			if r := method.Type().(*types.Signature).Recv(); r != nil && types.Implements(r.Type(), iface) {
				targets = append(targets, method)
			}
		}
	}
	named, ok := target.(*types.TypeName)
	if !ok {
		return targets
	}
	literal, ok := parent.(*ast.CompositeLit)
	if !ok || literal.Type != ident {
		return targets
	}
	for _, typ := range []types.Type{named.Type(), types.NewPointer(named.Type())} {
		methods := types.NewMethodSet(typ)
		for i := range methods.Len() {
			method := methods.At(i).Obj()
			if nodes[method] != nil {
				targets = append(targets, method)
			}
		}
	}
	return targets
}

func TestFoldLimitsGuardSeesIndirectAliasesAndMethodValues(t *testing.T) {
	for _, tc := range []struct {
		entry string
		reads int
	}{
		{"_ = s.Limits", 1},
		{"s.helper()", 1},
		{"f := s.helper; f()", 1},
		{"f := via; f(s)", 1},
		{"callback(s)", 1},
		{"(*Alias)(s).helper()", 1},
		// The constructor conservatively follows the adapter's methods too:
		// this combined case exposes both its direct and helper reads.
		{"wrapped := Wrapper{s}; _ = wrapped.Limits", 2},
		{"var v Iface = s; v.helper()", 1},
		{"consume(Wrapper{s})", 1},
	} {
		t.Run(tc.entry, func(t *testing.T) {
			source := `package fixture
type Limits struct{ Threshold int }
type State struct{ Limits Limits }
type Alias = State
type Wrapper struct{ *State }
type Iface interface{ helper() }
func consume(v Iface) { v.helper() }
func (s *State) Apply() { ` + tc.entry + ` }
func (s *State) helper() { alias := s; _ = alias.Limits.Threshold }
func via(s *State) { s.helper() }
var callback = via
`
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, "fixture.go", source, parser.ParseComments)
			if err != nil {
				t.Fatal(err)
			}
			info := newFoldGuardInfo()
			pkg, err := (&types.Config{}).Check("fixture", fset, []*ast.File{file}, info)
			if err != nil {
				t.Fatal(err)
			}
			violations, _ := auditFoldLimitReads(fset, []*ast.File{file}, info, pkg, nil)
			if len(violations) != tc.reads {
				t.Fatalf("mutation must expose exactly %d unrecorded policy reads, got %v", tc.reads, violations)
			}
		})
	}
}

func TestFoldLimitsGuardRespectsReachabilityAndNarrowBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name, entry, extra string
		violations, reads  int
	}{
		{"unreachable", "", "", 0, 0},
		{"documented-one-field", "s.helper()", "", 0, 1},
		{"new-field-not-exempt", "s.helper()", "_ = s.Limits.Other", 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := `package fixture
type Limits struct{ Threshold, Other int }
type State struct{ Limits Limits }
func (s *State) Apply() { ` + tc.entry + ` }
// replay-limit-boundary: one historical fallback, not a function-wide waiver.
func (s *State) helper() { _ = s.Limits.Threshold; ` + tc.extra + ` }
`
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, "fixture.go", source, parser.ParseComments)
			if err != nil {
				t.Fatal(err)
			}
			info := newFoldGuardInfo()
			pkg, err := (&types.Config{}).Check("fixture", fset, []*ast.File{file}, info)
			if err != nil {
				t.Fatal(err)
			}
			key := "(*State).helper.Threshold"
			violations, used := auditFoldLimitReads(fset, []*ast.File{file}, info, pkg, map[string]foldLimitBoundary{
				key: {1, "exact old input"},
			})
			if len(violations) != tc.violations || used[key] != tc.reads {
				t.Fatalf("wrong graph/boundary result: violations=%v reads=%v", violations, used)
			}
		})
	}
}

type foldGuardFixtureImporter struct{ external *types.Package }

func (i foldGuardFixtureImporter) Import(path string) (*types.Package, error) {
	if path != "external" {
		return nil, fmt.Errorf("unexpected fixture import %q", path)
	}
	return i.external, nil
}

// The imported consumer is deliberately absent from the audited package.
// Only following the concrete adapter's method set can find this read.
func TestFoldLimitsGuardSeesImportedInterfaceAdapter(t *testing.T) {
	fset := token.NewFileSet()
	external, err := parser.ParseFile(fset, "external.go", `package external
type Receiver interface{ Visit() }
func Consume(r Receiver) { r.Visit() }
`, 0)
	if err != nil {
		t.Fatal(err)
	}
	dependency, err := (&types.Config{}).Check("external", fset, []*ast.File{external}, nil)
	if err != nil {
		t.Fatal(err)
	}
	file, err := parser.ParseFile(fset, "fixture.go", `package fixture
import "external"
type Limits struct{ Threshold int }
type State struct{ Limits Limits }
type Adapter struct{ *State }
func (s *State) Apply() { external.Consume(Adapter{s}) }
func (s *State) Visit() { alias := s; _ = alias.Limits.Threshold }
`, 0)
	if err != nil {
		t.Fatal(err)
	}
	info := newFoldGuardInfo()
	config := types.Config{Importer: foldGuardFixtureImporter{dependency}}
	pkg, err := config.Check("fixture", fset, []*ast.File{file}, info)
	if err != nil {
		t.Fatal(err)
	}
	violations, _ := auditFoldLimitReads(fset, []*ast.File{file}, info, pkg, nil)
	if len(violations) != 1 || !strings.Contains(violations[0], "(*State).Visit") {
		t.Fatalf("imported-interface adapter read was hidden: %v", violations)
	}
}
