// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/boardbackup"
	"github.com/agenxy/dibs/internal/localtransport"
)

const (
	privateAuditBatch = 64
	privateAuditDepth = 64
	privateAuditRoots = 256
)

// These are work/time guards, not a limit on a directory's materialized listing.
// Clock checks are cooperative between metadata operations: a blocked filesystem
// syscall cannot be preempted. No subprocess or abandoned scanning goroutine.
type privateAuditBudget struct {
	entries    int
	duration   time.Duration
	now        func() time.Time
	beforeOpen func(string)
}

func defaultPrivateAuditBudget() privateAuditBudget {
	return privateAuditBudget{entries: 1_000_000, duration: 30 * time.Second, now: time.Now}
}

type privateAuditScope struct {
	root                                       privateAuditRoot
	info                                       os.FileInfo
	checked, programs                          int
	started, privateDone, programsDone, absent bool
}

type privateAudit struct {
	d                       *diagnosis
	budget                  privateAuditBudget
	deadline                time.Time
	roots                   []*privateAuditScope
	findings                *privateFindings
	work, checked, programs int
	incomplete              bool
	stop                    string
	stack, frontier         []string
	discoveryDone           bool
	discoveryEntries        int
}

func newPrivateAudit(d *diagnosis, budget privateAuditBudget) *privateAudit {
	return &privateAudit{d: d, budget: budget, deadline: budget.now().Add(budget.duration), findings: &privateFindings{}}
}

func (a *privateAudit) run(dir, key string) {
	roots := privateDataRoots(dir, a.d.privatePaths)
	if key != "" {
		roots = append(roots, privateAuditRoot{path: key})
	}
	for _, root := range roots {
		if !a.addRoot(root) {
			break
		}
	}
	for _, scope := range a.roots {
		if a.stop != "" {
			break
		}
		a.scanScope(scope)
	}
	if a.stop == "" {
		a.discoverProfiles()
	}
	// Second pass: retained program directories get exactly the old boundary
	// check, after ALL current private state. Never audit their software contents.
	for _, scope := range a.roots {
		if a.stop != "" {
			break
		}
		if scope.privateDone && scope.root.profile && scope.info != nil && scope.info.IsDir() {
			before := a.programs
			scope.programsDone = a.walkDirectory(scope, nil, scope.root.path, scope.info, true)
			scope.programs = a.programs - before
		}
	}
}

func (a *privateAudit) addRoot(root privateAuditRoot) bool {
	for _, scope := range a.roots {
		if scope.root.path == root.path {
			return true
		}
	}
	if len(a.roots) >= privateAuditRoots {
		a.halt("256-root inventory limit; further roots have not been inventoried", root.path)
		return false
	}
	a.roots = append(a.roots, &privateAuditScope{root: root, programsDone: !root.profile})
	return true
}

func (a *privateAudit) scanScope(scope *privateAuditScope) {
	scope.started = true
	if !a.take(scope.root.path) {
		return
	}
	info, err := os.Lstat(scope.root.path)
	if errors.Is(err, os.ErrNotExist) && !containsPrivatePath(a.d.privatePaths, scope.root.path) {
		scope.absent, scope.privateDone, scope.programsDone = true, true, true
		return
	}
	scope.info = info
	before := a.checked
	scope.privateDone = a.inspect(scope, nil, scope.root.path, info, err)
	scope.checked = a.checked - before
	if info == nil || !info.IsDir() {
		scope.programsDone = true
	}
}

func (a *privateAudit) inspect(
	scope *privateAuditScope, parent *os.File, path string, info os.FileInfo, err error,
) bool {
	a.checked++
	var entry fs.DirEntry
	if info != nil {
		entry = fs.FileInfoToDirEntry(info)
	}
	a.d.auditPrivateEntry(scope.root, path, entry, err, a.findings)
	if err != nil {
		a.incomplete = true
		return false
	}
	if !info.IsDir() {
		return true
	} // Includes links; their targets are NEVER opened.
	return a.walkDirectory(scope, parent, path, info, false)
}

func (a *privateAudit) walkDirectory(
	scope *privateAuditScope, parent *os.File, path string, info os.FileInfo, programsOnly bool,
) bool {
	if len(a.stack) >= privateAuditDepth {
		a.halt("64-directory depth limit", path)
		return false
	}
	if a.budget.beforeOpen != nil {
		a.budget.beforeOpen(path)
	}
	f, err := openPrivateAuditDirectory(parent, path, info)
	if err != nil {
		a.findings.add("problem", privateFindingFolder(scope.root.path, path, fs.FileInfoToDirEntry(info)),
			"cannot enumerate private directory", path)
		a.incomplete = true
		return false
	}
	defer func() { _ = f.Close() }()
	a.stack = append(a.stack, path)
	defer func() { a.stack = a.stack[:len(a.stack)-1] }()
	complete := true
	for a.stop == "" {
		if !a.withinTime(path) {
			return false
		}
		names, readErr := f.Readdirnames(privateAuditBatch)
		if !a.inspectBatch(scope, f, path, names, programsOnly) {
			complete = false
		}
		if a.stop != "" {
			return false
		}
		if errors.Is(readErr, io.EOF) {
			return complete
		}
		if readErr != nil {
			a.findings.add("problem", scope.root.path, "cannot finish directory enumeration", path)
			a.incomplete = true
			return false
		}
	}
	return false
}

