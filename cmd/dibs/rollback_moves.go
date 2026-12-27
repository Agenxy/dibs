// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/agenxy/dibs/internal/boardbackup"
	"github.com/agenxy/dibs/internal/paths"
	"github.com/agenxy/dibs/internal/selfupdate"
)

func rollbackExists(path string) (bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() && !info.IsDir() {
		return false, fmt.Errorf("rollback path is a link or special file: %s", path)
	}
	return true, nil
}

func inspectRollbackMove(live, old, staged string) (rollbackMove, error) {
	move := rollbackMove{Live: live, Old: old, Staged: staged}
	var err error
	move.HadOld, err = rollbackExists(live)
	if err != nil {
		return move, err
	}
	move.HasNew, err = rollbackExists(staged)
	return move, err
}

// Every rename has a private, fixed destination. After a process dies between
// renames, their presence identifies the completed prefix without replaying a
// rename that would overwrite either payload.
func (m rollbackMove) apply() error {
	live, err := rollbackExists(m.Live)
	old, oldErr := rollbackExists(m.Old)
	next, nextErr := rollbackExists(m.Staged)
	if err := errors.Join(err, oldErr, nextErr); err != nil {
		return err
	}
	if !m.consistent(live, old, next) {
		return fmt.Errorf("rollback paths disagree with their journal for %s", m.Live)
	}
	if m.HadOld && !old {
		if !live || m.HasNew && !next {
			return fmt.Errorf("rollback source or staged replacement is missing for %s", m.Live)
		}
		if err := durableRollbackRename(m.Live, m.Old); err != nil {
			return err
		}
		live = false
	}
	if next {
		if live {
			return fmt.Errorf("rollback destination became occupied at %s", m.Live)
		}
		return durableRollbackRename(m.Staged, m.Live)
	}
	if live != m.HasNew {
		return fmt.Errorf("rollback state is incomplete at %s", m.Live)
	}
	return errors.Join(boardbackup.SyncDir(filepath.Dir(m.Live)), boardbackup.SyncDir(filepath.Dir(m.Old)))
}

func (m rollbackMove) consistent(live, old, next bool) bool {
	return (!old || m.HadOld) && (!next || m.HasNew) && (!old || !live || !next)
}

func durableRollbackRename(from, to string) error {
	if err := os.Rename(from, to); err != nil {
		return err
	}
	return errors.Join(boardbackup.SyncDir(filepath.Dir(from)), boardbackup.SyncDir(filepath.Dir(to)))
}

func (j *rollbackJournal) validMoves() bool {
	bin := filepath.Dir(j.Installed)
	root := rollbackRoot(j.Dir)
	if !rollbackNativeDir(j.Native, bin, ".dibs-rollback-") || len(j.Moves) < 3 {
		return false
	}
	board := j.Moves[len(j.Moves)-1]
	wantBoard := rollbackMove{
		Live: j.Dir, Old: filepath.Join(root, "newer-board"),
		Staged: filepath.Join(root, "restored-board"), HadOld: true, HasNew: true,
	}
	if board != wantBoard {
		return false
	}
	seen := make(map[string]bool)
	for _, move := range j.Moves[:len(j.Moves)-1] {
		name := filepath.Base(move.Live)
		if !slices.Contains(selfupdate.KnownPayload(), name) || seen[name] || !j.validPayloadMove(name, move) {
			return false
		}
		seen[name] = true
	}
	return seen["dibd"] && seen["dibs"] && (j.App == "" || seen["Dibs.app"])
}

func (j *rollbackJournal) validPayloadMove(name string, move rollbackMove) bool {
	bin := filepath.Dir(j.Installed)
	live := filepath.Join(bin, name)
	old := filepath.Join(j.Native, "newer-payload", name)
	staged := filepath.Join(j.Native, "incoming", name)
	if name == "Dibs.app" && j.App != "" {
		if !filepath.IsAbs(j.App) || filepath.Base(j.App) != name || !move.HasNew {
			return false
		}
		live = j.App
		if filepath.Dir(j.App) != bin {
			if !rollbackNativeDir(j.AppStage, filepath.Dir(j.App), ".dibs-rollback-app-") {
				return false
			}
			old, staged = filepath.Join(j.AppStage, "newer.app"), filepath.Join(j.AppStage, "previous.app")
		}
	}
	return move.Live == live && move.Old == old && move.Staged == staged &&
		(optionalUpgradePayload(name) || move.HadOld && move.HasNew)
}

func rollbackNativeDir(path, parent, prefix string) bool {
	return filepath.IsAbs(path) && filepath.Clean(path) == path &&
		filepath.Dir(path) == parent && strings.HasPrefix(filepath.Base(path), prefix)
}

func lockRollbackBoards(m rollbackMove) (func(), error) {
	var releases []func()
	release := func() {
		for _, f := range slices.Backward(releases) {
			f()
		}
	}
	for _, dir := range []string{m.Live, m.Staged} {
		exists, err := rollbackExists(dir)
		if err != nil {
			release()
			return nil, err
		}
		if !exists {
			continue
		}
		unlock, err := paths.LockBoardDirectory(dir)
		if err != nil {
			release()
			return nil, err
		}
		releases = append(releases, unlock)
		unlockNonces, err := lockScopedNonceStore(filepath.Join(dir, "harness-nonces.json"))
		if err != nil {
			release()
			return nil, err
		}
		releases = append(releases, unlockNonces)
	}
	return release, nil
}

func (m rollbackMove) fenceCopies(current, saved boardbackup.Manifest) error {
	old, err := rollbackExists(m.Old)
	if err != nil {
		return err
	}
	if !old {
		if err := boardbackup.QuarantineUpgradeBoard(m.Live, current); err != nil {
			return err
		}
	}
	staged, err := rollbackExists(m.Staged)
	if err != nil || !staged {
		return err
	}
	return boardbackup.QuarantineUpgradeBoard(m.Staged, saved)
}
