// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/agenxy/dibs/internal/boardbackup"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/paths"
	"github.com/agenxy/dibs/internal/selfupdate"
)

const rollbackJournalName = "transaction.json"

var errRollbackHeadChanged = errors.New("the stopped board changed since confirmation")

type rollbackMove struct {
	Live, Old, Staged string
	HadOld, HasNew    bool
}

type rollbackJournal struct {
	Phase                       string
	Dir, Installed, Unit, App   string
	Address, Version, Replaced  string
	Native, AppStage            string
	Parallel, WasRunning        bool
	Current, Saved              boardbackup.Manifest
	PreviousCLI, PreviousDaemon string
	Moves                       []rollbackMove
}

func rollbackRoot(dir string) string { return boardbackup.UpgradeRollbackRoot(dir) }

func (p *rollbackPreview) execute() error {
	if err := rollbackInstallSupported(p.p); err != nil {
		return err
	}
	root := rollbackRoot(p.p.dir)
	if err := boardbackup.PrepareUpgradeStore(filepath.Dir(root)); err != nil {
		return err
	}
	if err := requireVacantRollbackRoot(root); err != nil {
		return err
	}
	stage, err := os.MkdirTemp(filepath.Dir(root), ".rollback-prepared-")
	if err != nil {
		return err
	}
	j := rollbackJournal{
		Phase: "prepared", Dir: p.p.dir, Installed: p.p.installed, Unit: p.p.unit,
		Address: replacementAddr(p.p.dir, p.p.running.addr), Parallel: p.p.running.parallel,
		WasRunning: p.p.running.pid != 0,
		Version:    p.version, Replaced: p.currentVersion(), Current: p.current, Saved: p.cut.Check.Cut,
		PreviousCLI: p.cut.PreviousCLI, PreviousDaemon: p.cut.PreviousID,
	}
	if p.p.app != nil {
		j.App = p.p.app.app
	}
	if err := p.stageTransaction(&j, stage); err != nil {
		cleanErr := os.RemoveAll(stage) // This invocation created the private, unstopped stage.
		if j.Native != "" {
			cleanErr = errors.Join(cleanErr, os.RemoveAll(j.Native))
		}
		if j.AppStage != "" {
			cleanErr = errors.Join(cleanErr, os.RemoveAll(j.AppStage))
		}
		return errors.Join(err, cleanErr)
	}
	if err := durableRollbackRename(stage, root); err != nil {
		return fmt.Errorf("could not publish the prepared rollback journal at %s: %w", root, err)
	}
	say("If interrupted, continue with %s", j.resumeCommand())
	return j.continueRollback()
}

