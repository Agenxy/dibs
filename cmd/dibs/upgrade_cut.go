// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/boardbackup"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/machoidentity"
	"github.com/agenxy/dibs/internal/paths"
	"github.com/agenxy/dibs/internal/procexec"
	"github.com/agenxy/dibs/internal/selfupdate"
	"github.com/agenxy/dibs/internal/ui"
	"github.com/agenxy/dibs/internal/upgradepayload"
)

type upgradeFenceCut struct {
	store, previous, version string
	daemonID, cliID          string
	published                string
	retainPayload            bool
	offline                  bool
}

// One user can have multiple boards using the same installed payload. Fence
// the entire install and cutover, without holding the daemon registry lock
// while the daemon itself must register.
func lockUpgradeTransaction() (func(), error) {
	dir := paths.RunRegistryDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	// #nosec G304 -- fixed lock name in the user's run registry.
	f, err := os.OpenFile(filepath.Join(dir, "upgrade.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := paths.LockExclusive(f, false); err != nil {
		_ = f.Close()
		if paths.LockHeldElsewhere(err) {
			return nil, errors.New("another Dibs upgrade holds the install lock; wait for it to finish and retry")
		}
		return nil, err
	}
	return func() { _ = paths.UnlockAndClose(f) }, nil
}

func decodeUpgradeCheck(out []byte) (boardbackup.UpgradeCheck, bool) {
	var check boardbackup.UpgradeCheck
	err := json.Unmarshal(bytes.TrimSpace(out), &check)
	return check, err == nil && check.Build != "" && check.Cut.Version == 1 &&
		check.Cut.Node != "" && (check.Cut.Head != "" || check.Cut.Serial == 0)
}

func (p *plan) reportReaderCut() {
	if p.upgradeCheck == nil {
		say("  reader compatibility is unknown: the candidate did not report its write fences")
	} else if len(p.upgradeCheck.Missing) > 0 {
		say("  would save a verified pre-upgrade copy for %d new reader requirement(s)", len(p.upgradeCheck.Missing))
	}
}

func (p *plan) prepareReaderCut() error {
	running, err := daemonBuildAt(runningOrigin(p))
	if err == nil && alreadyOn(running, p.checked) {
		return nil
	}
	if p.upgradeCheck == nil {
		return errors.New("candidate did not report its reader fences; use a matching dibs and dibd " +
			"supporting upgrade checks. Nothing was stopped")
	}
	if len(p.upgradeCheck.Missing) == 0 {
		if err != nil && !p.serving && !p.running.unknown && p.running.pid == 0 {
			say("  this update adds no new reader requirement, so no board copy was needed; existing cuts were kept")
		}
		return nil
	}
	if p.planOfflineReaderCut(err) {
		return nil
	}
	if err != nil || !provenPayloadVersion(running.Version) {
		return errors.New("cannot identify the previous daemon for an upgrade cut; " +
			"start the previous build and retry. Nothing was stopped")
	}
	if !localtransport.Supported() {
		return errors.New("private upgrade copies are unavailable on this platform; " +
			"keep the previous build and take a verified offline board copy before updating")
	}
	previous, err := p.acquirePreviousPayload(running)
	if err != nil {
		return err
	}
	return p.preparePairedReaderCut(previous, running.Version)
}

func (p *plan) planOfflineReaderCut(queryErr error) bool {
	if queryErr == nil || p.serving || p.running.unknown || p.running.pid != 0 {
		return false
	}
	if p.upgradeCheck.Cut.Serial == 0 {
		say("  no daemon is serving and no prior ledger history needs a pre-upgrade copy")
		return true
	}
	if err := p.prepareStoppedPayloadCut(); err != nil {
		p.fallbackStartupCut(err)
	}
	return true
}

func (p *plan) reportStartupReaderCut() error {
	if !p.startupReaderCut {
		return nil
	}
	dir := p.dir
	if p.moveDir {
		dir = adoptedName(p.inherited)
	}
	path, cut, err := boardbackup.FindUpgradeCut(boardbackup.UpgradeStore(dir), p.upgradeCheck.Cut.Node, "")
	if err != nil {
		return fmt.Errorf("the daemon is serving, but its startup cut could not be located: %w", err)
	}
	if cut.Check.Build != p.checked {
		return errors.New("the daemon is serving, but the saved cut does not name this startup build; " +
			"inspect dibs doctor")
	}
	say("  verified pre-upgrade board copy: %s", path)
	return nil
}

func (p *plan) planUpgradeCutStore(previous string, retain bool) (string, error) {
	dir := p.dir
	if p.moveDir {
		dir = adoptedName(p.inherited)
	}
	store, err := filepath.Abs(boardbackup.UpgradeStore(dir))
	if err != nil {
		return "", err
	}
	bytes, err := boardbackup.UpgradeStateBytes(p.dir)
	if err != nil {
		return "", err
	}
	if retain {
		estimate, err := upgradePayloadBytes(previous)
		if err != nil {
			return "", err
		}
		bytes += estimate
	}
	if err := checkUpgradeSpace(filepath.Dir(store), bytes); err != nil {
		return "", err
	}
	return store, boardbackup.PrepareUpgradeStore(store)
}

func provenPayloadVersion(version string) bool {
	return upgradepayload.ProvenVersion(version)
}

func (p *plan) findPreviousPayload(running buildInfo) (string, error) {
	bundled := p.app != nil || machoidentity.Bundled(running.BinaryPath)
	for _, dir := range p.previousPayloadCandidates(running) {
		if dir == "" || !matchesUpgradePayload(dir, running.Version, bundled) {
			continue
		}
		previous, err := p.checkedPreviousPayloadPath(dir)
		if err != nil || previous != "" {
			return previous, err
		}
	}
	return "", nil
}

func (p *plan) previousPayloadCandidates(running buildInfo) []string {
	var dirs []string
	for _, root := range []string{p.dir, filepath.Join(p.dir, "rollback")} {
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if entry.IsDir() && (root != p.dir || strings.HasPrefix(entry.Name(), "rollback-")) {
				dirs = append(dirs, filepath.Join(root, entry.Name()))
			}
		}
	}
	dirs = append(dirs, boardbackup.UpgradePayloadCache(p.dir), p.opts.previousPayload)
	if filepath.IsAbs(running.BinaryPath) {
		dir := filepath.Dir(running.BinaryPath)
		if filepath.Base(dir) == "MacOS" && filepath.Base(filepath.Dir(dir)) == "Contents" {
			dir = filepath.Dir(filepath.Dir(filepath.Dir(dir)))
		}
		dirs = append(dirs, dir)
	}
	return dirs
}

