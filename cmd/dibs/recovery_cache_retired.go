// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

type retiredRecoveryName struct {
	Name   string `json:"name"`
	Backup string `json:"backup"`
	SHA256 string `json:"sha256"`
}

type retiredRecoveryError struct{ marker retiredRecoveryName }

func (e *retiredRecoveryError) Error() string {
	return "saved recovery access for this registered name was retired; provide your existing nonce explicitly " +
		"or ask the administrator to restore the private recovery copy"
}

func (e *retiredRecoveryError) hint() string {
	return "This registration was not sent and no second seat was created. " +
		"Supply your existing nonce or configured DIBS_AGENT_NONCE. " +
		"The administrator can add missing original rows with dibs recovery-cache --restore " + shellArg(e.marker.Backup) +
		" (use the full private-copy path beside the cache). A retained value is not a credential offered to another scope."
}

func readRetiredRecoveryName(all map[string]string, name string) (retiredRecoveryName, bool, error) {
	raw, present := all[retiredNamePrefix+name]
	if !present {
		return retiredRecoveryName{}, false, nil
	}
	var marker retiredRecoveryName
	if json.Unmarshal([]byte(raw), &marker) != nil || marker.Name != name ||
		filepath.Base(marker.Backup) != marker.Backup ||
		!strings.HasPrefix(marker.Backup, recoveryCacheBackupPrefix) || len(marker.SHA256) != 64 {
		return marker, true, errors.New("the retirement marker is unknown or damaged; " +
			"keep it and ask the administrator to review the recovery copy")
	}
	if _, err := hex.DecodeString(marker.SHA256); err != nil {
		return marker, true, errors.New("the retirement marker has an invalid recovery-copy identity")
	}
	return marker, true, nil
}

func checkExistingRetirement(all map[string]string, name string) error {
	_, _, err := readRetiredRecoveryName(all, name)
	return err
}

func refuseRetiredRecovery(all map[string]string, project, role, name, chosen string) error {
	if chosen != "" || len(nonceCandidatesIn(all, project, name)) > 0 {
		return nil
	}
	marker, present, err := readRetiredRecoveryName(all, role)
	if err != nil {
		return fmt.Errorf("saved access was retired: %w", err)
	}
	if present {
		return &retiredRecoveryError{marker: marker}
	}
	return nil
}
