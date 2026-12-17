// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package harnessenv

import (
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/procinfo"
)

// ClaudeDesktopSession is a host-local observation from the Desktop app's
// records and a live Claude Code process. Callers must record any binding
// change before relying on it on replay.
type ClaudeDesktopSession struct {
	App       string
	Process   SessionProcess
	KnownCLIs []string
}

// ClaudeDesktopProcessPresent checks both the app session and its known CLI
// IDs. New sidecars prove the process incarnation. For an older sidecar that
// names a live PID without a start stamp, the process may still be the app's,
// so that uncertainty prevents a cold-session alert.
func ClaudeDesktopProcessPresent(app string, cli ...string) bool {
	for sidecar := range claudeSessionSidecars {
		if sidecar.PID <= 1 || (sidecar.HostSessionID != app && !slices.Contains(cli, sidecar.SessionID)) {
			continue
		}
		if sidecar.ProcStart == "" {
			if processAlive.Alive(sidecar.PID) {
				return true
			}
		} else if _, live := liveClaudeDesktopProcess(sidecar); live {
			return true
		}
	}
	return false
}

// ObserveClaudeDesktop finds one live process for an app session. A hook
// supplies cli; a wake with existing app lineage supplies app. An app record
// may still name the old CLI while the live sidecar already names its successor.
func ObserveClaudeDesktop(app, cli string) ClaudeDesktopSession {
	if app == "" && !core.LooksLikeThreadID(cli) {
		return ClaudeDesktopSession{}
	}
	app, sidecars := claudeDesktopSidecars(app, cli)
	if !IsClaudeAppSession(app) {
		return ClaudeDesktopSession{}
	}
	observation := ClaudeDesktopSession{App: app}
	for _, sidecar := range sidecars {
		if sidecar.HostSessionID != app {
			continue
		}
		observation.KnownCLIs = append(observation.KnownCLIs, sidecar.SessionID)
		process, live := liveClaudeDesktopProcess(sidecar)
		if !live {
			continue
		}
		if observation.Process.PID != 0 {
			return ClaudeDesktopSession{} // competing processes for this app identity
		}
		observation.Process = process
	}
	if observation.Process.PID == 0 || (cli != "" && observation.Process.Session != cli) {
		return ClaudeDesktopSession{}
	}
	dir := claudeSupportDir()
	if dir == "" {
		return observation
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*", "*", app+".json"))
	for _, path := range files {
		if record, ok := readClaudeRecord(path); ok && record.SessionID == app {
			observation.KnownCLIs = append(observation.KnownCLIs, record.CLISessionID)
			observation.KnownCLIs = append(observation.KnownCLIs, record.PriorCLISessionIDs...)
		}
	}
	return observation
}

func claudeDesktopSidecars(app, cli string) (string, []claudeSessionSidecar) {
	var sidecars []claudeSessionSidecar
	for sidecar := range claudeSessionSidecars {
		if sidecar.Entrypoint != "claude-desktop" || !IsClaudeAppSession(sidecar.HostSessionID) ||
			!core.LooksLikeThreadID(sidecar.SessionID) {
			continue
		}
		if cli != "" && sidecar.SessionID == cli {
			if app != "" && app != sidecar.HostSessionID {
				return "", nil
			}
			app = sidecar.HostSessionID
		}
		sidecars = append(sidecars, sidecar)
	}
	return app, sidecars
}

func liveClaudeDesktopProcess(sidecar claudeSessionSidecar) (SessionProcess, bool) {
	if sidecar.PID <= 1 || sidecar.filename != strconv.Itoa(sidecar.PID)+".json" || sidecar.ProcStart == "" {
		return SessionProcess{}, false
	}
	process, err := procinfo.Inspect(sidecar.PID)
	if err != nil || procinfo.Stamp(process.Start) != strings.Join(strings.Fields(sidecar.ProcStart), " ") {
		return SessionProcess{}, false
	}
	return SessionProcess{Session: sidecar.SessionID, PID: process.PID, Start: process.Start.UnixMilli()}, true
}
