// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/blobstore"
	"github.com/agenxy/dibs/internal/boardbackup"
	"github.com/agenxy/dibs/internal/build"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/machoidentity"
	"github.com/agenxy/dibs/internal/paths"
	"github.com/agenxy/dibs/internal/procexec"
	"github.com/agenxy/dibs/internal/selfupdate"
	"github.com/agenxy/dibs/internal/ui"
)

type upgradeFenceCut struct {
	store, previous, version string
	daemonID, cliID          string
	published                string
	retainPayload            bool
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
	retain := !isRetainedUpgradePayload(p.dir, previous)
	store, err := p.planUpgradeCutStore(previous, retain)
	if err != nil {
		return fmt.Errorf("cannot plan the pre-upgrade copy; nothing was stopped: %w", err)
	}
	p.readerCut = &upgradeFenceCut{
		store: store, previous: previous, version: running.Version,
		retainPayload: retain,
	}
	if p.readerCut.daemonID, err = upgradeDigest(filepath.Join(previous, "dibd")); err != nil {
		return err
	}
	if p.readerCut.cliID, err = upgradeDigest(filepath.Join(previous, "dibs")); err != nil {
		return err
	}
	if err := p.verifyPreviousAt(previous, p.dir); err != nil {
		return fmt.Errorf("the retained previous build cannot verify the board; nothing was stopped: %w", err)
	}
	say("  a reader fence can change; saving a private board copy in %s", ui.Path(store))
	return nil
}

func (p *plan) planOfflineReaderCut(queryErr error) bool {
	if queryErr == nil || p.serving || p.running.unknown || p.running.pid != 0 {
		return false
	}
	if p.upgradeCheck.Cut.Serial == 0 {
		say("  no daemon is serving and no prior ledger history needs a pre-upgrade copy")
		return true
	}
	p.startupReaderCut = true
	say("  no daemon is serving; startup will save a verified board copy before writing reader requirements")
	say("  the previous build was not verified: automatic dibs upgrade --rollback is unavailable for that copy; " +
		"going back needs your own copy of the previous build and offline board restoration")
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
	return version != "" && version != "devel" && !strings.HasSuffix(version, ".dirty")
}

func (p *plan) findPreviousPayload(running buildInfo) (string, error) {
	var dirs []string
	bundled := p.app != nil || machoidentity.Bundled(running.BinaryPath)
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
	for _, dir := range dirs {
		if dir == "" || !matchesUpgradePayload(dir, running.Version, bundled) {
			continue
		}
		return filepath.Abs(dir)
	}
	return "", nil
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
	daemon, err := readUpgradeBinary(filepath.Join(dir, "dibd"), version, "dibd")
	if err != nil {
		return false
	}
	cli, err := readUpgradeBinary(filepath.Join(dir, "dibs"), version, "dibs")
	if err != nil || !slices.Equal(daemon.Settings, cli.Settings) {
		return false
	}
	if runtime.GOOS == "darwin" && bundled {
		if app, err := machoidentity.PairedApp(filepath.Join(dir, "dibd")); err != nil || app == "" {
			return false
		}
	}
	return true
}

func readUpgradeBinary(path, version, name string) (*buildinfo.BuildInfo, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("missing or nonregular previous %s", name)
	}
	record, err := buildinfo.ReadFile(path)
	if err != nil {
		return nil, err
	}
	got, err := build.ArtifactVersion(record)
	if err != nil || got != version || !strings.HasSuffix(record.Path, "/cmd/"+name) {
		return nil, fmt.Errorf("previous %s does not belong to build %s", name, version)
	}
	return record, nil
}

