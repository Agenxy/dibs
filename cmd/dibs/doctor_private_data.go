// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/agenxy/dibs/internal/boardbackup"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/paths"
	"github.com/agenxy/dibs/internal/privatelog"
)

type doctorPrivatePaths []string

func (p *doctorPrivatePaths) String() string { return strings.Join(*p, ",") }
func (p *doctorPrivatePaths) Set(path string) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return errors.New("private path must be a canonical absolute path")
	}
	*p = append(*p, path)
	return nil
}

// Scope is Dibs-owned private state, never a recursive scan of HOME, a
// checkout, an installed application or another harness's configuration.
type privateAuditRoot struct {
	path    string
	profile bool
}

func privateDataRoots(dir string, explicit []string) []privateAuditRoot {
	// The active board cannot be starved by retained copies in another profile.
	// An explicit root keeps its stricter (non-profile) contract even here.
	roots := []privateAuditRoot{{dir, !containsPrivatePath(explicit, dir)}}
	for _, path := range explicit {
		roots = append(roots, privateAuditRoot{path: path})
	}
	if home, err := os.UserHomeDir(); err == nil {
		roots = append(roots, privateAuditRoot{filepath.Join(home, ".dibs"), true})
		for _, name := range []string{"org.agenxy.dibs.plist", "org.agenxy.dibs-bridge-" + bridgeUnitSlug(dir) + ".plist"} {
			unit := filepath.Join(home, "Library", "LaunchAgents", name)
			roots = append(roots, privateAuditRoot{path: unit}, privateAuditRoot{path: unit + ".replaced"})
		}
	}
	if pin, err := paths.ServiceConfigPath(); err == nil {
		roots = append(roots, privateAuditRoot{path: filepath.Dir(pin)})
	}
	if cwd, err := os.Getwd(); err == nil {
		state := paths.ProjectStateDir(cwd)
		for _, name := range []string{"nonce", "token"} {
			if _, err := os.Lstat(filepath.Join(state, name)); err == nil {
				roots = append(roots, privateAuditRoot{path: state})
				break
			}
		}
	}
	return roots
}

func (d *diagnosis) auditPrivateData(dir string) {
	d.auditPrivateDataWithBudget(dir, defaultPrivateAuditBudget())
}

func (d *diagnosis) auditPrivateDataWithBudget(dir string, budget privateAuditBudget) {
	if !localtransport.Supported() {
		return
	}
	d.auditServiceLogSizes(dir)
	before := d.probs
	a := newPrivateAudit(d, budget)
	key, err := privateAuditTLSKey(dir)
	if err != nil {
		d.bad("private Dibs audit configuration unavailable: "+filepath.Join(dir, "dibs.toml"),
			err.Error()+"; external TLS key NOT checked. Inspect this configuration's metadata and syntax, "+
				"then rerun doctor; the remaining metadata audit continues. No private data contents were read.")
		a.incomplete = true
	}
	a.run(dir, key)
	a.findings.report(d)
	a.reportCoverage()
	if a.programs > 0 {
		d.detailNote(fmt.Sprintf("retained program copies: %d owned real top-level directories "+
			"protected by private parents; "+
			"contents are software, not private-state audit entries", a.programs))
	}
	if a.incomplete {
		d.privateAuditIncomplete = true
		d.bad("private Dibs data audit INCOMPLETE", a.incompleteHint())
	} else if d.probs == before {
		d.ok(fmt.Sprintf("private Dibs data: %d metadata entries checked; no private-state exposure found; "+
			"program copies/operator artifacts summarized separately; "+
			"custom backup/monitor paths require --private-path", a.checked))
	}
}

func containsPrivatePath(all []string, path string) bool {
	for _, v := range all {
		if v == path {
			return true
		}
	}
	return false
}

func (d *diagnosis) auditPrivateEntry(
	root privateAuditRoot, path string, entry fs.DirEntry, walkErr error, findings *privateFindings,
) {
	folder := privateFindingFolder(root.path, path, entry)
	if walkErr != nil {
		findings.add("problem", folder, "cannot inspect private data", path)
		return
	}
	if root.profile && filepath.Dir(path) == root.path && boardbackup.IsOperatorArtifact(entry.Name()) {
		info, err := entry.Info()
		if err == nil && localtransport.OwnedRegularFile(info) {
			findings.add("warning", folder, "operator-retained configuration copy", path)
			return
		}
	}
	// Runtime IPC is separately checked by the authenticated transport. It is
	// not a regular stored file and must not be opened as a credential here.
	if entry.Type()&os.ModeSocket != 0 && entry.Name() == "dibd.sock" {
		return
	}
	err := d.checkPrivateEntry(root, path, entry)
	if err != nil {
		if d.willTightenSelectedIPC(root, path, entry) {
			return
		}
		findings.add("problem", folder, privateFindingCause(entry, err), path)
	} else if strings.Contains(entry.Name(), ".fallback-") && isPrivateServiceLog(entry.Name()) {
		findings.add("note", folder, "private service fallback log", path)
	}
}

func (d *diagnosis) checkPrivateEntry(root privateAuditRoot, path string, entry fs.DirEntry) error {
	switch {
	case root.profile && path == filepath.Join(root.path, "dibs.toml"):
		needsTightening, err := localtransport.InspectProfileConfig(root.path)
		if needsTightening {
			d.warn("profile configuration has non-owner permission bits: "+path,
				"run chmod 600 "+shellArg(path))
		}
		return err
	case isPrivateServiceLog(entry.Name()):
		return localtransport.PrivateLog(path)
	case entry.IsDir():
		return localtransport.CheckDir(path, false)
	default:
		return localtransport.PrivateFile(path, false)
	}
}

