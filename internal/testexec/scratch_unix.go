// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build unix

package testexec

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
)

func ownsScratch(_ string, info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(stat.Uid) == os.Geteuid()
}

func removeScratch(base *os.Root, name string) error {
	err := base.RemoveAll(name)
	if err == nil || runtime.GOOS != "darwin" || !errors.Is(err, os.ErrPermission) {
		return err
	}

	// A killed Darwin test can leave its deny-delete ACL installed. Only
	// the explicitly named fixture gets repaired, even inside our old parent.
	dir, openErr := base.OpenRoot(name)
	if openErr != nil {
		return errors.Join(err, openErr)
	}
	defer func() { _ = dir.Close() }()
	entries, readErr := fs.ReadDir(dir.FS(), ".")
	if readErr != nil {
		return errors.Join(err, readErr)
	}
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), "deny-delete-") {
			continue
		}
		info, statErr := dir.Lstat(entry.Name())
		if statErr != nil || !info.IsDir() || !ownsScratch("", info) {
			continue
		}
		fixture := filepath.Join(dir.Name(), entry.Name())
		// #nosec G204 -- only the exact owner-checked deny-delete fixture, with a literal utility and ACL.
		if out, aclErr := exec.Command("/bin/chmod", "-a", "everyone deny delete", fixture).CombinedOutput(); aclErr != nil {
			return errors.Join(err, fmt.Errorf("restore killed test's ACL: %w: %s", aclErr, out))
		}
	}
	return base.RemoveAll(name)
}
