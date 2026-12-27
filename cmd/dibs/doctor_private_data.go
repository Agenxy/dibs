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
	"github.com/agenxy/dibs/internal/boardconfig"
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
	roots := []privateAuditRoot{}
	for _, path := range explicit {
		roots = append(roots, privateAuditRoot{path: path})
	}
	if home, err := os.UserHomeDir(); err == nil {
		roots = append(roots, privateAuditRoot{filepath.Join(home, ".dibs"), true})
		joined, _ := filepath.Glob(filepath.Join(home, ".dibs-*"))
		for _, path := range joined {
			roots = append(roots, privateAuditRoot{path, true})
		}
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
	if cfg, err := boardconfig.Load(dir); err == nil && cfg.TLSKey != "" {
		roots = append(roots, privateAuditRoot{path: cfg.TLSKey})
	}
	return append(roots, privateAuditRoot{dir, true})
}

const privateAuditLimit = 4096

func (d *diagnosis) auditPrivateData(dir string) {
	if !localtransport.Supported() {
		return
	}
	d.auditServiceLogSizes(dir)
	seen := map[string]bool{}
	count := 0
	incomplete := false
	before := d.probs
	findings := privateFindings{}
	programs := 0
	for _, root := range privateDataRoots(dir, d.privatePaths) {
		if seen[root.path] {
			continue
		}
		if _, err := os.Lstat(root.path); errors.Is(err, os.ErrNotExist) {
			if containsPrivatePath(d.privatePaths, root.path) {
				findings.add("problem", filepath.Dir(root.path), "missing private path", root.path)
			}
			continue
		}
		if count >= privateAuditLimit {
			incomplete = true
			break
		}
		incomplete = d.walkPrivateRoot(root, seen, &count, &programs, findings) || incomplete
	}
	findings.report(d)
	if programs > 0 {
		d.note(fmt.Sprintf("retained program copies: %d owned real top-level directories protected by private parents; "+
			"contents are software, not private-state audit entries", programs))
	}
	if incomplete {
		d.bad("private Dibs data audit INCOMPLETE", "4096-entry budget exhausted; "+
			"use --private-path for focused backup/credential checks and audit the rest separately")
	} else if d.probs == before {
		d.ok(fmt.Sprintf("private Dibs data: %d metadata entries checked; no private-state exposure found; "+
			"program copies/operator artifacts summarized separately; "+
			"custom backup/monitor paths require --private-path", count))
	}
}

func (d *diagnosis) walkPrivateRoot(
	root privateAuditRoot, seen map[string]bool, count, programs *int, findings privateFindings,
) bool {
	incomplete := false
	// WalkDir never follows symlinks. All checks inspect metadata/ACLs only;
	// no credential, backup or log contents are read and no mode is changed.
	_ = filepath.WalkDir(root.path, func(path string, entry fs.DirEntry, walkErr error) error {
		if seen[path] {
			if entry != nil && entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		seen[path] = true
		if root.profile && filepath.Dir(path) == root.path && entry != nil &&
			boardbackup.IsSoftwareRollback(entry.Name()) {
			// Check the boundary, not every executable's intentionally public
			// mode. Never follow a link or apply this exception to external backups.
			info, err := entry.Info()
			if walkErr != nil || err != nil || !localtransport.OwnedDirectory(info) ||
				localtransport.CheckDirectoryBoundary(root.path) != nil {
				findings.add("problem", root.path, "unsafe retained-program boundary", path)
			} else {
				*programs++
			}
			if entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if *count >= privateAuditLimit {
			incomplete = true
			return fs.SkipAll
		}
		*count++
		d.auditPrivateEntry(root, path, entry, walkErr, findings)
		return nil
	})
	return incomplete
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
	root privateAuditRoot, path string, entry fs.DirEntry, walkErr error, findings privateFindings,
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
		d.note("private service fallback log: " + path)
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
	if slices.Contains(privatelog.ServiceLogNames(), name) || slices.Contains(privatelog.BridgeLogNames(), name) {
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

type privateFindings map[privateFindingKey]*privateFinding

func (all privateFindings) add(level, folder, cause, path string) {
	key := privateFindingKey{level, folder, cause}
	f := all[key]
	if f == nil {
		f = &privateFinding{}
		all[key] = f
	}
	f.count++
	if len(f.examples) < privateFindingSampleLimit {
		f.examples = append(f.examples, path)
	}
}

func (all privateFindings) report(d *diagnosis) {
	keys := make([]privateFindingKey, 0, len(all))
	for key := range all {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := keys[i], keys[j]
		return a.folder < b.folder || a.folder == b.folder && a.cause < b.cause
	})
	for _, key := range keys {
		f := all[key]
		what := fmt.Sprintf("private Dibs data: %s in %s (%d objects); examples: %s",
			key.cause, key.folder, f.count, strings.Join(f.examples, ", "))
		if remaining := f.count - len(f.examples); remaining > 0 {
			what += fmt.Sprintf(" (+%d more)", remaining)
		}
		fix := "Inspect ownership, links and ACLs; private directories require 0700, regular files 0600, " +
			"and service logs one link. This read-only audit changes nothing; never repair through a link or strip ACLs blindly."
		if key.level == "warning" {
			d.warn(what, "Operator-retained configuration, not active Dibs state. "+
				"Review whether to keep it; no automatic repair.")
		} else {
			d.bad(what, fix)
		}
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
