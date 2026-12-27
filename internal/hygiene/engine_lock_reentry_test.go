// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package hygiene

import (
	"fmt"
	"go/token"
	"go/types"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/callgraph"
	"golang.org/x/tools/go/callgraph/cha"
	"golang.org/x/tools/go/callgraph/vta"
	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/ssa/ssautil"
)

const enginePackage = "github.com/agenxy/dibs/internal/engine"

// Catch synchronous re-entry while an engine function holds a mutex. The
// daemon's real package graph supplies the possible callees of interface and
// function-value calls. The walk follows synchronous engine calls and uses
// field declaration identities, so it works across Engine and state receivers.
// This is a conservative source guard, with no runtime alias or branch
// correlation. It does not model lock ownership transferred across returns,
// deferred callbacks, or dependencies that synchronously call back into engine.
func TestEngineDoesNotReenterHeldMutex(t *testing.T) {
	root := repoRoot(t)
	prog := loadDaemonSSA(t, root)
	functions := ssautil.AllFunctions(prog)
	operations, lockers := engineMutexInventory(functions)
	t.Logf("found %d acquired engine mutexes across %d functions with mutex operations", len(lockers), len(operations))
	if len(lockers) < 2 || len(operations) < 2 {
		t.Fatal("engine mutex inventory is empty or incomplete")
	}

	graph := vta.CallGraph(functions, cha.CallGraph(prog))
	var problems []string
	for mutex, acquisitions := range lockers {
		for fn := range acquisitions {
			held := heldEngineMutexSites(fn, mutex, operations[fn])
			for instruction, op := range operations[fn] {
				if op.mutex == mutex && op.acquires && held[instruction] {
					pos := engineSourcePosition(root, prog.Fset, instruction.Pos())
					problems = append(problems, fmt.Sprintf("%s: engine mutex re-entry: repeated acquisition in %s",
						pos, fn.Name()))
				}
			}
			problems = append(problems, engineReentryPaths(root, prog.Fset, graph, fn, held, acquisitions)...)
		}
	}
	slices.Sort(problems)
	for _, problem := range slices.Compact(problems) {
		t.Error(problem)
	}
}

func loadDaemonSSA(t *testing.T, root string) *ssa.Program {
	t.Helper()
	loaded, err := packages.Load(&packages.Config{
		Context: t.Context(), Dir: root, Mode: packages.LoadAllSyntax,
	}, "./cmd/dibd")
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded) != 1 || packages.PrintErrors(loaded) != 0 {
		t.Fatal("could not load the production daemon for engine lock analysis")
	}
	prog, _ := ssautil.AllPackages(loaded, ssa.InstantiateGenerics)
	prog.Build()
	return prog
}

type engineMutex struct {
	field *types.Var // Go declaration, independent of the expression naming the field
	local ssa.Value  // SSA identity for a non-field receiver
}

type engineMutexOp struct {
	mutex    engineMutex
	acquires bool
}

func inEngine(fn *ssa.Function) bool {
	if pkg := fn.Package(); pkg != nil {
		return pkg.Pkg.Path() == enginePackage
	}
	obj := fn.Object()
	return obj != nil && obj.Pkg() != nil && obj.Pkg().Path() == enginePackage
}

func mutexReceiver(receiver ssa.Value) engineMutex {
	field, ok := receiver.(*ssa.FieldAddr)
	if !ok {
		return engineMutex{local: receiver}
	}
	pointer := field.X.Type().Underlying().(*types.Pointer)
	owner := pointer.Elem().Underlying().(*types.Struct)
	return engineMutex{field: owner.Field(field.Field)}
}

// Only the blocking acquisitions are re-entry. RLock is blocking when an
// RWMutex has a waiting writer, so recursive read acquisition can deadlock too.
func engineMutexOperation(instruction ssa.Instruction) (engineMutexOp, bool) {
	call, ok := instruction.(*ssa.Call)
	if !ok {
		return engineMutexOp{}, false
	}
	callee := call.Common().StaticCallee()
	if callee == nil || callee.Package() == nil || callee.Package().Pkg.Path() != "sync" ||
		callee.Signature.Recv() == nil || len(call.Common().Args) != 1 {
		return engineMutexOp{}, false
	}
	switch callee.Name() {
	case "Lock", "RLock":
		return engineMutexOp{mutex: mutexReceiver(call.Common().Args[0]), acquires: true}, true
	case "Unlock", "RUnlock":
		return engineMutexOp{mutex: mutexReceiver(call.Common().Args[0])}, true
	default:
		return engineMutexOp{}, false
	}
}

