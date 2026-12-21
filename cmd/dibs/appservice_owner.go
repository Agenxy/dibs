// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/agenxy/dibs/internal/paths"
)

var errAppServiceNotOwner = errors.New("this app is not the explicitly selected service owner")

type serviceOwner struct {
	Version int    `json:"version"`
	App     string `json:"app"`
}

func serviceOwnerFile() (string, error) {
	file, err := paths.ServiceConfigPath()
	return filepath.Join(filepath.Dir(file), "service-owner.json"), err
}

// This is our explicit installation choice, never a BTM/LaunchServices lookup:
// merely asking those systems about a different copy can change their owner.
func readServiceOwner() (string, error) {
	file, err := serviceOwnerFile()
	if err != nil {
		return "", err
	}
	info, err := os.Lstat(file)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 || info.Size() > 64<<10 {
		return "", errors.New("service owner must be a private regular file, at most 64 KiB; " +
			"run dibs configure --service to select its installed app")
	}
	// #nosec G304 -- fixed service-owner receipt beside this OS user's service config.
	body, err := os.ReadFile(file)
	if err != nil {
		return "", err
	}
	var owner serviceOwner
	if err := json.Unmarshal(body, &owner); err != nil {
		return "", fmt.Errorf("read service owner: %w; run dibs configure --service", err)
	}
	if owner.Version != 1 || !filepath.IsAbs(owner.App) {
		return "", errors.New("invalid service owner; run dibs configure --service to select its installed app")
	}
	return owner.App, nil
}

// Only explicit configure/upgrade cutover writes this receipt. Read-only
// commands never adopt an app, including on pre-receipt installations.
func selectServiceOwner(app string) error {
	canonical, err := filepath.EvalSymlinks(app)
	if err != nil {
		return err
	}
	canonical, err = filepath.Abs(canonical)
	if err != nil {
		return err
	}
	body, err := json.Marshal(serviceOwner{Version: 1, App: canonical})
	if err != nil {
		return err
	}
	file, err := serviceOwnerFile()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(file), ".service-owner-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	_, writeErr := f.Write(body)
	if writeErr == nil {
		writeErr = f.Sync()
	}
	closeErr := f.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		return err
	}
	return os.Rename(f.Name(), file)
}

func requireServiceOwner(app string) error {
	owner, err := readServiceOwner()
	if err != nil {
		// A read cannot authorize a native call from malformed/unreadable
		// intent. Explicit configure can replace it after payload preflight.
		return fmt.Errorf("%w: %w", errAppServiceNotOwner, err)
	}
	canonical, err := filepath.EvalSymlinks(app)
	if err != nil {
		return err
	}
	if owner == "" || canonical != owner {
		return fmt.Errorf("%w (selected app: %q); run dibs configure --service from the intended installed copy; "+
			"no ServiceManagement call was made", errAppServiceNotOwner, owner)
	}
	return nil
}

// Removal is explicit authority, but cannot steal an existing other install's
// service after stopping its board. Decide/adopt before any process mutation.
func selectRemovalOwner(app string) error {
	owner, err := readServiceOwner()
	if err != nil {
		return err
	}
	canonical, err := filepath.EvalSymlinks(app)
	if err != nil {
		return err
	}
	if owner != "" && owner != canonical {
		if _, err := os.Stat(owner); err == nil {
			return fmt.Errorf("another installed copy owns this service: %s; use that copy to remove it, "+
				"or explicitly configure the intended copy first; the board was left running", owner)
		} else if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("cannot inspect the selected owner %s: %w; the board was left running", owner, err)
		}
	}
	return selectServiceOwner(app)
}

func clearServiceOwner(app string) error {
	if err := requireServiceOwner(app); err != nil {
		return err
	}
	file, err := serviceOwnerFile()
	if err != nil {
		return err
	}
	return os.Remove(file)
}
