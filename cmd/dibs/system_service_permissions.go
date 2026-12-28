// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/procexec"
)

var systemACLCheck = checkSystemACL

func checkSystemACL(path string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if runtime.GOOS == "linux" {
		out, err := procexec.Command(ctx, "/usr/bin/getfacl",
			"--absolute-names", "--omit-header", "--no-effective", "--", path).Output()
		if err != nil {
			return fmt.Errorf("POSIX ACL not checked: %w; install getfacl or have the administrator inspect the exact path", err)
		}
		for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			if !strings.HasPrefix(line, "user::") && !strings.HasPrefix(line, "group::") && !strings.HasPrefix(line, "other::") {
				return errors.New("extended/default POSIX ACL not checked; administrator review required")
			}
		}
		return nil
	}
	out, err := procexec.Command(ctx, "/bin/ls", "-lde", path).Output()
	if err != nil {
		return fmt.Errorf("ACL not checked: %w", err)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != 1 || len(strings.Fields(lines[0])) < 3 {
		return errors.New("ACL not checked: extra ACL entries or unrecognized ls output; administrator review required")
	}
	mode := strings.Fields(lines[0])[0]
	if strings.Contains(mode, "+") {
		return errors.New("ACL not checked: extended ACL requires administrator review")
	}
	return nil
}

// A replacement can enter through ANY ancestor, not only the program inode.
// Do not follow an alias and then silently forget the original path's parents.
func systemProgramProtection(path string, who systemServiceIdentity) error {
	for current := path; ; current = filepath.Dir(current) {
		info, err := os.Lstat(current)
		if err != nil {
			return fmt.Errorf("%s not checked: %w", current, err)
		}
		uid, gid, known := systemFileIDs(info)
		if !known || info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%s owner or symlink protection not checked", current)
		}
		if current == path && !info.IsDir() && (!info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0) {
			return fmt.Errorf("%s is not a regular executable", current)
		}
		if uid != 0 || systemWritable(info.Mode(), uid, gid, who) {
			return fmt.Errorf("%s is not root-controlled and protected against the service account", current)
		}
		if err := systemACLCheck(current); err != nil {
			return fmt.Errorf("%s: %w", current, err)
		}
		if current == filepath.Dir(current) {
			return nil
		}
	}
}

func systemWritable(mode os.FileMode, uid, gid uint32, who systemServiceIdentity) bool {
	if who.uid == "0" || (who.uid == strconv.FormatUint(uint64(uid), 10) && mode&0o200 != 0) {
		return true
	}
	group := strconv.FormatUint(uint64(gid), 10)
	return mode&0o002 != 0 || (mode&0o020 != 0 && (who.gid == group || slices.Contains(who.groups, group)))
}

func systemPrivatePath(path string, who systemServiceIdentity, directory bool) error {
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("not checked: %w", err)
	}
	uid, _, known := systemFileIDs(info)
	if !known {
		return errors.New("owner not checked")
	}
	want := os.FileMode(0o600)
	if directory {
		want = 0o700
	}
	if strconv.FormatUint(uint64(uid), 10) != who.uid || info.Mode().Perm() != want ||
		info.Mode()&os.ModeSymlink != 0 || info.IsDir() != directory || (!directory && !info.Mode().IsRegular()) {
		return errors.New("must be service-owned, private (0700 directory or 0600 regular file), without a symlink")
	}
	if err := systemNoAliasParents(path); err != nil {
		return err
	}
	return systemACLCheck(path)
}

func systemNoAliasParents(path string) error {
	for parent := filepath.Dir(path); ; parent = filepath.Dir(parent) {
		ancestor, err := os.Lstat(parent)
		if err != nil {
			return fmt.Errorf("parent not checked: %w", err)
		}
		if ancestor.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("parent alias not checked: %s; use the canonical reviewed path", parent)
		}
		if parent == filepath.Dir(parent) {
			break
		}
	}
	return nil
}

func systemLogProtection(path string, who systemServiceIdentity) error {
	if err := systemProgramProtection(path, who); err != nil {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	_, gid, _ := systemFileIDs(info)
	if !info.IsDir() || info.Mode().Perm() != 0o750 || strconv.FormatUint(uint64(gid), 10) != who.gid {
		return errors.New("log parent must be root-owned 0750 with the dedicated service group, without public access")
	}
	return nil
}
