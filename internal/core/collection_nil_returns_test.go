// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"strings"

	"golang.org/x/tools/go/ssa"
)

type collectionReturn struct {
	fn    *ssa.Function
	index int
	path  string
}

// A returned aggregate carries individual fields, not a blanket taint. Its
// unrelated event slice must keep nil meaning across a helper boundary too.
func (g *collectionGuard) recordReturnedFields(fn *ssa.Function, index int, result ssa.Value) {
	source := collectionAddress(result)
	for address := range g.memory {
		if address.base != source.base || address.path != source.path && !strings.HasPrefix(address.path, source.path+".") {
			continue
		}
		returned := collectionReturn{fn, index, strings.TrimPrefix(address.path, source.path)}
		if !g.returnedFields[returned] {
			g.returnedFields[returned] = true
			g.changed = true
		}
	}
}

func (g *collectionGuard) copyReturnedFields(fn *ssa.Function, index int, result ssa.Value) {
	if result == nil {
		return
	}
	target := collectionAddress(result)
	for returned := range g.returnedFields {
		if returned.fn != fn || returned.index != index {
			continue
		}
		address := collectionLocation{target.base, target.path + returned.path}
		if !g.memory[address] {
			g.memory[address] = true
			g.changed = true
		}
	}
}