func (a *privateAudit) inspectBatch(
	scope *privateAuditScope, parent *os.File, path string, names []string, programsOnly bool,
) bool {
	complete := true
	for _, name := range names {
		child := filepath.Join(path, name)
		if !a.take(child) {
			return false
		}
		program := scope.root.profile && path == scope.root.path && boardbackup.IsSoftwareRollback(name)
		if program != programsOnly {
			continue
		}
		childInfo, statErr := os.Lstat(child)
		if programsOnly {
			a.inspectProgram(scope.root, child, childInfo, statErr)
			if statErr != nil {
				complete = false
			}
		} else if !a.inspect(scope, parent, child, childInfo, statErr) {
			complete = false
		}
		if a.stop != "" {
			return false
		}
	}
	return complete
}

func (a *privateAudit) inspectProgram(root privateAuditRoot, path string, info os.FileInfo, err error) {
	a.checked++
	if err != nil || !localtransport.OwnedDirectory(info) || localtransport.CheckDirectoryBoundary(root.path) != nil {
		a.findings.add("problem", root.path, "unsafe retained-program boundary", path)
		if err != nil {
			a.incomplete = true
		}
		return
	}
	a.programs++
}

func (a *privateAudit) take(path string) bool {
	if a.stop != "" || !a.withinTime(path) {
		return false
	}
	if a.work >= a.budget.entries {
		a.halt(fmt.Sprintf("%d metadata/discovery work-entry limit", a.budget.entries), path)
		return false
	}
	a.work++
	return true
}

func (a *privateAudit) withinTime(path string) bool {
	if a.budget.now().Before(a.deadline) {
		return true
	}
	a.halt(fmt.Sprintf("%s cooperative metadata time budget", a.budget.duration), path)
	return false
}

func (a *privateAudit) halt(reason, next string) {
	if a.stop != "" {
		return
	}
	a.incomplete, a.stop = true, reason
	a.frontier = append(append([]string{}, a.stack...), next)
}

// Discover matching siblings in fixed batches, never Glob/ReadDir(-1). Only
// names are read from HOME; unrelated files and their contents are not audited.
func (a *privateAudit) discoverProfiles() {
	home, err := os.UserHomeDir()
	if err != nil {
		a.halt("cannot locate HOME for sibling-profile inventory", "HOME/.dibs-*")
		return
	}
	info, err := os.Lstat(home)
	if err != nil {
		a.halt("cannot inspect HOME for sibling-profile inventory", home)
		return
	}
	f, err := openPrivateAuditDirectory(nil, home, info)
	if err != nil {
		a.halt("cannot enumerate HOME for sibling-profile inventory", home)
		return
	}
	defer func() { _ = f.Close() }()
	for a.stop == "" {
		if !a.withinTime(home) {
			return
		}
		names, readErr := f.Readdirnames(privateAuditBatch)
		if !a.discoverBatch(home, names) {
			return
		}
		if errors.Is(readErr, io.EOF) {
			a.discoveryDone = true
			return
		}
		if readErr != nil {
			a.halt("cannot finish HOME sibling-profile inventory", home)
			return
		}
	}
}

func (a *privateAudit) discoverBatch(home string, names []string) bool {
	for _, name := range names {
		if !a.take(filepath.Join(home, name)) {
			return false
		}
		a.discoveryEntries++
		if !strings.HasPrefix(name, ".dibs-") {
			continue
		}
		before := len(a.roots)
		if !a.addRoot(privateAuditRoot{filepath.Join(home, name), true}) {
			return false
		}
		if len(a.roots) != before {
			a.scanScope(a.roots[len(a.roots)-1])
		}
		if a.stop != "" {
			return false
		}
	}
	return true
}

func (a *privateAudit) reportCoverage() {
	folders := 0
	for _, scope := range a.roots {
		complete := scope.privateDone && scope.programsDone
		state := "not started"
		switch {
		case scope.absent:
			state = "absent at check"
		case complete:
			state = "metadata enumeration complete (links not followed)"
		case scope.privateDone:
			state = "private metadata complete; retained-program boundaries NOT complete"
		case scope.started:
			state = "PARTIAL; unenumerated children or failed metadata remain"
		}
		what := fmt.Sprintf("private audit scope %s: %s; "+
			"%d private metadata checks, %d retained-program boundaries accepted",
			scope.root.path, state, scope.checked, scope.programs)
		if scope.absent || complete {
			a.d.detailNote(what)
		} else {
			a.d.note(what)
		}
		if complete && !scope.absent && scope.info != nil && scope.info.IsDir() {
			folders++
		}
	}
	a.d.note(fmt.Sprintf("private audit summary: %d scope folders fully checked; "+
		"%d metadata checks; %d retained program copies", folders, a.checked, a.programs))
	state := "complete"
	if !a.discoveryDone {
		state = "NOT complete; other HOME/.dibs-* roots may not have been inventoried"
	}
	what := fmt.Sprintf("private audit sibling-profile inventory: %s; %d HOME names examined (no contents)",
		state, a.discoveryEntries)
	if a.discoveryDone {
		a.d.detailNote(what)
	} else {
		a.d.note(what)
	}
}

func (a *privateAudit) incompleteHint() string {
	reason := a.stop
	if reason == "" {
		reason = "metadata or enumeration failed; see the failed paths and per-scope coverage"
	}
	frontier := ""
	if len(a.frontier) > 0 {
		frontier = "; unfinished directory chain / next uninspected entry: " + strings.Join(a.frontier, " -> ")
	}
	return fmt.Sprintf("%s after %d metadata checks and %d discovery/work entries%s. "+
		"Coverage above is not a privacy verdict on unvisited paths; their remaining count is unknown. "+
		"Inspect the failed path without following links, then rerun; "+
		"use --private-path on each unfinished folder for focused detail. No data was changed or deleted.",
		reason, a.checked, a.work, frontier)
}
