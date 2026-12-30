// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package harnessenv

import (
	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/procinfo"
)

// ClaudeProcessForHook observes a command hook through its bounded shell
// ancestry. Unlike a bridge, the command can be inside the hook's shell or
// command substitution. No asserted parent or environment value is trusted.
func ClaudeProcessForHook(peer int, started, session string) (SessionProcess, bool) {
	if peer <= 1 || started == "" || !core.LooksLikeThreadID(session) {
		return SessionProcess{}, false
	}
	first, err := procinfo.Inspect(peer)
	if err != nil || procinfo.Stamp(first.Start) != started {
		return SessionProcess{}, false
	}
	chain := []procinfo.Process{first}
	for range 8 {
		child := chain[len(chain)-1]
		parent, err := procinfo.Inspect(child.PPID)
		if err != nil || parent.PID <= 1 || parent.Start.After(child.Start) {
			break
		}
		chain = append(chain, parent)
		if !claudeSidecarMatches(parent, session) {
			continue
		}
		for _, process := range chain {
			if live, err := procinfo.SameProcess(process); err != nil || !live {
				return SessionProcess{}, false
			}
		}
		return SessionProcess{Session: session, PID: parent.PID, Start: parent.Start.UnixMilli()}, true
	}
	return SessionProcess{}, false
}
