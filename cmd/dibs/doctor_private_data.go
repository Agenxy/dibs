// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/agenxy/dibs/internal/boardconfig"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/paths"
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
func privateDataRoots(dir string, explicit []string) []string {
	roots := append([]string{}, explicit...)
	if home, err := os.UserHomeDir(); err == nil {
		roots = append(roots, filepath.Join(home, ".dibs"))
		joined, _ := filepath.Glob(filepath.Join(home, ".dibs-*"))
		roots = append(roots, joined...)
		for _, name := range []string{"org.agenxy.dibs.plist", "org.agenxy.dibs-bridge-" + bridgeUnitSlug(dir) + ".plist"} {
			unit := filepath.Join(home, "Library", "LaunchAgents", name)
			roots = append(roots, unit, unit+".replaced")
		}
	}
	if pin, err := paths.ServiceConfigPath(); err == nil {
		roots = append(roots, filepath.Dir(pin))
	}
	if cwd, err := os.Getwd(); err == nil {
		state := paths.ProjectStateDir(cwd)
		for _, name := range []string{"nonce", "token"} {
			if _, err := os.Lstat(filepath.Join(state, name)); err == nil {
				roots = append(roots, state)
				break
			}
		}
	}
	if cfg, err := boardconfig.Load(dir); err == nil && cfg.TLSKey != "" {
		roots = append(roots, cfg.TLSKey)
	}
	return append(roots, dir)
}

const privateAuditLimit = 4096

func (d *diagnosis) auditPrivateData(dir string) {
	if !localtransport.Supported() {
		return
	}
	seen := map[string]bool{}
	count := 0
	incomplete := false
	before := d.probs
	for _, root := range privateDataRoots(dir, d.privatePaths) {
		if seen[root] {
			continue
		}
		if _, err := os.Lstat(root); errors.Is(err, os.ErrNotExist) {
			if containsPrivatePath(d.privatePaths, root) {
				d.bad("private Dibs data missing: "+root, "select the existing private Dibs path; a skipped check is not proof")
			}
			continue
		}
		if count >= privateAuditLimit {
			incomplete = true
			break
		}
		incomplete = d.walkPrivateRoot(root, seen, &count) || incomplete
	}
	if incomplete {
		d.bad("private Dibs data audit INCOMPLETE", "4096-entry budget exhausted; "+
			"use --private-path for focused backup/credential checks and audit the rest separately")
	} else if d.probs == before {
		d.ok(fmt.Sprintf("private Dibs data: %d metadata entries owner-only; "+
			"custom backup/monitor paths require --private-path", count))
	}
}

func (d *diagnosis) walkPrivateRoot(root string, seen map[string]bool, count *int) bool {
	incomplete := false
	// WalkDir never follows symlinks. All checks inspect metadata/ACLs only;
	// no credential, backup or log contents are read and no mode is changed.
	_ = filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if seen[path] {
			if entry != nil && entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		seen[path] = true
		if *count >= privateAuditLimit {
			incomplete = true
			return fs.SkipAll
		}
		*count++
		d.auditPrivateEntry(path, entry, walkErr)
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

func (d *diagnosis) auditPrivateEntry(path string, entry fs.DirEntry, walkErr error) {
	if walkErr != nil {
		d.bad("private Dibs data cannot be inspected: "+path,
			"review ownership and ACLs; an unreadable check is not a private-file receipt")
		return
	}
	// Runtime IPC is separately checked by the authenticated transport. It is
	// not a regular stored file and must not be opened as a credential here.
	if entry.Type()&os.ModeSocket != 0 && entry.Name() == "dibd.sock" {
		return
	}
	err := localtransport.PrivateFile(path, false)
	if isPrivateServiceLog(entry.Name()) {
		err = localtransport.PrivateLog(path)
	} else if entry.IsDir() {
		err = localtransport.CheckDir(path, false)
	}
	if err != nil {
		d.bad("private Dibs data is exposed or unsafe: "+path,
			"inspect this object's owner, links and ACLs; private directories require 0700 and regular files 0600. "+
				"This audit changes no modes or ACLs; do not chmod/chown through a link or strip ACLs without review. "+err.Error())
	} else if strings.Contains(entry.Name(), ".fallback-") && isPrivateServiceLog(entry.Name()) {
		d.note("private service fallback log: " + path)
	}
}

func isPrivateServiceLog(name string) bool {
	return name == "dibd.log" || name == "host-bridge.log" ||
		(strings.HasSuffix(name, ".log") && (strings.HasPrefix(name, "dibd.fallback-") ||
			strings.HasPrefix(name, "host-bridge.fallback-")))
}