func requireVacantRollbackRoot(root string) error {
	_, err := os.Lstat(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return errors.New("a rollback quarantine already exists; use --resume-rollback for an interruption, " +
		"or move a completed quarantine aside before creating another")
}

func (p *rollbackPreview) currentVersion() string {
	record, err := readArtifactVersion(p.p.installed)
	if err == nil {
		return record
	}
	return ""
}

func (p *rollbackPreview) stageTransaction(j *rollbackJournal, root string) error {
	if !matchesUpgradePayload(filepath.Dir(j.Installed), j.Replaced, false) {
		return errors.New("cannot identify a matching installed CLI and daemon before quarantine")
	}
	if strings.TrimPrefix(j.Replaced, "v") == strings.TrimPrefix(j.Version, "v") {
		return errors.New("the retained payload is already the installed build; select a cut with a previous build")
	}
	if err := j.stagePayload(p.previous, root); err != nil {
		return err
	}
	stage := filepath.Join(root, "restored-board")
	if err := os.Mkdir(stage, 0o700); err != nil {
		return err
	}
	if err := boardbackup.StageUpgradeRollback(context.Background(), p.cutDir, stage, j.Saved); err != nil {
		return err
	}
	verified, _, err := rollbackCheck(p.p, filepath.Join(j.Native, "incoming", "dibd"), stage, false)
	if err != nil {
		return fmt.Errorf("retained daemon could not verify the staged cut: %w", err)
	}
	if verified != j.Version {
		return fmt.Errorf("retained daemon reported %s, expected %s", verified, j.Version)
	}
	if err := boardbackup.QuarantineUpgradeBoard(stage, j.Saved); err != nil {
		return err
	}
	j.Moves = append(j.Moves, rollbackMove{
		Live: j.Dir, Old: filepath.Join(rollbackRoot(j.Dir), "newer-board"),
		Staged: filepath.Join(rollbackRoot(j.Dir), "restored-board"), HadOld: true, HasNew: true,
	})
	return j.saveAt(root)
}

func (j *rollbackJournal) stagePayload(previous, root string) error {
	bin := filepath.Dir(j.Installed)
	var err error
	j.Native, err = os.MkdirTemp(bin, ".dibs-rollback-")
	if err != nil {
		return err
	}
	incoming := filepath.Join(j.Native, "incoming")
	if err := copyUpgradePayload(previous, incoming); err != nil {
		return err
	}
	if err := j.verifyPreviousPair(incoming); err != nil {
		return err
	}
	quarantine := filepath.Join(j.Native, "newer-payload")
	if err := os.Mkdir(quarantine, 0o700); err != nil {
		return err
	}
	// The installed CLI will itself become older. Keep an entry point for
	// recovery independent of the swap, before making any mutation.
	recovery := filepath.Join(root, "recovery")
	if err := os.Mkdir(recovery, 0o700); err != nil {
		return err
	}
	if err := copyUpgradeExecutable(filepath.Join(bin, "dibs"), filepath.Join(recovery, "dibs"), 0o700); err != nil {
		return err
	}
	for _, name := range selfupdate.Payload() {
		move, err := j.stagePayloadMove(name, bin, quarantine, incoming)
		if err != nil {
			return err
		}
		if move.HadOld || move.HasNew {
			j.Moves = append(j.Moves, move)
		}
	}
	return errors.Join(boardbackup.SyncDir(bin), boardbackup.SyncDir(j.Native), boardbackup.SyncDir(root))
}

func (j *rollbackJournal) stagePayloadMove(name, bin, quarantine, incoming string) (rollbackMove, error) {
	live := filepath.Join(bin, name)
	old := filepath.Join(quarantine, name)
	staged := filepath.Join(incoming, name)
	if name != "Dibs.app" || j.App == "" {
		return inspectRollbackMove(live, old, staged)
	}
	live = j.App
	if filepath.Dir(live) != bin {
		var err error
		j.AppStage, err = os.MkdirTemp(filepath.Dir(live), ".dibs-rollback-app-")
		if err != nil {
			return rollbackMove{}, err
		}
		if err := stageExternalRollbackApp(staged, j.AppStage); err != nil {
			return rollbackMove{}, err
		}
		old, staged = filepath.Join(j.AppStage, "newer.app"), filepath.Join(j.AppStage, "previous.app")
	}
	if err := validateAppServicePayload(staged); err != nil {
		return rollbackMove{}, err
	}
	return inspectRollbackMove(live, old, staged)
}

func (j *rollbackJournal) resumeCommand() string {
	return "DIBS_DIR=" + rollbackQuote(j.Dir) + " " +
		rollbackQuote(filepath.Join(rollbackRoot(j.Dir), "recovery", "dibs")) + " upgrade --resume-rollback"
}

func (j *rollbackJournal) save() error {
	return j.saveAt(rollbackRoot(j.Dir))
}

func (j *rollbackJournal) saveAt(root string) error {
	f, err := os.CreateTemp(root, ".journal-")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	if err := json.NewEncoder(f).Encode(j); err != nil {
		_ = f.Close()
		return err
	}
	if err := errors.Join(f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), filepath.Join(root, rollbackJournalName)); err != nil {
		return err
	}
	return boardbackup.SyncDir(root)
}

func readRollbackJournal(dir string) (*rollbackJournal, error) {
	root := rollbackRoot(dir)
	path := filepath.Join(root, rollbackJournalName)
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if info.Size() > 1<<20 {
		return nil, errors.New("rollback journal is oversized")
	}
	data, err := localtransport.ReadPrivateSingleFile(path)
	if err != nil {
		return nil, err
	}
	var j rollbackJournal
	if err := json.Unmarshal(data, &j); err != nil {
		return nil, err
	}
	if j.Dir != dir || j.Version == "" || j.Current.Node == "" || j.Current.Node != j.Saved.Node ||
		filepath.Base(j.Installed) != "dibd" || !filepath.IsAbs(j.Installed) || !j.validMoves() {
		return nil, errors.New("rollback journal does not describe this board and install")
	}
	return &j, nil
}

func resumeUpgradeRollback(dir string) error {
	j, err := readRollbackJournal(dir)
	if err != nil {
		return fmt.Errorf("read the confirmed rollback journal: %w", err)
	}
	return j.continueRollback()
}

