// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

// Package cliadmin defines the private IPC protocol for CLI admin sessions.
package cliadmin

import (
	"encoding/hex"
	"regexp"
)

// Control endpoint and headers shared by the local CLI and daemon.
const (
	Path          = "/api/cli-admin/session"
	Header        = "X-Dibs-CLI-Admin"
	CommandHeader = "X-Dibs-CLI-Command"
	CodeHeader    = "X-Dibs-Presence-Code"
)

// Grant is the response after the daemon obtained human confirmation.
type Grant struct {
	Token  string `json:"token"`
	Mocked bool   `json:"mocked,omitempty"`
}

// ValidToken checks the expected 32-byte hexadecimal wire representation.
func ValidToken(token string) bool {
	var data [32]byte
	if len(token) != hex.EncodedLen(len(data)) {
		return false
	}
	_, err := hex.Decode(data[:], []byte(token))
	return err == nil
}

// A command label is descriptive only. Allow only actual command shapes and
// a short public host label, so IPC callers cannot write their own sheet text.
var commandShape = regexp.MustCompile(`^dibs (` +
	`admin (admin|coordinator|member|may-relocate|may-not-relocate|prune|relocate)|` +
	`host (list|revoke|add( [A-Za-z0-9][A-Za-z0-9_.-]{0,39})?)|` +
	`service (add|remint|list|revoke)|` +
	`link (list|discover|fingerprint|create|accept|retry|revoke|propose|accept-hive|retry-hive)|` +
	`invite (create|list|revoke)|doctor --links|desktop-approvals (on|off|status))$`)

// ValidCommand allows the bounded description printed on the biometric sheet.
func ValidCommand(command string) bool { return commandShape.MatchString(command) }
