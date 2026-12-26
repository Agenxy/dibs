// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/boardbackup"
	"github.com/agenxy/dibs/internal/hostidentity"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/supgang"
)

const (
	relocationPendingFile = "relocation-pending.json"
	ledgerHostMachineFile = "ledger_host_machine"
)

// This is an intent, not identity authority. Every retry re-proves TargetHost
// using machine-local authority or independently observed live identity.
type pendingRelocation struct {
	Version           int      `json:"version"`
	FromMachine       string   `json:"from_machine"`
	ToMachine         string   `json:"to_machine"`
	FromHosts         []string `json:"from_hosts"`
	DepartedHosts     []string `json:"departed_hosts"`
	TargetHost        string   `json:"target_host,omitempty"`
	LedgerHostMachine string   `json:"ledger_host_machine,omitempty"`
}

func relocationRecoveryError(dir string, cause error) error {
	quoted := "'" + strings.ReplaceAll(dir, "'", "'\\''") + "'"
	return fmt.Errorf("relocation at %s is not safe to serve: %w. Keep the other hub fenced; "+
		"verify its machine authority with dibs host bind --from <its-original-profile>, then "+
		"run dibd -relocate -dir %s on the intended computer; "+
		"do not delete %s or use -unfence to bypass it", dir, cause, quoted, relocationPendingFile)
}

func readPendingRelocation(dir string) (*pendingRelocation, error) {
	path := filepath.Join(dir, relocationPendingFile)
	// #nosec G703 -- fixed identity file in the selected private board.
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > 64<<10 {
		return nil, errors.New("pending relocation is not a bounded regular file")
	}
	data, err := localtransport.ReadPrivateFile(path)
	if err != nil {
		return nil, err
	}
	var pending pendingRelocation
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&pending); err != nil {
		return nil, err
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return nil, errors.New("pending relocation contains trailing data")
	}
	if err := validatePendingRelocation(data, &pending); err != nil {
		return nil, err
	}
	return &pending, nil
}

func validatePendingRelocation(data []byte, pending *pendingRelocation) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	for _, name := range []string{"version", "from_machine", "to_machine", "from_hosts", "departed_hosts"} {
		value, exists := fields[name]
		if !exists || bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return fmt.Errorf("pending relocation is missing %s", name)
		}
	}
	if pending.Version != 1 || len(pending.FromHosts) == 0 {
		return errors.New("pending relocation has no supported version or source host ids")
	}
	if pending.LedgerHostMachine != "" && !isRelocationFingerprint(pending.LedgerHostMachine) {
		return errors.New("pending relocation contains an invalid original host fingerprint")
	}
	for _, id := range append(slices.Clone(pending.FromHosts), pending.DepartedHosts...) {
		if id == "" || len(id) > 256 || strings.ContainsAny(id, " \t\r\n\x00") {
			return errors.New("pending relocation contains an invalid host id")
		}
	}
	return nil
}

func checkPendingRelocationStart(dir string, relocate bool) error {
	pending, err := readPendingRelocation(dir)
	if err != nil {
		return relocationRecoveryError(dir, err)
	}
	if pending != nil && !relocate {
		return relocationRecoveryError(dir, errors.New("pending relocation must be completed first"))
	}
	return nil
}

func establishRelocationAuthority(
	dir, ledgerNode, recorded, here string, pending *pendingRelocation,
) (*pendingRelocation, string, error) {
	pending, err := relocationIntent(dir, ledgerNode, recorded, here, pending)
	if err != nil {
		return nil, "", relocationRecoveryError(dir, err)
	}
	freshHost, bound, err := freshRelocationHost(dir, ledgerNode)
	if err != nil {
		return nil, "", err
	}
	if slices.Contains(pending.FromHosts, freshHost) {
		cause := errors.New("destination authority names the computer this board is leaving")
		return nil, "", relocationRecoveryError(dir, cause)
	}
	if pending.TargetHost != "" && pending.TargetHost != freshHost {
		cause := errors.New("destination authority no longer matches the interrupted relocation")
		return nil, "", relocationRecoveryError(dir, cause)
	}
	identityFile := "host_id"
	if !bound {
		// A verified live legacy identity bootstraps durable local authority.
		// Commit it before changing anything in the copied board.
		if err := hostidentity.Bind(ledgerNode, freshHost, []string{dir}); err != nil {
			return nil, "", relocationRecoveryError(dir, err)
		}
		identityFile = supgang.NodeIDFile
	}
	pending.TargetHost = freshHost
	return pending, identityFile, nil
}

