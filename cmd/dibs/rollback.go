// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"debug/buildinfo"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/boardbackup"
	"github.com/agenxy/dibs/internal/build"
	"github.com/agenxy/dibs/internal/incidentfloor"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/machineid"
	"github.com/agenxy/dibs/internal/paths"
	"github.com/agenxy/dibs/internal/procexec"
	"github.com/agenxy/dibs/internal/selfupdate"
)

type rollbackPreview struct {
	p                *plan
	cutDir, previous string
	version          string
	cut              boardbackup.UpgradeCut
	current          boardbackup.Manifest
	loss             boardbackup.RollbackLoss
}

func isUpgradeRollbackArg(arg string) bool {
	return arg == "--rollback" || arg == "--resume-rollback" ||
		strings.HasPrefix(arg, "--rollback-cut=") || strings.HasPrefix(arg, "--confirm-rollback=")
}

func upgradeRollbackCmd(args []string) error {
	if slices.Equal(args, []string{"--resume-rollback"}) {
		return upgradeRollback(upgradeOpts{resumeRollback: true})
	}
	var o upgradeOpts
	for _, arg := range args {
		switch {
		case arg == "--rollback":
			o.rollback = true
		case arg == "--dry-run", arg == "-n":
			o.dryRun = true
		case arg == "--help", arg == "-h":
			return printUpgradeHelp()
		case strings.HasPrefix(arg, "--rollback-cut="):
			o.rollbackCut = strings.TrimPrefix(arg, "--rollback-cut=")
		case strings.HasPrefix(arg, "--confirm-rollback="):
			o.confirmRollback = strings.TrimPrefix(arg, "--confirm-rollback=")
		default:
			return fmt.Errorf("dibs upgrade: %q cannot be used with rollback; see dibs upgrade --help", arg)
		}
	}
	if !o.rollback {
		return errors.New("dibs upgrade: --rollback-cut and --confirm-rollback require --rollback")
	}
	return upgradeRollback(o)
}

func upgradeRollback(o upgradeOpts) error {
	if err := refuseSelectedSystemService("dibs upgrade --rollback"); err != nil {
		return err
	}
	dir, err := rollbackBoardDir()
	if err != nil {
		return err
	}
	if err := incidentfloor.RequireMode(dir, false); err != nil {
		return fmt.Errorf("protected boards need signed custodian recovery before rollback: %w", err)
	}
	if o.resumeRollback {
		unlock, err := lockUpgradeTransaction()
		if err != nil {
			return err
		}
		defer unlock()
		return resumeUpgradeRollback(dir)
	}
	preview, err := previewUpgradeRollback(dir, o.rollbackCut)
	if err != nil {
		return err
	}
	preview.report()
	if o.dryRun || o.confirmRollback == "" {
		return nil
	}
	if o.confirmRollback != preview.fence() {
		return errors.New("rollback confirmation is stale or names a different cut; use the current preview")
	}
	unlock, err := lockUpgradeTransaction()
	if err != nil {
		return err
	}
	defer unlock()
	return preview.execute()
}

func rollbackBoardDir() (string, error) {
	selected, err := paths.SelectDir(false)
	if err != nil {
		return "", err
	}
	return filepath.Abs(selected.Dir)
}

func rollbackCheck(p *plan, installed, dir string, machine bool) (string, boardbackup.UpgradeCheck, error) {
	args := checkArgs(p)
	args[2] = dir
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	// #nosec G204 -- resolved local daemon or digest-verified retained build.
	cmd := procexec.Command(ctx, installed, args...)
	env := "0"
	if machine {
		env = "1"
	}
	cmd.Env = append(os.Environ(), boardbackup.UpgradeCheckEnv+"="+env)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", boardbackup.UpgradeCheck{},
			fmt.Errorf("read-only check failed for %s: %s: %w", dir, strings.TrimSpace(string(out)), err)
	}
	if !machine {
		return checkedVersion(out), boardbackup.UpgradeCheck{}, nil
	}
	probe, ok := decodeUpgradeCheck(out)
	if !ok {
		return "", probe, errors.New("installed daemon did not report a verifiable rollback head")
	}
	return probe.Build, probe, nil
}

func previewUpgradeRollback(dir, requested string) (*rollbackPreview, error) {
	installed, err := daemonPath()
	if err != nil {
		return nil, err
	}
	installed, err = filepath.Abs(installed)
	if err != nil {
		return nil, err
	}
	app, err := prepareAppUpgrade(installed, dir)
	if err != nil {
		return nil, err
	}
	if app != nil {
		dir, err = filepath.Abs(app.dir)
		if err != nil {
			return nil, err
		}
	}
	p := &plan{dir: dir, installed: installed, app: app, running: runningDaemon(dir)}
	if p.running.unknown {
		return nil, errors.New("cannot determine the local writer for rollback; inspect dibs doctor")
	}
	p.findDrift()
	_, current, err := rollbackCheck(p, installed, dir, true)
	if err != nil {
		return nil, err
	}
	cutDir, cut, err := findRollbackCut(dir, current.Cut.Node, requested)
	if err != nil {
		return nil, err
	}
	if err := checkRollbackPlacement(dir, cutDir); err != nil {
		return nil, err
	}
	previous, err := previousRollbackPayload(dir, cutDir, cut)
	if err != nil {
		return nil, err
	}
	record, err := buildinfo.ReadFile(filepath.Join(previous, "dibd"))
	if err != nil {
		return nil, err
	}
	version, err := build.ArtifactVersion(record)
	if err != nil || !matchesUpgradePayload(previous, version, app != nil) {
		return nil, errors.New("retained rollback binaries or paired app do not match the previous build")
	}
	loss, err := boardbackup.SummarizeRollback(dir, cut.Check.Cut, current.Cut)
	if err != nil {
		return nil, err
	}
	return &rollbackPreview{
		p: p, cutDir: cutDir, previous: previous, version: version, cut: cut,
		current: current.Cut, loss: loss,
	}, nil
}