func (p *plan) checkedPreviousPayloadPath(dir string) (string, error) {
	if filepath.Clean(dir) == filepath.Clean(boardbackup.UpgradePayloadCache(p.dir)) {
		if err := upgradepayload.CheckRecord(dir); err != nil {
			say("  skipping unusable retained software cache: %v", err)
			return "", nil
		}
	}
	return filepath.Abs(dir)
}

func (p *plan) acquirePreviousPayload(running buildInfo) (string, error) {
	previous, err := p.findPreviousPayload(running)
	if err != nil || previous != "" {
		return previous, err
	}
	rel, err := selfupdate.ReleaseForTag("v" + strings.TrimPrefix(running.Version, "v"))
	if err != nil {
		return "", fmt.Errorf("running build %s has no matching retained payload or exact release to fetch: %w",
			running.Version, err)
	}
	cache := boardbackup.UpgradePayloadCache(p.dir)
	if err := boardbackup.PrepareUpgradeStore(filepath.Dir(cache)); err != nil {
		return "", err
	}
	stage, err := os.MkdirTemp(filepath.Dir(cache), ".release-")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(stage) }()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if err := fetchPreviousRelease(ctx, rel, stage); err != nil {
		return "", fmt.Errorf("could not recover the signed previous build %s; nothing was stopped: %w", rel.Tag, err)
	}
	if !matchesUpgradePayload(stage, running.Version, p.app != nil || machoidentity.Bundled(running.BinaryPath)) {
		return "", fmt.Errorf("the verified release %s is missing its matching previous payload", rel.Tag)
	}
	return cache, replaceHeldPayload(stage, cache)
}

func fetchPreviousRelease(ctx context.Context, rel selfupdate.Release, stage string) error {
	client := &http.Client{}
	evidence, err := selfupdate.AcquireVerifiedRelease(ctx, client, rel, stage)
	if err != nil {
		return err
	}
	goos, goarch := selfupdate.Platform()
	return selfupdate.Fetch(ctx, client, rel, goos, goarch, stage, evidence.Checksums())
}

func (p *plan) retainRunningPayload(version string) error {
	installed := filepath.Dir(p.installed)
	if !matchesUpgradePayload(installed, version, p.app != nil) {
		return fmt.Errorf("cannot retain an installed payload matching the serving build %s", version)
	}
	dest := boardbackup.UpgradePayloadCache(p.dir)
	if matchesUpgradePayload(dest, version, p.app != nil) {
		return nil
	}
	if err := boardbackup.PrepareUpgradeStore(filepath.Dir(dest)); err != nil {
		return err
	}
	return replaceHeldPayload(installed, dest)
}