func (j *rollbackJournal) plan() *plan {
	was := runningDaemon(j.Dir)
	was.addr, was.parallel = j.Address, j.Parallel
	p := &plan{dir: j.Dir, installed: j.Installed, unit: j.Unit, running: was}
	if j.App != "" {
		p.app = &appServicePlan{app: j.App, dir: j.Dir}
	}
	return p
}

func (j *rollbackJournal) continueRollback() error {
	p := j.plan()
	if j.Phase == "prepared" {
		if err := j.beginSwap(p); err != nil {
			if errors.Is(err, errRollbackHeadChanged) {
				return j.recoverUnchanged(p, err)
			}
			return err
		}
	}
	if j.Phase == "swapping" {
		if err := j.swap(); err != nil {
			return fmt.Errorf("rollback files remain quarantined or staged; resume with %s: %w", j.resumeCommand(), err)
		}
		j.Phase = "starting"
		if err := j.save(); err != nil {
			return err
		}
	}
	if j.Phase == "complete" {
		say("Rollback already completed. The newer board remains at %s.", filepath.Join(rollbackRoot(j.Dir), "newer-board"))
		return nil
	}
	if j.Phase != "starting" {
		return errors.New("unrecognized rollback phase")
	}
	if err := j.startRestored(p); err != nil {
		return err
	}
	j.Phase = "complete"
	if err := j.save(); err != nil {
		return err
	}
	say("Restored build %s from serial %d. The newer board is at %s.", j.Version, j.Saved.Serial,
		filepath.Join(rollbackRoot(j.Dir), "newer-board"))
	say("The newer payload is at %s.", filepath.Join(j.Native, "newer-payload"))
	if j.AppStage != "" {
		say("The newer app bundle is at %s.", filepath.Join(j.AppStage, "newer.app"))
	}
	return nil
}

func (j *rollbackJournal) beginSwap(p *plan) error {
	if err := fenceRollbackSupervisor(p); err != nil {
		return err
	}
	unlock, err := paths.LockBoardDirectory(j.Dir)
	if err != nil {
		return err
	}
	defer unlock()
	_, current, err := rollbackCheck(p, j.Installed, j.Dir, true)
	if err != nil || current.Cut.Node != j.Current.Node || current.Cut.Serial != j.Current.Serial ||
		current.Cut.Head != j.Current.Head {
		return errors.Join(errRollbackHeadChanged, err)
	}
	if err := writeRollbackSwitchMarker(j.Dir); err != nil {
		return err
	}
	j.Phase = "swapping"
	return j.save()
}

func (j *rollbackJournal) recoverUnchanged(p *plan, cause error) error {
	// A prepared journal has never moved either generation. Restore the
	// original supervisor before accepting another preview and confirmation.
	if err := clearRollbackSwitchMarker(j.Dir); err != nil {
		return errors.Join(cause, err)
	}
	if j.WasRunning {
		if err := startRollbackService(p); err != nil {
			return errors.Join(cause, fmt.Errorf("restart the unchanged installation: %w", err))
		}
		if err := confirmRollbackService(j.Dir, j.Current.Node, j.Current.Serial, j.Replaced, p.launchFailure); err != nil {
			return errors.Join(cause, err)
		}
	}
	var cleanup error
	for _, dir := range []string{rollbackRoot(j.Dir), j.Native, j.AppStage} {
		if dir != "" {
			cleanup = errors.Join(cleanup, os.RemoveAll(dir)) // Prepared staging only; the active pair is untouched.
		}
	}
	return errors.Join(fmt.Errorf("%w; the installation is unchanged, run a fresh preview", cause), cleanup)
}

func (j *rollbackJournal) swap() error {
	board := j.Moves[len(j.Moves)-1]
	release, err := lockRollbackBoards(board)
	if err != nil {
		return err
	}
	defer release()
	if err := board.fenceCopies(j.Current, j.Saved); err != nil {
		return err
	}
	for _, move := range j.Moves {
		if err := move.apply(); err != nil {
			return err
		}
	}
	if err := j.verifyPreviousPair(filepath.Dir(j.Installed)); err != nil {
		return err
	}
	_, _, err = boardbackup.ReplayUpgradeCut(j.Dir, j.Saved)
	return err
}

func (j *rollbackJournal) verifyPreviousPair(dir string) error {
	for name, expected := range map[string]string{"dibd": j.PreviousDaemon, "dibs": j.PreviousCLI} {
		if got, err := upgradeDigest(filepath.Join(dir, name)); err != nil || got != expected {
			return fmt.Errorf("rollback %s does not match the captured payload", name)
		}
	}
	return nil
}
