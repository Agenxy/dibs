// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/agenxy/dibs/internal/plugins"
)

func (p *codexPluginPlan) materialize(hooks map[string]string) error {
	// #nosec G703 -- generated version root under operator's Codex home
	if _, err := os.Stat(p.source); err == nil {
		return errors.Join(p.verifyFiles(filepath.Join(p.source, "plugin")),
			plugins.VerifyCodexFiles(filepath.Join(p.source, "hooks"), hooks))
	} else if !os.IsNotExist(err) {
		return err
	}
	parent := filepath.Dir(p.source)
	if err := os.MkdirAll(parent, 0o700); err != nil { // #nosec G703 -- same version-root parent
		return err
	}
	tmp, err := os.MkdirTemp(parent, ".staging-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmp) }() // #nosec G703 -- own freshly created staging directory
	if err := writePluginFiles(filepath.Join(tmp, "plugin"), p.files); err != nil {
		return err
	}
	if err := writePluginFiles(filepath.Join(tmp, "hooks"), hooks); err != nil {
		return err
	}
	marketplace := []byte(`{"name":"dibs","owner":{"name":"Agenxy"},"plugins":[` +
		`{"name":"dibs","source":"./plugin"},{"name":"dibs-hooks","source":"./hooks"}]}` + "\n")
	if err := writePluginFile(filepath.Join(tmp, ".agents", "plugins", "marketplace.json"), marketplace); err != nil {
		return err
	}
	return os.Rename(tmp, p.source) // #nosec G703 -- generated immutable version root, under operator's Codex home
}

func writePluginFiles(root string, files map[string]string) error {
	for name, body := range files {
		if !fs.ValidPath(name) {
			return fmt.Errorf("invalid embedded plugin path %q", name)
		}
		if err := writePluginFile(filepath.Join(root, filepath.FromSlash(name)), []byte(body)); err != nil {
			return err
		}
	}
	return nil
}

func writePluginFile(path string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil { // #nosec G703 -- own generated/staging root
		return err
	}
	return os.WriteFile(path, b, 0o600) // #nosec G703 -- generated files below own staging root
}

func (p *codexPluginPlan) verifyFiles(root string) error {
	return plugins.VerifyCodexFiles(root, p.files)
}

func (p *codexPluginPlan) current() bool {
	return plugins.CurrentCodexRoot(p.home, p.version, p.files) &&
		verifyCodexComponent(p.cacheBase(), p.version, p.files) == nil
}

func (p *codexPluginPlan) install(out io.Writer) error {
	if err := p.checkMarketplaceSource(); err != nil {
		return err // before current(), locks, materialization or cache mutation
	}
	hooks, hookVersion, err := plugins.CodexHookPayload()
	if err != nil {
		return err
	}
	parent := filepath.Dir(p.source)
	if err := os.MkdirAll(parent, 0o700); err != nil { // #nosec G703 -- operator's Codex plugin state directory
		return err
	}
	lockPath := filepath.Join(parent, "install.lock")
	// #nosec G304 G703 -- local installer exclusion
	lock, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("plugin installer busy or lock unavailable (%s): %w; retry %s", lockPath, err, codexPluginRepair)
	}
	_ = lock.Close()
	defer func() { _ = os.Remove(lockPath) }() // #nosec G703 -- lock this call created
	// Observe the active roots under the same lock that protects the writes.
	hookBase := plugins.CodexComponentCache(p.home, plugins.CodexHooksName)
	mcpCurrent := p.current()
	hooksDisabled, err := plugins.CodexHooksDisabled(p.home)
	if err != nil {
		return err
	}
	hooksCurrent := hooksDisabled || verifyCodexComponent(hookBase, hookVersion, hooks) == nil
	if mcpCurrent && hooksCurrent {
		// #nosec G703 -- verified repair clears own failure marker
		_ = os.Remove(filepath.Join(parent, "refresh-failed"))
		_, err := fmt.Fprintf(out, "Codex plugin already verified at %s; files unchanged. "+
			"Running chats retain their tool list. Hook approval is separate (`dibs codex-hooks`).\n", p.version)
		return err
	}
	mcpPart := codexInstallPart{plugins.CodexPluginName, p.version, p.files, mcpCurrent}
	hookPart := codexInstallPart{plugins.CodexHooksName, hookVersion, hooks, hooksCurrent}
	return p.installLocked(out, mcpPart, hookPart)
}