func checkRollbackPlacement(active, saved string) error {
	here := machineid.Fingerprint()
	for _, dir := range []string{active, saved} {
		record, err := localtransport.ReadPrivateFile(filepath.Join(dir, "machine"))
		if err != nil || here == "" || strings.TrimSpace(string(record)) != here {
			return errors.New("rollback requires the active board and saved cut to have served on this host")
		}
	}
	return nil
}

func findRollbackCut(dir, node, requested string) (string, boardbackup.UpgradeCut, error) {
	store := boardbackup.UpgradeStore(dir)
	name := requested
	if filepath.IsAbs(requested) {
		store, name = filepath.Dir(requested), filepath.Base(requested)
		base := filepath.Base(store)
		// An adopted board may still have its verified cut beside the old
		// name. The explicit absolute form permits that sibling cut store.
		if filepath.Dir(store) != filepath.Dir(dir) || !strings.HasPrefix(base, ".") ||
			!strings.HasSuffix(base, "-upgrade-cuts") {
			return "", boardbackup.UpgradeCut{},
				errors.New("rollback cut must be in a private upgrade cut store beside this board")
		}
	}
	return boardbackup.FindUpgradeCut(store, node, name)
}

func previousRollbackPayload(dir, cutDir string, cut boardbackup.UpgradeCut) (string, error) {
	previous := cut.Previous
	if previous == "" {
		return "", errors.New("this startup cut saved the board without a verified previous payload; " +
			"choose a paired cut with --rollback-cut, or restore this board copy offline " +
			"using your own copy of the previous build")
	}
	if previous == "payload" {
		previous = filepath.Join(cutDir, "payload")
	} else {
		original := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(filepath.Dir(cutDir)), "."), "-upgrade-cuts")
		original = filepath.Join(filepath.Dir(dir), original)
		if !filepath.IsAbs(previous) || filepath.Clean(previous) != previous ||
			!isRetainedUpgradePayload(original, previous) {
			return "", errors.New("previous payload is outside this board's retained software slots")
		}
	}
	if err := localtransport.CheckDirectoryBoundary(previous); err != nil {
		return "", err
	}
	for name, expected := range map[string]string{"dibd": cut.PreviousID, "dibs": cut.PreviousCLI} {
		if got, err := upgradeDigest(filepath.Join(previous, name)); err != nil || got != expected {
			return "", fmt.Errorf("retained %s does not match the verified pre-upgrade cut", name)
		}
	}
	return previous, nil
}

func (p *rollbackPreview) fence() string {
	return filepath.Base(p.cutDir) + "/" + p.current.Head
}

func (p *rollbackPreview) report() {
	saved := p.cut.Check.Cut
	say("Restore %s at serial %d using the verified previous build %s.", p.cutDir, saved.Serial, p.version)
	if saved.Serial < p.current.Serial {
		say("The restored board will omit serials %d through %d.", saved.Serial+1, p.current.Serial)
		for _, kind := range slices.Sorted(maps.Keys(p.loss.ByKind)) {
			say("  %s × %d", kind, p.loss.ByKind[kind])
		}
		if p.loss.Unknown != 0 {
			say("  %d serial(s) have no retained operation detail.", p.loss.Unknown)
		}
	} else {
		say("The current board is already at the saved serial %d.", saved.Serial)
	}
	say("The newer board and software will be quarantined at or beside %s.", rollbackRoot(p.p.dir))
	p.reportOtherPairedCuts()
	say("Confirm with dibs upgrade --rollback %s --confirm-rollback=%s", rollbackCutArg(p.cutDir), p.fence())
}

func rollbackCutArg(path string) string {
	return rollbackQuote("--rollback-cut=" + path)
}

func rollbackQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}

func rollbackInstallSupported(p *plan) error {
	if owner := selfupdate.Managed(p.installed); owner != "" {
		return fmt.Errorf("rollback cannot replace a %s-managed installation in place", owner)
	}
	if p.unit != "" && p.app == nil && unitUnfitToRestart(p.unit, p.dir, p.installed) != "" {
		return errors.New("the native unit does not pin this board and installation; repair it before rollback")
	}
	if p.app != nil {
		if p.app.legacy != "" || p.app.repairPin {
			return errors.New("complete the native app service migration or directory repair before rollback")
		}
		if err := p.app.preflight(); err != nil {
			return err
		}
		if err := requireServiceOwner(p.app.app); err != nil {
			return err
		}
	}
	return p.running.parallelPolicyError()
}

func refuseQuarantinedUpgrade(dir, version string) error {
	journal, err := readRollbackJournal(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("cannot inspect this board's rollback quarantine: %w", err)
	}
	if journal.Phase != "complete" {
		return fmt.Errorf("a confirmed rollback is still in progress; continue with %s", journal.resumeCommand())
	}
	if strings.TrimPrefix(version, "v") == strings.TrimPrefix(journal.Replaced, "v") {
		return fmt.Errorf("build %s is quarantined at %s; select another build or explicitly move the quarantine aside",
			version, rollbackRoot(dir))
	}
	return nil
}