// IPC preflight reports the selected root's verified cutover plan as a
// warning. The audit still checks every object inside that root.
func (d *diagnosis) willTightenSelectedIPC(root privateAuditRoot, path string, entry fs.DirEntry) bool {
	if !d.ipcPreflight || !root.profile || path != d.dataDir || !entry.IsDir() {
		return false
	}
	status, err := localtransport.InspectDirectory(path)
	return err == nil && status.WillTighten
}

func isPrivateServiceLog(name string) bool {
	if name == privatelog.RotationLockName || name == privatelog.BridgeLogName+".lock" {
		return true // same private, one-link metadata contract, not log contents
	}
	if slices.Contains(privatelog.ManagedLogNames(), name) {
		return true
	}
	return name == "backup.log" ||
		(strings.HasSuffix(name, ".log") && (strings.HasPrefix(name, "dibd.fallback-") ||
			strings.HasPrefix(name, "host-bridge.fallback-") || strings.HasPrefix(name, "backup.fallback-")))
}

type privateFindingKey struct{ level, folder, cause string }

type privateFinding struct {
	count    int
	examples []string
}

const privateFindingSampleLimit = 8

type privateFindings struct {
	groups          map[privateFindingKey]*privateFinding
	omittedProblems int
	omittedWarnings int
	omittedNotes    int
}

const privateFindingGroupLimit = 128

func (all *privateFindings) add(level, folder, cause, path string) {
	if all.groups == nil {
		all.groups = make(map[privateFindingKey]*privateFinding)
	}
	key := privateFindingKey{level, folder, cause}
	f := all.groups[key]
	if f == nil {
		if len(all.groups) >= privateFindingGroupLimit {
			switch level {
			case "warning":
				all.omittedWarnings++
			case "note":
				all.omittedNotes++
			default:
				all.omittedProblems++
			}
			return
		}
		f = &privateFinding{}
		all.groups[key] = f
	}
	f.count++
	if len(f.examples) < privateFindingSampleLimit {
		f.examples = append(f.examples, path)
	}
}

func (all *privateFindings) report(d *diagnosis) {
	keys := make([]privateFindingKey, 0, len(all.groups))
	for key := range all.groups {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := keys[i], keys[j]
		return a.folder < b.folder || a.folder == b.folder && a.cause < b.cause
	})
	for _, key := range keys {
		f := all.groups[key]
		what := fmt.Sprintf("private Dibs data: %s in %s (%d objects); examples: %s",
			key.cause, key.folder, f.count, strings.Join(f.examples, ", "))
		if remaining := f.count - len(f.examples); remaining > 0 {
			what += fmt.Sprintf(" (+%d more)", remaining)
		}
		fix := "Inspect ownership, links and ACLs; private directories require 0700, regular files 0600, " +
			"and service logs one link. This read-only audit changes nothing; never repair through a link or strip ACLs blindly."
		switch key.level {
		case "note":
			d.note(what)
		case "warning":
			d.warn(what, "Operator-retained configuration, not active Dibs state. "+
				"Review whether to keep it; no automatic repair.")
		default:
			d.bad(what, fix)
		}
	}
	if all.omittedProblems > 0 {
		d.bad(fmt.Sprintf("private Dibs data: %d additional unsafe objects outside the %d displayed finding groups",
			all.omittedProblems, privateFindingGroupLimit), "The scan still checked their metadata; "+
			"use --private-path on individual folders for their detailed findings. No files were changed.")
	}
	if all.omittedWarnings > 0 || all.omittedNotes > 0 {
		d.warn(fmt.Sprintf("private Dibs data: %d additional operator-artifact warnings and %d fallback-log notes",
			all.omittedWarnings, all.omittedNotes), "Detail is bounded; inspect individual folders with --private-path.")
	}
}

func privateFindingFolder(root, path string, entry fs.DirEntry) string {
	if path == root {
		if entry != nil && entry.IsDir() {
			return root
		}
		return filepath.Dir(path)
	}
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return root
	}
	first, _, nested := strings.Cut(rel, string(filepath.Separator))
	if nested || entry != nil && entry.IsDir() {
		return filepath.Join(root, first)
	}
	return root
}

func privateFindingCause(entry fs.DirEntry, err error) string {
	if errors.Is(err, fs.ErrPermission) {
		return "cannot inspect access"
	}
	if strings.Contains(err.Error(), "ACL") {
		return "unsafe or unverified ACL"
	}
	if entry.Type()&os.ModeSymlink != 0 {
		return "unsafe link"
	}
	info, statErr := entry.Info()
	if statErr != nil {
		return "cannot inspect object metadata"
	}
	if entry.IsDir() {
		if !localtransport.OwnedDirectory(info) {
			return "foreign directory owner"
		}
		if info.Mode().Perm() != 0o700 {
			return "non-private directory mode"
		}
	} else {
		if !localtransport.OwnedRegularFile(info) {
			return "unsafe file owner/type"
		}
		if info.Mode().Perm()&0o077 != 0 {
			return "non-private file mode"
		}
	}
	if strings.Contains(err.Error(), "one link") {
		return "unsafe hard link count (expected one link)"
	}
	return "exposed or unsafe private object"
}