type codexInstallPart struct {
	name, version string
	files         map[string]string
	current       bool
}

func (p *codexPluginPlan) installLocked(out io.Writer, mcpPart, hookPart codexInstallPart) (retErr error) {
	if err := p.materialize(hookPart.files); err != nil {
		return err
	}
	receipt := plugins.ReadCodexInstallReceipt(p.home)
	receipt.Version = p.version
	upgradingUnified := !mcpPart.current && hasUnifiedCodexHooks(p.cacheBase())
	receipt.HooksMigrated = receipt.HooksMigrated || upgradingUnified
	var previousApproval []codexHook
	if upgradingUnified && !hookPart.current {
		previousApproval = p.previousHookApproval()
	}
	// Remove the unified plugin's declaration before installing the
	// companion. Roll back in reverse order to preserve the same invariant.
	for _, part := range []codexInstallPart{mcpPart, hookPart} {
		if part.current {
			continue
		}
		base := plugins.CodexComponentCache(p.home, part.name)
		rollback, cleanup, err := backupPluginRoot(base)
		if err != nil {
			return err
		}
		defer cleanup()
		defer func() {
			if retErr != nil {
				retErr = errors.Join(retErr, rollback())
			}
		}()
		if err := p.installComponent(part.name, part.version, part.files); err != nil {
			return err
		}
	}
	installed, err := installedCodexPlugin(p.home)
	if err != nil || !installed {
		return errors.New("codex did not leave dibs@dibs installed and enabled")
	}
	return p.reportInstall(out, receipt, upgradingUnified, !hookPart.current, previousApproval)
}

func (p *codexPluginPlan) reportInstall(
	out io.Writer, receipt plugins.CodexInstallReceipt, migrated, inspectHooks bool, previous []codexHook,
) error {
	parent := filepath.Dir(p.source)
	body, _ := json.Marshal(receipt)
	if err := atomicPluginReceipt(parent, body); err != nil {
		return err
	}
	_ = os.Remove(filepath.Join(parent, "refresh-failed")) // #nosec G703 -- own diagnostic marker
	_, _ = fmt.Fprintf(out, "Codex plugin verified at %s. New chats/genuine app refreshes can load it; "+
		"running chats retain their tool list. Hook approval is separate.\n", p.version)
	if inspectHooks {
		p.reportHookApproval(out, previous)
	}
	if migrated {
		_, _ = fmt.Fprintln(out, codexHookMigrationNotice)
	}
	return nil
}

func hasUnifiedCodexHooks(base string) bool {
	entries, err := os.ReadDir(base)
	if err != nil || len(entries) != 1 || !entries[0].IsDir() {
		return false
	}
	// #nosec G703 -- previous installed cache, only its root hook file.
	info, err := os.Lstat(filepath.Join(base, entries[0].Name(), "hooks.json"))
	return err == nil && info.Mode().IsRegular()
}