func isRetainedUpgradePayload(dataDir, dir string) bool {
	parent, base := filepath.Dir(dir), filepath.Base(dir)
	return parent == filepath.Join(dataDir, "rollback") ||
		parent == dataDir && strings.HasPrefix(base, "rollback-")
}

func matchesUpgradePayload(dir, version string, bundled bool) bool {
	return upgradepayload.Matches(dir, version, bundled)
}

func upgradeDigest(path string) (string, error) {
	return upgradepayload.Digest(path)
}

func checkUpgradeSpace(dir string, bytes uint64) error {
	return upgradepayload.CheckSpace(dir, bytes)
}

func upgradePayloadBytes(dir string) (uint64, error) {
	return upgradepayload.Bytes(dir)
}

func (p *plan) captureReaderCut() error {
	if p.readerCut == nil {
		return nil
	}
	unlock, err := paths.LockBoardDirectory(p.dir)
	if err != nil {
		return fmt.Errorf("cannot take the stopped board's lock for the pre-upgrade copy: %w", err)
	}
	defer unlock()
	unlockNonces, err := lockScopedNonceStore(filepath.Join(p.dir, "harness-nonces.json"))
	if err != nil {
		return err
	}
	defer unlockNonces()
	probe, err := p.stoppedUpgradeCheck()
	if err != nil {
		return err
	}
	cut := p.readerCut
	receipt := boardbackup.UpgradeCut{
		Check: probe, Previous: cut.previous, PreviousID: cut.daemonID, PreviousCLI: cut.cliID, PreviousVersion: cut.version,
	}
	if cut.retainPayload {
		receipt.Previous = "payload"
	}
	save, err := boardbackup.SaveUpgradeCut(context.Background(), p.dir, cut.store, receipt, p.verifyPreviousCopy)
	if err != nil {
		if cut.offline {
			p.fallbackStartupCut(err)
			return nil
		}
		return fmt.Errorf("pre-upgrade board copy failed: %w", err)
	}
	cut.published = save
	say("  verified pre-upgrade copy at %s, serial %d", ui.Path(save), probe.Cut.Serial)
	return nil
}

func (p *plan) stoppedUpgradeCheck() (boardbackup.UpgradeCheck, error) {
	// #nosec G204 -- same installed daemon, local directory and address as proveReplacement.
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	check := procexec.Command(ctx, p.installed, checkArgs(p)...)
	check.Env = append(os.Environ(), boardbackup.UpgradeCheckEnv+"=1")
	out, err := check.CombinedOutput()
	probe, ok := decodeUpgradeCheck(out)
	if err != nil || !ok || probe.Build != p.upgradeCheck.Build ||
		probe.Cut.Node != p.upgradeCheck.Cut.Node || probe.Cut.Serial < p.upgradeCheck.Cut.Serial ||
		probe.Cut.Serial == p.upgradeCheck.Cut.Serial && probe.Cut.Head != p.upgradeCheck.Cut.Head {
		return boardbackup.UpgradeCheck{}, errors.New("stopped board or candidate no longer matches the upgrade preflight")
	}
	return probe, nil
}

