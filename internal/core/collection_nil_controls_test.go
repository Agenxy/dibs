// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"strings"
	"testing"
)

func TestStateSliceNilGuardControls(t *testing.T) {
	for _, tc := range []struct {
		name, body, extra string
		want              int
	}{
		{"direct", "return s.Items == nil", "", 1},
		{"reverse", "return nil != s.Items", "", 1},
		{"alias", "items := s.Items; return items == nil", "", 1},
		{"phi", "items := s.Items; if flag { items = nil }; return items != nil", "", 1},
		{"helper", "return check(s.Items)", "func check(items []string) bool { return items == nil }", 1},
		{"return", "return get(s) == nil", "func get(s *State) []string { return s.Items }", 1},
		{"closure", "items := s.Items; f := func() bool { return items == nil }; return f()", "", 1},
		{"generic", "return same(s.Items) == nil", "func same[T any](items []T) []T { return items }", 1},
		{"pointer", "items := &s.Items; return *items == nil", "", 1},
		{"map-alias", "bag := map[string][]string{\"items\": s.Items}; return bag[\"items\"] == nil", "", 1},
		{"struct-alias", "box := struct{ Items []string }{s.Items}; return box.Items == nil", "", 1},
		{"struct-event-control", "box := struct{ Items []string; Events []int }{Items: s.Items}; return box.Events == nil", "", 0},
		{"struct-helper", "return check(Box{Items: s.Items})", "type Box struct { Items []string }; func check(box Box) bool { return box.Items == nil }", 1},
		{"struct-return", "return get(s).Items == nil", "type Box struct { Items []string }; func get(s *State) Box { return Box{Items: s.Items} }", 1},
		{"struct-return-event-control", "return get(s).Events == nil", "type Box struct { Items []string; Events []int }; func get(s *State) Box { return Box{Items: s.Items} }", 0},
		{"struct-phi", "box := Box{Items: s.Items}; if flag { box = Box{} }; return box.Items == nil", "type Box struct { Items []string }", 1},
		{"callback", "return indirect(s.Items, check)", "func check(items []string) bool { return items == nil }; func indirect(items []string, f func([]string) bool) bool { return f(items) }", 1},
		{"interface", "var c checker = local{}; return c.check(s.Items)", "type checker interface { check([]string) bool }; type local struct{}; func (local) check(items []string) bool { return items == nil }", 1},
		{"global-init", "return false", "var saved = &State{}; var distinguishes = saved.Items == nil", 1},
		{"length", "return len(s.Items) == 0", "", 0},
		{"op-input", "return op.Items == nil", "", 0},
		{"event-control", "return events == nil", "", 0},
		{"clone-canonical", "return append([]string{}, s.Items...) == nil", "", 0},
		{"tuple-control", "_, evs := both(s); return evs == nil", "func both(s *State) ([]string, []int) { return s.Items, nil }", 0},
		{"canonical-helper", "return canonical(s.Items) == nil", "func canonical(items []string) []string { return append([]string{}, items...) }", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := `package core
type State struct { Items []string }
type Op struct { Items []string }
func Probe(s *State, op *Op, flag bool, events []int) bool { ` + tc.body + ` }
` + tc.extra
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, "fixture.go", source, 0)
			if err != nil {
				t.Fatal(err)
			}
			guard := buildCollectionGuard(t, fset, []*ast.File{file}, "fixture", &types.Config{})
			if got := guard.violations(fset); len(got) != tc.want {
				for fn := range guard.funcs {
					var body strings.Builder
					_, _ = fn.WriteTo(&body)
					t.Log(body.String())
				}
				t.Fatalf("State provenance guard: got %v, want %d violations", got, tc.want)
			}
		})
	}
}
