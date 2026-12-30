// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/procinfo"
)

type nativeEvidence uint8

const (
	nativeUnknown nativeEvidence = iota
	nativeCurrent
	nativeRevoked
)

// withheld is why nothing may be read or written now. A revoked mailbox has
// nothing left to say here; an unknown one keeps its arrival for later.
func (n nativeEvidence) withheld() error {
	if n == nativeUnknown {
		return errWakeIdentityUnknown
	}
	return nil
}

// Unreadable or incomplete evidence grants no write, but cannot establish a
// change of owner. Only a positive contradiction retires retained qualification.
func (p *nativeMailboxProof) standing(client *http.Client) nativeEvidence {
	if p == nil {
		return nativeCurrent
	}
	if p.pid != os.Getpid() || p.started != bridgeStarted() || remoteSession ||
		!localtransport.Supported() || !clientIs("claude") {
		return nativeRevoked
	}
	if parent := p.parentStanding(); parent != nativeCurrent {
		return parent
	}
	transport, ok := client.Transport.(*bridgeDirectoryTransport)
	if !ok {
		return nativeRevoked
	}
	where, err := credentialRouteFor(transport.route)
	if err != nil {
		return nativeUnknown
	}
	if !p.matchesRoute(where) {
		return nativeRevoked
	}
	if lane := p.laneStanding(where.profile.dir); lane != nativeCurrent {
		return lane
	}
	return p.custodyStanding(where)
}

func (p *nativeMailboxProof) parentStanding() nativeEvidence {
	home, err := os.UserHomeDir()
	if err != nil {
		return nativeUnknown
	}
	self, err := procinfo.Inspect(p.pid)
	if err != nil {
		return nativeUnknown
	}
	if self.PPID <= 1 || procinfo.Stamp(self.Start) != p.started {
		return nativeRevoked
	}
	parent, err := procinfo.Inspect(self.PPID)
	if err != nil {
		return nativeUnknown
	}
	if parent.Start.After(self.Start) {
		return nativeRevoked
	}
	path := filepath.Join(home, ".claude", "sessions", strconv.Itoa(parent.PID)+".json")
	if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() {
		return nativeUnknown
	}
	raw, err := os.ReadFile(path) //nolint:gosec // own observed parent PID, never caller input
	if err != nil {
		return nativeUnknown
	}
	if side := p.sidecarStanding(raw, parent); side != nativeCurrent {
		return side
	}
	live, err := procinfo.SameProcess(self)
	if err != nil {
		return nativeUnknown
	}
	if !live {
		return nativeRevoked
	}
	return nativeCurrent
}

func (p *nativeMailboxProof) sidecarStanding(raw []byte, parent procinfo.Process) nativeEvidence {
	var side struct {
		PID       int    `json:"pid"`
		SessionID string `json:"sessionId"`
		Started   string `json:"procStart"`
	}
	if json.Unmarshal(raw, &side) != nil {
		return nativeUnknown
	}
	if side.SessionID != "" && side.SessionID != p.physical || side.PID != 0 && side.PID != parent.PID ||
		side.Started != "" && strings.Join(strings.Fields(side.Started), " ") != procinfo.Stamp(parent.Start) {
		return nativeRevoked
	}
	if side.PID <= 1 || side.SessionID == "" || side.Started == "" {
		return nativeUnknown
	}
	return nativeCurrent
}

func (p *nativeMailboxProof) laneStanding(dir string) nativeEvidence {
	raw, err := localtransport.ReadPrivateSingleFile(filepath.Join(principalDirectory(dir), "lane-"+p.physical))
	var lane principalLane
	if err != nil || json.Unmarshal(raw, &lane) != nil || lane.PID <= 1 || lane.Start == "" {
		return nativeUnknown
	}
	if lane.PID != p.pid || lane.Start != p.started {
		return nativeRevoked
	}
	return nativeCurrent
}

func (p *nativeMailboxProof) custodyStanding(where bridgeCredentialRoute) nativeEvidence {
	// The normal reader treats a missing file as an empty first-use cache.
	// For an already qualified route, that absence is unknown, not revocation.
	raw, err := localtransport.ReadPrivateSingleFile(filepath.Join(where.profile.dir, scopedNonceStore))
	var values map[string]string
	if err != nil || json.Unmarshal(raw, &values) != nil || values == nil {
		return nativeUnknown
	}
	record, err := where.store("claude:" + p.physical).recordIn(values)
	if errors.Is(err, errCredentialBoardChanged) {
		return nativeRevoked
	}
	if err != nil || record.Nonce == "" {
		return nativeUnknown
	}
	if p.saved != nil {
		if p.savedWakeMatches(record, where) {
			return nativeCurrent
		}
		return nativeRevoked
	}
	// A rejected former primary can have no current agent/token while a
	// separately opened explicit mailbox already has its own valid custody.
	if sameBridgeCredential(record.Token, p.token) || record.Explicit[fmtNonceDigest(p.token)] == p.agent {
		return nativeCurrent
	}
	if record.Agent == "" || record.Token == "" {
		return nativeUnknown
	}
	return nativeRevoked
}

func (p *nativeMailboxProof) matchesRoute(where bridgeCredentialRoute) bool {
	if p.retainedAuthority != "" {
		return where.board == p.retainedBoard && where.activation() == p.retainedAuthority
	}
	return where == p.route
}

func (p *nativeMailboxProof) boardAuthority() (string, string) {
	if p.retainedAuthority != "" {
		return p.retainedBoard, p.retainedAuthority
	}
	return p.route.board, p.route.activation()
}