func (p *plan) verifyPreviousCopy(stage string) error {
	cut := p.readerCut
	if !cut.retainPayload {
		return p.verifyPreviousAt(cut.previous, stage)
	}
	// The old build checks a board-only directory. Its strict live inventory
	// must not need to understand the retained-cut software layout.
	sibling, err := os.MkdirTemp(filepath.Dir(stage), ".payload-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(sibling) }()
	previous := filepath.Join(sibling, "payload")
	if err := copyUpgradePayload(cut.previous, previous); err != nil {
		return err
	}
	if filepath.Clean(cut.previous) == filepath.Clean(boardbackup.UpgradePayloadCache(p.dir)) {
		if err := upgradepayload.CheckCopiedRecord(cut.previous, previous); err != nil {
			return err
		}
	}
	if err := p.verifyPreviousAt(previous, stage); err != nil {
		return err
	}
	// Keep the very copy whose digests and old-build replay were verified.
	if err := os.Rename(previous, filepath.Join(stage, "payload")); err != nil {
		return err
	}
	return boardbackup.SyncDir(stage)
}

func (p *plan) verifyPreviousAt(previous, dir string) error {
	cut := p.readerCut
	for name, expected := range map[string]string{"dibd": cut.daemonID, "dibs": cut.cliID} {
		if got, err := upgradeDigest(filepath.Join(previous, name)); err != nil || got != expected {
			return fmt.Errorf("previous %s changed during the upgrade", name)
		}
	}
	args := checkArgs(p)
	args[2] = dir
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	// #nosec G204 -- verified retained daemon, private scratch directory and local address.
	command := procexec.Command(ctx, filepath.Join(previous, "dibd"), args...)
	command.Env = append(os.Environ(), boardbackup.UpgradeCheckEnv+"=0")
	out, err := command.CombinedOutput()
	if err != nil || checkedVersion(out) != cut.version {
		return fmt.Errorf("previous build %s did not verify the copy: %s", cut.version, strings.TrimSpace(string(out)))
	}
	return nil
}

// holdFetchedPrevious takes the old payload before --fetch replaces its paths.
// An existing software rollback for that build already provides the same pair.
func holdFetchedPrevious(staged, installed string, opts *upgradeOpts) error {
	dir := paths.DataDir()
	p := &plan{dir: dir, running: runningDaemon(dir), installed: filepath.Join(staged, "dibd")}
	if p.running.pid == 0 || opts.dryRun {
		return nil
	}
	if err := p.proveReplacement(); err != nil {
		return err
	}
	if p.upgradeCheck == nil {
		return errors.New("the fetched daemon did not declare its reader fences; the installed payload is unchanged")
	}
	if len(p.upgradeCheck.Missing) == 0 {
		return nil
	}
	running, err := daemonBuildAt(runningOrigin(p))
	if err != nil || !provenPayloadVersion(running.Version) {
		return errors.New("cannot identify the previous daemon; the installed payload is unchanged")
	}
	previous, err := p.acquirePreviousPayload(running)
	if err != nil {
		return err
	}
	if isRetainedUpgradePayload(dir, previous) {
		return nil
	}
	// Keep a single fallback pair beside the installed payload. The published
	// board cut owns its own immutable pair and is never tied to this slot.
	store := filepath.Join(installed, ".dibs-previous")
	if err := replaceHeldPayload(previous, store); err != nil {
		return err
	}
	opts.previousPayload = store
	return nil
}

func replaceHeldPayload(source, dest string) error {
	return upgradepayload.Replace(source, dest)
}

func copyUpgradePayload(source, dest string) error {
	return upgradepayload.Copy(source, dest)
}

func optionalUpgradePayload(name string) bool {
	return upgradepayload.Optional(name)
}

func copyUpgradeExecutable(source, dest string, mode os.FileMode) error {
	return upgradepayload.CopyExecutable(source, dest, mode)
}

func (p *plan) startBeforeReaderCut(dir string) error {
	previous := filepath.Join(p.readerCut.previous, "dibd")
	if p.start != nil {
		return p.start(previous, dir, "", p.running)
	}
	return startDaemon(previous, dir, "", p.running)
}

func (p *plan) recoverBeforeReaderCut(dir string) {
	if err := p.startBeforeReaderCut(dir); err != nil {
		fmt.Fprintf(os.Stderr, "could not restart the previous daemon after the copy failed: %v\n", err)
	} else if err := p.confirmPreviousReader(dir); err != nil {
		fmt.Fprintf(os.Stderr, "could not confirm the previous daemon after the copy failed: %v\n", err)
	} else {
		fmt.Fprintln(os.Stderr, "the previous daemon is serving again; the upgrade did not continue")
	}
}

func (p *plan) recoverUpgradeFailure(dir string) {
	if p.readerCut != nil && p.readerCut.published == "" {
		p.recoverBeforeReaderCut(dir)
		return
	}
	p.recover(dir)
}

func (p *plan) confirmPreviousReader(dir string) error {
	if p.confirm != nil {
		return p.confirm(dir)
	}
	if _, err := waitForBoard(p.running.addr, 90*time.Second, nil); err != nil {
		return err
	}
	info, err := daemonBuildAt(originFor(p.running.addr))
	if err != nil || info.Version != p.readerCut.version {
		return fmt.Errorf("the board did not confirm the previous build %s", p.readerCut.version)
	}
	return nil
}

func (p *plan) pruneReaderCuts() {
	if p.readerCut == nil || p.readerCut.published == "" {
		return
	}
	// Verify the same endpoint that passed the readiness check. An offline
	// start has no former registry address, so it uses the configured origin.
	current, err := daemonBuildAt(originFor(p.running.addr))
	if err != nil {
		fmt.Fprintf(os.Stderr,
			"could not confirm the upgraded build %q because the version query failed (%v), so earlier copies were kept\n",
			p.checked, err)
		return
	}
	if current.Version != p.checked {
		fmt.Fprintf(os.Stderr, "the daemon reported build %q, expected %q, so earlier copies were kept\n",
			current.Version, p.checked)
		return
	}
	if err := boardbackup.PruneUpgradeCuts(p.readerCut.store, p.upgradeCheck.Cut.Node, p.readerCut.published); err != nil {
		fmt.Fprintf(os.Stderr, "upgrade completed; could not prune earlier copies: %v\n", err)
	}
}