func (p *codexPluginPlan) installComponent(name, version string, files map[string]string) error {
	body, err := runCodexPlugin(p.bin, p.componentArgs(name))
	if err != nil {
		return fmt.Errorf("codex installer for %s failed: %w (%s); run %s",
			name, err, string(body[:min(len(body), 2048)]), codexPluginRepair)
	}
	var result struct {
		PluginID      string `json:"pluginId"`
		Version       string `json:"version"`
		InstalledPath string `json:"installedPath"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return fmt.Errorf("codex installer returned no verifiable JSON receipt: %w", err)
	}
	base := plugins.CodexComponentCache(p.home, name)
	if result.PluginID != name+"@dibs" || result.Version != version ||
		!samePluginDirectory(result.InstalledPath, filepath.Join(base, version)) {
		return errors.New("codex installer returned a different plugin identity, version or root")
	}
	return verifyCodexComponent(base, version, files)
}

func verifyCodexComponent(base, version string, files map[string]string) error {
	entries, err := os.ReadDir(base)
	if err != nil || len(entries) != 1 || entries[0].Name() != version || !entries[0].IsDir() {
		return errors.New("codex did not activate one unambiguous plugin version root")
	}
	root := filepath.Join(base, version)
	if !exactApprovalInventory(root, files) {
		return errors.New("installed Codex plugin has a different file inventory")
	}
	return plugins.VerifyCodexFiles(root, files)
}

func atomicPluginReceipt(dir string, b []byte) error {
	f, err := os.CreateTemp(dir, ".receipt-")
	if err != nil {
		return err
	}
	defer func() { _ = f.Close(); _ = os.Remove(f.Name()) }() // #nosec G703 -- own temporary receipt
	if _, err := f.Write(b); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	// #nosec G703 -- atomically publish own verified receipt
	return os.Rename(f.Name(), filepath.Join(dir, "receipt.json"))
}

// The Codex installer owns activation. Keep a byte snapshot so a success reply
// followed by failed verification cannot leave a half-written active plugin.
func backupPluginRoot(root string) (rollback func() error, cleanup func(), retErr error) {
	if err := os.MkdirAll(filepath.Dir(root), 0o700); err != nil { // #nosec G703 -- exact plugin cache parent
		return nil, nil, err
	}
	backup, err := os.MkdirTemp(filepath.Dir(root), ".dibs-backup-")
	if err != nil {
		return nil, nil, err
	}
	removeBackup := func() { _ = os.RemoveAll(backup) } // #nosec G703 -- own backup directory
	_, statErr := os.Lstat(root)                        // #nosec G703 -- Codex's exact Dibs plugin cache root
	if statErr != nil && !os.IsNotExist(statErr) {
		removeBackup()
		return nil, nil, statErr
	}
	existed := statErr == nil
	if existed {
		if err := copyPluginTree(root, filepath.Join(backup, "saved")); err != nil {
			removeBackup()
			return nil, nil, err
		}
	}
	rollback = func() error {
		failed := filepath.Join(backup, "failed")
		// #nosec G703 -- failed active root retained until restore
		if err := os.Rename(root, failed); err != nil && !os.IsNotExist(err) {
			removeBackup = func() {}
			return fmt.Errorf("plugin rollback failed; backup retained at %s: %w", backup, err)
		}
		if existed {
			// #nosec G703 -- restore exact prior plugin files
			if err := os.Rename(filepath.Join(backup, "saved"), root); err != nil {
				// Keep the snapshot if restoration failed; do not destroy the only copy.
				removeBackup = func() {}
				return fmt.Errorf("plugin rollback failed; backup retained at %s: %w", backup, err)
			}
		}
		return nil
	}
	// Close over cleanup so rollback can preserve the snapshot on failure.
	return rollback, func() { removeBackup() }, nil
}

func copyPluginTree(from, to string) error {
	source, err := os.OpenRoot(from)
	if err != nil {
		return err
	}
	defer func() { _ = source.Close() }()
	// #nosec G703 -- exact cache tree; symlinks refused, content reads confined by os.Root
	return filepath.WalkDir(from, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing plugin symlink %s", path)
		}
		rel, err := filepath.Rel(from, path)
		if err != nil {
			return err
		}
		dest := filepath.Join(to, rel)
		if entry.IsDir() {
			info, err := entry.Info()
			if err != nil {
				return err
			}
			return os.MkdirAll(dest, info.Mode().Perm()) // #nosec G703 -- relative walk path in fresh backup root
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("refusing non-regular plugin file %s", path)
		}
		// Root-scoped reads keep a concurrent symlink replacement from escaping
		// the cache being snapshotted, even after WalkDir's metadata check.
		b, err := source.ReadFile(rel)
		if err != nil {
			return err
		}
		if err := writePluginFile(dest, b); err != nil {
			return err
		}
		return os.Chmod(dest, info.Mode().Perm()) // #nosec G703 -- preserve prior plugin permissions in snapshot
	})
}