type (
	engineLockSites map[ssa.Instruction]engineMutexOp
	engineAcquirers map[*ssa.Function]bool
)

func engineMutexInventory(functions map[*ssa.Function]bool) (
	map[*ssa.Function]engineLockSites, map[engineMutex]engineAcquirers,
) {
	operations := make(map[*ssa.Function]engineLockSites)
	lockers := make(map[engineMutex]engineAcquirers)
	for fn := range functions {
		if !inEngine(fn) {
			continue
		}
		for _, block := range fn.Blocks {
			for _, instruction := range block.Instrs {
				op, ok := engineMutexOperation(instruction)
				if !ok {
					continue
				}
				if operations[fn] == nil {
					operations[fn] = make(engineLockSites)
				}
				operations[fn][instruction] = op
				if op.acquires {
					if lockers[op.mutex] == nil {
						lockers[op.mutex] = make(engineAcquirers)
					}
					lockers[op.mutex][fn] = true
				}
			}
		}
	}
	return operations, lockers
}

// A block can be reached unheld, or reached with this mutex possibly held.
// Joining with OR is conservative and revisits a block at most twice.
// A deferred Unlock leaves the mutex held during the function's calls.
func heldEngineMutexSites(fn *ssa.Function, mutex engineMutex, operations engineLockSites) map[ssa.Instruction]bool {
	held := make(map[ssa.Instruction]bool)
	in := map[*ssa.BasicBlock]bool{fn.Blocks[0]: false}
	queue := []*ssa.BasicBlock{fn.Blocks[0]}
	for len(queue) > 0 {
		block := queue[0]
		queue = queue[1:]
		locked := in[block]
		for _, instruction := range block.Instrs {
			if locked {
				held[instruction] = true
			}
			if op, ok := operations[instruction]; ok && op.mutex == mutex {
				locked = op.acquires
			}
		}
		for _, successor := range block.Succs {
			prior, reached := in[successor]
			if !reached || (locked && !prior) {
				in[successor] = locked
				queue = append(queue, successor)
			}
		}
	}
	return held
}

func engineReentryPaths(
	root string, files *token.FileSet, graph *callgraph.Graph, fn *ssa.Function,
	held map[ssa.Instruction]bool, acquisitions engineAcquirers,
) []string {
	var problems []string
	node := graph.Nodes[fn]
	if node == nil {
		return nil
	}
	for _, edge := range node.Out {
		if !held[edge.Site] || !synchronousEngineCall(edge) {
			continue
		}
		if path := pathToEngineAcquisition(edge.Callee, acquisitions); len(path) > 0 {
			pos := engineSourcePosition(root, files, edge.Pos())
			problems = append(problems, fmt.Sprintf("%s: engine mutex re-entry: %s -> %s",
				pos, fn.Name(), strings.Join(path, " -> ")))
		}
	}
	return problems
}

func engineSourcePosition(root string, files *token.FileSet, at token.Pos) token.Position {
	pos := files.Position(at)
	if relative, err := filepath.Rel(root, pos.Filename); err == nil {
		pos.Filename = filepath.ToSlash(relative)
	}
	return pos
}

func synchronousEngineCall(edge *callgraph.Edge) bool {
	_, synchronous := edge.Site.(*ssa.Call)
	return synchronous && inEngine(edge.Callee.Func)
}

func pathToEngineAcquisition(start *callgraph.Node, acquisitions engineAcquirers) []string {
	parents := map[*callgraph.Node]*callgraph.Node{start: nil}
	queue := []*callgraph.Node{start}
	for len(queue) > 0 {
		node := queue[0]
		queue = queue[1:]
		if acquisitions[node.Func] {
			var path []string
			for step := node; step != nil; step = parents[step] {
				path = append(path, step.Func.Name())
			}
			slices.Reverse(path)
			return path
		}
		for _, edge := range node.Out {
			next := edge.Callee
			if _, seen := parents[next]; !seen && synchronousEngineCall(edge) {
				parents[next] = node
				queue = append(queue, next)
			}
		}
	}
	return nil
}
