// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"crypto/sha256"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// The documented ADMIN procedure copies everything while stopped. This is a
// fixture for that procedure, not a privileged product capture command.
func systemStoppedCopy(t *testing.T, source, dest string) {
	t.Helper()
	if _, err := os.Lstat(dest); !os.IsNotExist(err) {
		t.Fatal("copy destination is not new:", err)
	}
	err := filepath.WalkDir(source, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dest, rel)
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return os.Mkdir(target, info.Mode().Perm())
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("fixture refuses unexpected non-regular entry: %s", rel)
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, body, info.Mode().Perm())
	})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(systemStoppedManifest(t, source), systemStoppedManifest(t, dest)) {
		t.Fatal("stopped-copy SHA256, modes or complete entry inventory mismatch")
	}
}

func systemStoppedManifest(t *testing.T, root string) map[string]string {
	t.Helper()
	r := map[string]string{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if entry.IsDir() {
			r[rel] = fmt.Sprint(info.Mode())
			return nil
		}
		if !info.Mode().IsRegular() {
			// A before/after READ-ONLY preflight comparison can include the
			// live runtime socket's type. The stopped-copy helper above still
			// refuses copying any unexpected special file.
			r[rel] = fmt.Sprint(info.Mode())
			return nil
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		r[rel] = fmt.Sprintf("%s %x", info.Mode(), sha256.Sum256(body))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return r
}