func applyRelocation(dir, ledgerNode, identityFile string, pending *pendingRelocation) ([]string, error) {
	data, err := json.Marshal(pending)
	if err != nil {
		return nil, err
	}
	if err := validatePendingRelocation(data, pending); err != nil {
		return nil, relocationRecoveryError(dir, err)
	}
	// This durable fence comes FIRST. Every normal start, even -check and
	// -unfence, refuses until finishRelocation removes it LAST.
	if err := writeRelocationFile(dir, relocationPendingFile, data); err != nil {
		return nil, relocationRecoveryError(dir, err)
	}
	if pending.LedgerHostMachine != "" {
		if err := writeRelocationFile(dir, ledgerHostMachineFile, []byte(pending.LedgerHostMachine+"\n")); err != nil {
			return nil, relocationRecoveryError(dir, err)
		}
	}
	departed := slices.Clone(pending.DepartedHosts)
	for _, id := range pending.FromHosts {
		departed = appendID(departed, id)
	}
	// The destination was independently verified. The ledger node is a
	// local alias only on the computer that first served the ledger.
	returningToLedgerHost := pending.LedgerHostMachine != "" && pending.LedgerHostMachine == pending.ToMachine
	departed = slices.DeleteFunc(departed, func(id string) bool {
		return id == pending.TargetHost || (returningToLedgerHost && id == ledgerNode)
	})
	if err := writeRelocationFile(dir, departedFile, []byte(strings.Join(departed, "\n")+"\n")); err != nil {
		return nil, relocationRecoveryError(dir, err)
	}
	for _, name := range []string{supgang.NodeIDFile, "host_id", supgang.PendingNodeIDFile} {
		if err := removeRelocationFile(dir, name); err != nil {
			return nil, relocationRecoveryError(dir, err)
		}
	}
	if err := writeRelocationFile(dir, identityFile, []byte(pending.TargetHost+"\n")); err != nil {
		return nil, relocationRecoveryError(dir, err)
	}
	if err := writeRelocationFile(dir, machineFile, []byte(pending.ToMachine+"\n")); err != nil {
		return nil, relocationRecoveryError(dir, err)
	}
	return departed, nil
}

func relocationIntent(dir, node, recorded, here string, pending *pendingRelocation) (*pendingRelocation, error) {
	if pending != nil {
		return pending, nil // Never re-derive source ids after removals.
	}
	prior, err := relocationDepartedHosts(dir)
	if err != nil {
		return nil, err
	}
	from, err := departureHostIDs(dir, node, prior)
	if err != nil {
		return nil, err
	}
	origin, err := relocationIdentityFile(dir, ledgerHostMachineFile)
	if err != nil {
		return nil, err
	}
	// Only the first departure establishes which computer owns the legacy
	// ledger alias. A copy that already moved may be missing this metadata.
	if origin == "" && len(prior) == 0 && isRelocationFingerprint(recorded) {
		origin = recorded
	}
	return &pendingRelocation{
		Version: 1, FromMachine: recorded, ToMachine: here,
		FromHosts: from, DepartedHosts: append([]string{}, prior...),
		LedgerHostMachine: origin,
	}, nil
}

