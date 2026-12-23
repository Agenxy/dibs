// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"go/types"

	"golang.org/x/tools/go/ssa"
)

func (g *collectionGuard) callees(common *ssa.CallCommon) []*ssa.Function {
	if fn := common.StaticCallee(); fn != nil {
		g.addFunction(fn)
		return []*ssa.Function{fn}
	}
	var out []*ssa.Function
	for fn := range g.funcs {
		if !common.IsInvoke() {
			if types.Identical(common.Signature(), fn.Signature) {
				out = append(out, fn)
			}
			continue
		}
		recv := fn.Signature.Recv()
		iface := common.Value.Type().Underlying().(*types.Interface)
		if recv != nil && fn.Name() == common.Method.Name() && types.Implements(recv.Type(), iface) {
			out = append(out, fn)
		}
	}
	return out
}

func (g *collectionGuard) call(instruction ssa.CallInstruction) {
	common := instruction.Common()
	if builtin, ok := common.Value.(*ssa.Builtin); ok {
		if builtin.Name() == "append" && g.origins[common.Args[0]] {
			g.mark(instruction.Value())
		}
		return
	}
	for _, fn := range g.callees(common) {
		if common.IsInvoke() && g.origins[common.Value] && len(fn.Params) != 0 {
			g.mark(fn.Params[0])
		}
		for i, argument := range common.Args {
			index := i
			if common.IsInvoke() {
				index++
			}
			if index < len(fn.Params) && g.origins[argument] {
				g.mark(fn.Params[index])
			}
			if index < len(fn.Params) {
				g.copyMemory(argument, fn.Params[index])
			}
		}
		g.copyReturnedFields(fn, 0, instruction.Value())
		if g.callResultOrigin(common, 0) {
			g.mark(instruction.Value())
		}
	}
}

func (g *collectionGuard) callResultOrigin(common *ssa.CallCommon, index int) bool {
	for _, fn := range g.callees(common) {
		if len(fn.Blocks) != 0 {
			if g.returns[fn][index] {
				return true
			}
			continue
		}
		// Imported bodies are unavailable. Conservatively retain slice
		// provenance through a Clone-like call rather than trusting its name.
		for _, argument := range common.Args {
			if g.origins[argument] {
				return true
			}
		}
	}
	return false
}

func (g *collectionGuard) extract(extract *ssa.Extract) {
	switch tuple := extract.Tuple.(type) {
	case *ssa.Call:
		for _, fn := range g.callees(tuple.Common()) {
			g.copyReturnedFields(fn, extract.Index, extract)
		}
		if g.callResultOrigin(tuple.Common(), extract.Index) {
			g.mark(extract)
		}
	case *ssa.TypeAssert:
		if extract.Index == 0 && g.origins[tuple.X] {
			g.mark(extract)
		}
	case *ssa.Lookup:
		if extract.Index == 0 && g.origins[tuple.X] {
			g.mark(extract)
		}
	}
}
