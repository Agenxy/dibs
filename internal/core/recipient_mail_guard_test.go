// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"testing"
)

// Covers direct membership/address writes, taking Message.To's address, and
// delete/clear or maps.Copy/DeleteFunc/Insert on the message-map type. This is
// bounded syntax/type checking, not proof against every possible write or
// general alias analysis. Fresh-rebuild comparison at every capacity read is
// the independent second protection, including missing-update controls.
func TestMessageMembershipWritesUseRecipientHelpers(t *testing.T) {
	fset, files, info, pkg := loadFoldGuardPackage(t)
	for _, violation := range recipientWriteViolations(fset, files, info, pkg) {
		t.Error(violation)
	}
}

func TestRecipientWriteGuardControls(t *testing.T) {
	_, _, _, production := loadFoldGuardPackage(t)
	imports := collectionGuardImports{}
	imports.add(production)
	for _, tc := range []struct {
		name, body string
		want       int
	}{
		{"add", `s.Messages[1] = m`, 1},
		{"alias add", `alias := s.Messages; alias[1] = m`, 1},
		{"delete", `delete(s.Messages, 1)`, 1},
		{"alias clear", `alias := s.Messages; clear(alias)`, 1},
		{"readdress", `m.To = "heir"`, 1},
		{"pointer alias", `alias := m; alias.To = "heir"`, 1},
		{"whole message", `*m = Message{To:"heir"}`, 1},
		{"replace map", `s.Messages = map[uint64]*Message{}`, 1},
		{"take recipient address", `to := &m.To; *to = "heir"`, 1},
		{"maps copy", `maps.Copy(s.Messages, map[uint64]*Message{1: m})`, 1},
		{"maps delete func", `maps.DeleteFunc(s.Messages, func(_ uint64, _ *Message) bool { return true })`, 1},
		{"maps insert", `maps.Insert(s.Messages, maps.All(map[uint64]*Message{1: m}))`, 1},
		{"unrelated map copy", `maps.Copy(map[string]int{}, map[string]int{})`, 0},
		{"read map clone", `_ = maps.Clone(s.Messages)`, 0},
		{"take op address", `to := &op.To; *to = "heir"`, 0},
		{"op address is not mail", `op.To = "heir"`, 0},
		{"read", `_ = s.Messages[1]; _ = m.To`, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := `package fixture
import "maps"
type Message struct{ To string }
type State struct{ Messages map[uint64]*Message }
type Op struct{ To string }
var _ = maps.All(map[uint64]*Message{})
func probe(s *State, m *Message, op *Op) { ` + tc.body + ` }
`
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, "fixture.go", source, 0)
			if err != nil {
				t.Fatal(err)
			}
			info := newFoldGuardInfo()
			pkg, err := (&types.Config{Importer: imports}).Check("fixture", fset, []*ast.File{file}, info)
			if err != nil {
				t.Fatal(err)
			}
			if got := len(recipientWriteViolations(fset, []*ast.File{file}, info, pkg)); got != tc.want {
				t.Fatalf("guard reports %d writes, want %d", got, tc.want)
			}
		})
	}
}

func recipientWriteViolations(fset *token.FileSet, files []*ast.File, info *types.Info, pkg *types.Package) []string {
	message := pkg.Scope().Lookup("Message").Type()
	messageMap := types.NewMap(types.Typ[types.Uint64], types.NewPointer(message))
	var violations []string
	for _, file := range files {
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			signature := info.Defs[fn.Name].Type().(*types.Signature)
			receiver := signature.Recv()
			state := pkg.Scope().Lookup("State").Type()
			allowed := receiver != nil && types.Identical(receiver.Type(), types.NewPointer(state)) &&
				(fn.Name.Name == "putMessage" || fn.Name.Name == "removeMessage" || fn.Name.Name == "readdressMessage")
			if cache := pkg.Scope().Lookup("recipientMailIndex"); cache != nil && receiver != nil &&
				types.Identical(receiver.Type(), types.NewPointer(cache.Type())) {
				allowed = fn.Name.Name == "add" || fn.Name.Name == "remove"
			}
			if allowed {
				continue
			}
			write := func(expr ast.Expr) {
				bad := false
				switch lhs := expr.(type) {
				case *ast.IndexExpr:
					bad = types.Identical(info.TypeOf(lhs.X), messageMap)
				case *ast.SelectorExpr:
					bad = types.Identical(info.TypeOf(lhs), messageMap)
					bad = bad || recipientAddressField(lhs, info, message)
				case *ast.StarExpr:
					bad = types.Identical(info.TypeOf(lhs), message)
				}
				if bad {
					violations = append(violations, fmt.Sprintf("%s: message membership/address write outside recipient helpers", fset.Position(expr.Pos())))
				}
			}
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				switch n := node.(type) {
				case *ast.AssignStmt:
					for _, lhs := range n.Lhs {
						write(lhs)
					}
				case *ast.CallExpr:
					if recipientMapMutation(n, info, messageMap) {
						violations = append(violations, fmt.Sprintf("%s: message map mutation outside recipient helpers", fset.Position(n.Pos())))
					}
				case *ast.UnaryExpr:
					if n.Op == token.AND && recipientAddressField(ast.Unparen(n.X), info, message) {
						violations = append(violations, fmt.Sprintf("%s: Message.To address escapes recipient helpers", fset.Position(n.Pos())))
					}
				}
				return true
			})
		}
	}
	return violations
}

func recipientAddressField(expr ast.Expr, info *types.Info, message types.Type) bool {
	field, ok := expr.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	selection := info.Selections[field]
	return selection != nil && selection.Obj().Name() == "To" &&
		(types.Identical(info.TypeOf(field.X), types.NewPointer(message)) || types.Identical(info.TypeOf(field.X), message))
}

func recipientMapMutation(call *ast.CallExpr, info *types.Info, messageMap types.Type) bool {
	if len(call.Args) == 0 || !types.Identical(info.TypeOf(call.Args[0]), messageMap) {
		return false
	}
	if id, ok := call.Fun.(*ast.Ident); ok {
		return id.Name == "delete" || id.Name == "clear"
	}
	selector, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	fn, ok := info.Uses[selector.Sel].(*types.Func)
	return ok && fn.Pkg() != nil && fn.Pkg().Path() == "maps" &&
		(fn.Name() == "Copy" || fn.Name() == "DeleteFunc" || fn.Name() == "Insert")
}
