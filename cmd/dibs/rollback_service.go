// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"debug/buildinfo"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/boardbackup"
	"github.com/agenxy/dibs/internal/build"
	"github.com/agenxy/dibs/internal/paths"
	"github.com/agenxy/dibs/internal/procexec"
)

func readArtifactVersion(binary string) (string, error) {
	info, err := buildinfo.ReadFile(binary)
	if err != nil {
		return "", err
	}
	return build.ArtifactVersion(info)
}

func stageExternalRollbackApp(source, root string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	// #nosec G204 -- fixed native bundle copier and private staged paths.
	cmd := procexec.Command(ctx, "/usr/bin/ditto", source, filepath.Join(root, "previous.app"))
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("stage retained app bundle beside its install: %s: %w", strings.TrimSpace(string(out)), err)
	}
	return boardbackup.SyncDir(root)
}

func fenceRollbackSupervisor(p *plan) error {
	if p.running.unknown {
		return errors.New("cannot identify the local rollback writer")
	}
	if p.app != nil {
		if err := unregisterAppService(p.app.app); err != nil {
			return err
		}
	} else if p.unit != "" {
		if err := stopRollbackUnit(p.unit); err != nil {
			return err
		}
	}
	return p.doStop(p.dir)
}

func stopRollbackUnit(unit string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	switch runtime.GOOS {
	case "darwin":
		target := fmt.Sprintf("gui/%d/%s", os.Getuid(), strings.TrimSuffix(filepath.Base(unit), ".plist"))
		// #nosec G204 -- label from the service unit pinned to this board.
		cmd := procexec.Command(ctx, "launchctl", "bootout", target)
		if _, err := cmd.CombinedOutput(); err == nil {
			return nil
		}
		// #nosec G204 -- inspect the same user job after a possible earlier unload.
		query := procexec.Command(ctx, "launchctl", "print", target)
		out, err := query.CombinedOutput()
		if err != nil && strings.Contains(strings.ToLower(string(out)), "could not find service") {
			return nil
		}
		return fmt.Errorf("cannot prove launchd stopped %s: %s", target, strings.TrimSpace(string(out)))
	case "linux":
		// #nosec G204 -- the unit name is resolved from the selected board.
		cmd := procexec.Command(ctx, "systemctl", "--user", "stop", filepath.Base(unit))
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("cannot stop the rollback unit: %s: %w", strings.TrimSpace(string(out)), err)
		}
		return nil
	default:
		return errNoServiceManager
	}
}

func writeRollbackSwitchMarker(dir string) error {
	root := rollbackRoot(dir)
	path := filepath.Join(root, "switching")
	// #nosec G304 -- fixed name in the private rollback journal directory.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if errors.Is(err, os.ErrExist) {
		return boardbackup.SyncDir(root)
	}
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close(), boardbackup.SyncDir(root))
}

func clearRollbackSwitchMarker(dir string) error {
	root := rollbackRoot(dir)
	if err := os.Remove(filepath.Join(root, "switching")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return boardbackup.SyncDir(root)
}

func (j *rollbackJournal) startRestored(p *plan) error {
	if err := j.verifyPreviousPair(filepath.Dir(j.Installed)); err != nil {
		return err
	}
	if err := boardbackup.RecordQuarantinedBuild(j.Dir, j.Replaced); err != nil {
		return err
	}
	if err := finishRollbackRestore(j.Dir, j.Saved); err != nil {
		return err
	}
	if err := clearRollbackSwitchMarker(j.Dir); err != nil {
		return err
	}
	// The prepared plan can still describe the process we stopped. Only
	// a fresh registration can show that a prior resume started the board.
	observed := runningDaemon(j.Dir)
	if observed.unknown {
		return errors.New("cannot identify the restored board's writer; retry --resume-rollback")
	}
	if observed.pid == 0 {
		if err := startRollbackService(p); err != nil {
			return fmt.Errorf("restored service did not start; retry %s: %w", j.resumeCommand(), err)
		}
	}
	return confirmRollbackService(j.Dir, j.Saved.Node, j.Saved.Serial, j.Version, p.launchFailure)
}

func finishRollbackRestore(dir string, saved boardbackup.Manifest) error {
	// After an earlier successful resume there is no marker left and the
	// restarted daemon may already hold this lock for its lifetime.
	if _, err := os.Lstat(filepath.Join(dir, boardbackup.RestoreMarker)); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	unlock, err := paths.LockBoardDirectory(dir)
	if err != nil {
		return err
	}
	defer unlock()
	return boardbackup.FinishRollback(dir, saved)
}

func startRollbackService(p *plan) error {
	if p.app != nil {
		return p.startAppService()
	}
	if p.unit != "" {
		if reason := unitUnfitToRestart(p.unit, p.dir, p.installed); reason != "" {
			return fmt.Errorf("the rollback unit is no longer valid: %s", reason)
		}
		return restartUnit(p.unit)
	}
	return p.doStart(p.dir)
}

func confirmRollbackService(dir, node string, minimum uint64, version string, launchFailure func() error) error {
	probe := func(_ string) (fleet, error) {
		observed := runningDaemon(dir)
		if observed.unknown || observed.pid == 0 || observed.addr == "" {
			return fleet{}, errors.New("the daemon has not registered for the restored directory")
		}
		origin := originFor(replacementAddr(dir, observed.addr))
		var board boardView
		if err := getAt(origin, "/api/board", &board); err != nil {
			return fleet{}, err
		}
		info, err := daemonBuildAt(origin)
		if err != nil {
			return fleet{}, err
		}
		if board.Node != node || board.Serial < minimum || info.Version != version {
			return fleet{}, fmt.Errorf("%w: expected board %s at or after serial %d on build %s",
				errAppServiceWrongBoard, node, minimum, version)
		}
		return fleet{Serial: board.Serial, Agents: len(board.Agents)}, nil
	}
	_, err := waitForBoardProbe(runningDaemon(dir).addr, 90*time.Second, launchFailure, probe)
	return err
}