func isRelocationFingerprint(value string) bool {
	if len(value) != 32 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

// Absence is a known empty set. An unreadable or non-regular record is NOT:
// treating it as empty would turn a repeated relocation into a first move.
func relocationIdentityFile(dir, name string) (string, error) {
	path := filepath.Join(dir, name)
	// #nosec G703 -- fixed identity file in the selected private board.
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Size() > 64<<10 {
		return "", fmt.Errorf("%s is not a bounded regular identity file", name)
	}
	data, err := localtransport.ReadPrivateFile(path)
	return strings.TrimSpace(string(data)), err
}

func relocationDepartedHosts(dir string) ([]string, error) {
	data, err := relocationIdentityFile(dir, departedFile)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, id := range strings.Split(data, "\n") {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if len(id) > 256 || strings.ContainsAny(id, " \t\r\n\x00") {
			return nil, errors.New("departed host record contains an invalid id")
		}
		ids = appendID(ids, id)
	}
	return ids, nil
}

func freshRelocationHost(dir, board string) (string, bool, error) {
	bound, err := hostidentity.Bound(board)
	if err != nil {
		return "", false, relocationRecoveryError(dir, err)
	}
	if bound != "" {
		return bound, true, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	identity, err := supgang.Status(ctx)
	if err == nil && identity.Service != "running" {
		err = fmt.Errorf("local Supgang did not confirm a running service (service=%q)", identity.Service)
	}
	if err != nil {
		cause := errors.New("no verified destination host authority")
		return "", false, relocationRecoveryError(dir, cause)
	}
	return identity.NodeID, false, nil
}

// Called in startup after identity is fixed, before Run/renameHost can write
// an op and before any listener accepts a connection.
func finishRelocation(dir, host string) error {
	pending, err := readPendingRelocation(dir)
	if err != nil {
		return relocationRecoveryError(dir, err)
	}
	if pending == nil {
		return nil
	}
	if pending.TargetHost == "" || pending.TargetHost != host {
		cause := fmt.Errorf("host identity changed during relocation: proved %s, settled %s", pending.TargetHost, host)
		return relocationRecoveryError(dir, cause)
	}
	relocationCheckpoint("identity-settled")
	if err := boardbackup.FinishRestore(dir); err != nil {
		return relocationRecoveryError(dir, err)
	}
	if err := removeRelocationFile(dir, relocationPendingFile); err != nil {
		return relocationRecoveryError(dir, err)
	}
	return nil
}

// A no-op in shipped builds. A CLI fault fixture overlays ONLY this function
// with os.Exit at one named completed filesystem step; it does not replace the
// transaction or invoke setters by hand.
func relocationCheckpoint(string) {}

func writeRelocationFile(dir, name string, data []byte) error {
	f, err := os.CreateTemp(dir, ".relocation-")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }() // #nosec G703 -- temporary file created above
	_, err = f.Write(data)
	if err == nil {
		relocationCheckpoint(name + ":temp-written")
		err = f.Sync()
	}
	if err == nil {
		relocationCheckpoint(name + ":temp-synced")
	}
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	// #nosec G703 -- fixed relocation filename in the checked board directory.
	if err := os.Rename(f.Name(), filepath.Join(dir, name)); err != nil {
		return err
	}
	relocationCheckpoint(name + ":renamed")
	if err := syncRelocationDirectory(dir); err != nil {
		return err
	}
	relocationCheckpoint(name + ":durable")
	return nil
}

func removeRelocationFile(dir, name string) error {
	// #nosec G703 -- fixed transaction or restore marker in the checked board.
	if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	relocationCheckpoint(name + ":removed")
	if err := syncRelocationDirectory(dir); err != nil {
		return err
	}
	relocationCheckpoint(name + ":remove-durable")
	return nil
}

func syncRelocationDirectory(dir string) error {
	if runtime.GOOS == "windows" {
		return nil // Windows does not support directory-handle fsync.
	}
	// #nosec G304 G703 -- the validated, operator-selected board directory.
	directory, err := os.Open(dir)
	if err != nil {
		return err
	}
	err = directory.Sync()
	if errors.Is(err, os.ErrInvalid) {
		err = nil
	}
	return errors.Join(err, directory.Close())
}
