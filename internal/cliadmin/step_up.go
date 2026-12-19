// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package cliadmin

import (
	"encoding/json"
	"path"
)

// StepUpHeader requests confirmation for the original privileged CLI operation.
const StepUpHeader = "X-Dibs-CLI-Step-Up"

// MockedPresenceHeader identifies simulated confirmation in dev responses.
const MockedPresenceHeader = "X-Dibs-CLI-Presence-Mocked"

// StepUpMaxBody bounds a request whose arguments the gate must inspect first.
const StepUpMaxBody = 4096

// StepUpCommand classifies protected operations by their route and the same
// typed fields the actual handlers use. A label supplied by the CLI cannot
// turn a protected operation into routine session use.
func StepUpCommand(route string, body []byte) (string, error) {
	switch path.Clean(route) {
	case "/api/admin/desktop-approvals":
		var input struct{ Enabled *bool }
		if err := json.Unmarshal(body, &input); err != nil {
			return "", err
		}
		if input.Enabled != nil && !*input.Enabled {
			return "dibs desktop-approvals off", nil
		}
	case "/api/admin/role":
		var input struct{ Role string }
		if err := json.Unmarshal(body, &input); err != nil {
			return "", err
		}
		if input.Role == "admin" {
			return "dibs admin admin", nil
		}
	case "/api/admin/host-credentials", "/api/admin/service-senders":
		var input struct{ Action string }
		if err := json.Unmarshal(body, &input); err != nil {
			return "", err
		}
		if input.Action == "revoke" {
			if path.Clean(route) == "/api/admin/service-senders" {
				return "dibs service revoke", nil
			}
			return "dibs host revoke", nil
		}
	}
	return "", nil
}

// HasStepUpActions reports which routes must inspect a CLI request's body.
func HasStepUpActions(route string) bool {
	switch path.Clean(route) {
	case "/api/admin/desktop-approvals", "/api/admin/role", "/api/admin/host-credentials", "/api/admin/service-senders":
		return true
	}
	return false
}