func upgradeDigest(path string) (string, error) {
	binary, err := os.Open(path) // #nosec G304 -- verified previous payload path
	if err != nil {
		return "", err
	}
	defer func() { _ = binary.Close() }()
	digest := sha256.New()
	if _, err := io.Copy(digest, binary); err != nil {
		return "", err
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

func checkUpgradeSpace(dir string, bytes uint64) error {
	free, err := blobstore.FreeBytesAt(dir)
	if err != nil {
		return fmt.Errorf("could not measure space for the pre-upgrade copy: %w", err)
	}
	if free < bytes || free-bytes < 1<<20 {
		return fmt.Errorf("pre-upgrade copy needs %d bytes plus staging overhead, only %d available", bytes, free)
	}
	return nil
}

func upgradePayloadBytes(dir string) (uint64, error) {
	var bytes uint64
	for _, name := range selfupdate.Payload() {
		path := filepath.Join(dir, name)
		err := filepath.WalkDir(path, func(_ string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() {
				return err
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			if size := info.Size(); info.Mode().IsRegular() && size >= 0 {
				bytes += uint64(size)
			}
			return nil
		})
		if err != nil && (!errors.Is(err, fs.ErrNotExist) || !optionalUpgradePayload(name)) {
			return 0, err
		}
	}
	return bytes, nil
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
	dir, err := os.MkdirTemp(filepath.Dir(dest), ".dibs-previous-")
	if err != nil {
		return err
	}
	clean := true
	defer func() {
		if clean {
			_ = os.RemoveAll(dir)
		}
	}()
	stage := filepath.Join(dir, "payload")
	if err := copyUpgradePayload(source, stage); err != nil {
		return err
	}
	old := filepath.Join(dir, "old")
	moveErr := os.Rename(dest, old)
	if moveErr != nil && !errors.Is(moveErr, os.ErrNotExist) {
		return moveErr
	}
	if err := os.Rename(stage, dest); err != nil {
		if moveErr == nil {
			if restoreErr := os.Rename(old, dest); restoreErr != nil {
				clean = false
				return errors.Join(err, fmt.Errorf("the previous payload is still at %s: %w", old, restoreErr))
			}
		}
		return err
	}
	return boardbackup.SyncDir(filepath.Dir(dest))
}

func copyUpgradePayload(source, dest string) error {
	if err := os.Mkdir(dest, 0o700); err != nil {
		return err
	}
	for _, name := range selfupdate.Payload() {
		path, err := upgradePayloadEntry(source, name)
		if err != nil {
			return err
		}
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) && optionalUpgradePayload(name) {
			continue
		}
		if err != nil {
			return err
		}
		target := filepath.Join(dest, name)
		if name == "Dibs.app" && info.IsDir() {
			// #nosec G204 -- fixed system tool copying an existing validated bundle.
			if err := exec.Command("/usr/bin/ditto", path, target).Run(); err != nil {
				return err
			}
			continue
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("previous payload %s must be a regular file", name)
		}
		if err := copyUpgradeExecutable(path, target, info.Mode().Perm()&0o700); err != nil {
			return err
		}
	}
	return boardbackup.SyncDir(dest)
}

func upgradePayloadEntry(source, name string) (string, error) {
	if name == "Dibs.app" && runtime.GOOS == "darwin" {
		if app, err := machoidentity.PairedApp(filepath.Join(source, "dibd")); app != "" || err != nil {
			return app, err
		}
	}
	return filepath.Join(source, name), nil
}

func optionalUpgradePayload(name string) bool {
	return name == "Dibs.app" || name == "dibs-presence"
}

func copyUpgradeExecutable(source, dest string, mode os.FileMode) error {
	in, err := os.Open(source) // #nosec G304 -- retained payload regular file
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(dest, os.O_WRONLY|os.O_EXCL|os.O_CREATE, mode) // #nosec G304 -- private staging
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if err == nil {
		err = out.Sync()
	}
	return errors.Join(err, out.Close())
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
	info, err := daemonBuildAt(runningOrigin(p))
	if err != nil || info.Version != p.readerCut.version {
		return fmt.Errorf("the board did not confirm the previous build %s", p.readerCut.version)
	}
	return nil
}

func (p *plan) pruneReaderCuts() {
	if p.readerCut == nil || p.readerCut.published == "" {
		return
	}
	current, err := daemonBuildAt(runningOrigin(p))
	if err != nil || current.Version != p.checked {
		fmt.Fprintln(os.Stderr, "could not confirm the upgraded build; earlier copies were kept")
		return
	}
	if err := boardbackup.PruneUpgradeCuts(p.readerCut.store, p.upgradeCheck.Cut.Node, p.readerCut.published); err != nil {
		fmt.Fprintf(os.Stderr, "upgrade completed; could not prune earlier copies: %v\n", err)
	}
}
