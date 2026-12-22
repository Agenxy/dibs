// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/hostidentity"
	"github.com/agenxy/dibs/internal/ledger"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/machineid"
	"github.com/agenxy/dibs/internal/paths"
	"github.com/agenxy/dibs/internal/supgang"
)

type hostBindingEvidence struct {
	dir, board, host string
	joined           bool
}

func bindHostAuthority(args []string) error {
	if machineid.Fingerprint() == "" {
		return hostidentity.ErrNoFingerprint
	}
	if len(args) == 2 && args[0] == "--new-board" {
		return bindNewHostAuthority(args[1])
	}
	profiles, err := hostBindingProfiles(args)
	if err != nil {
		return err
	}
	var evidence []hostBindingEvidence
	for _, profile := range profiles {
		now, err := readHostBindingEvidence(profile, len(args) != 0)
		if err != nil {
			return fmt.Errorf("%s: %w", profile, err)
		}
		if len(evidence) != 0 {
			first := evidence[0]
			if first.board != now.board || first.host != now.host {
				return fmt.Errorf("profiles disagree: %s reports board %q and host %q, while %s reports board %q and host %q",
					first.dir, first.board, first.host, now.dir, now.board, now.host)
			}
		}
		evidence = append(evidence, now)
	}
	chosen := evidence[0]
	if err := hostidentity.Bind(chosen.board, chosen.host, profiles); err != nil {
		return err
	}
	for _, profile := range evidence {
		if profile.joined {
			if err := publishJoinedHostEvidence(profile); err != nil {
				return fmt.Errorf("host bound, but %s could not remember the joined board; retry dibs host bind: %w",
					profile.dir, err)
			}
		}
	}
	fmt.Printf("Bound this computer's existing host ID %s to board %s.\n", chosen.host, chosen.board)
	return nil
}

func hostBindingProfiles(args []string) ([]string, error) {
	const usage = "use dibs host bind with --from <profile> for each selected profile"
	if len(args) == 0 {
		return []string{paths.DataDir()}, nil
	}
	var profiles []string
	for len(args) > 0 {
		if len(args) < 2 || args[0] != "--from" || args[1] == "" {
			return nil, errors.New(usage)
		}
		profile, err := filepath.Abs(args[1])
		if err != nil {
			return nil, err
		}
		profiles = append(profiles, profile)
		args = args[2:]
	}
	return profiles, nil
}

func readHostBindingEvidence(dir string, named bool) (hostBindingEvidence, error) {
	if err := localtransport.CheckDirectoryBoundary(dir); err != nil {
		return hostBindingEvidence{}, err
	}
	joined, err := joinedHostProfile(dir)
	if err != nil {
		return hostBindingEvidence{}, err
	}
	if joined {
		if err := checkJoinedBindingMachine(dir, named); err != nil {
			return hostBindingEvidence{}, err
		}
		return readJoinedHostBinding(dir)
	}
	return readLocalHostBinding(dir)
}

func checkJoinedBindingMachine(dir string, named bool) error {
	data, err := localtransport.ReadPrivateFile(filepath.Join(dir, "machine"))
	if errors.Is(err, os.ErrNotExist) && named {
		return nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return errors.New("this joined profile predates machine recording; " +
			"name it explicitly with dibs host bind --from <profile>")
	}
	if err != nil || strings.TrimSpace(string(data)) != machineid.Fingerprint() {
		return errors.New("this joined profile does not belong to this computer")
	}
	return nil
}

func publishJoinedHostEvidence(profile hostBindingEvidence) error {
	if err := publishProfileFile(profile.dir, hostidentity.JoinedBoardFile, profile.board+"\n"); err != nil {
		return err
	}
	return publishProfileFile(profile.dir, "machine", machineid.Fingerprint()+"\n")
}

func readJoinedHostBinding(dir string) (hostBindingEvidence, error) {
	raw, err := localtransport.ReadPrivateFile(filepath.Join(dir, "host_id"))
	host := strings.TrimSpace(string(raw))
	if err != nil || host == "" {
		return hostBindingEvidence{}, errors.New("joined profile has no host_id; use the enrolled profile")
	}
	profile, err := bridgeProfileAt(dir)
	if err != nil {
		return hostBindingEvidence{}, err
	}
	target := resolveBoardOrigin(profile.base, profile.peer)
	board, err := verifyJoinHost(dir, target, host)
	if err != nil {
		return hostBindingEvidence{}, err
	}
	return hostBindingEvidence{dir: dir, board: strings.TrimSpace(board), host: host, joined: true}, nil
}

func readLocalHostBinding(dir string) (hostBindingEvidence, error) {
	data, err := localtransport.ReadPrivateFile(filepath.Join(dir, "machine"))
	if err != nil || strings.TrimSpace(string(data)) != machineid.Fingerprint() {
		return hostBindingEvidence{}, errors.New("this board has no serving record for this computer; " +
			"select its original local or joined profile")
	}
	data, err = localtransport.ReadPrivateFile(filepath.Join(dir, "node_id"))
	board := strings.TrimSpace(string(data))
	if err != nil || board == "" {
		return hostBindingEvidence{}, errors.New("this profile has no local board node ID; choose the board directory")
	}
	host, err := existingLocalHostID(dir, board)
	if err != nil {
		return hostBindingEvidence{}, err
	}
	return hostBindingEvidence{dir: dir, board: board, host: host}, nil
}

func existingLocalHostID(dir, board string) (string, error) {
	for _, name := range []string{supgang.NodeIDFile, "host_id"} {
		data, err := localtransport.ReadPrivateFile(filepath.Join(dir, name))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if id := strings.TrimSpace(string(data)); err == nil && id != "" {
			return id, nil
		}
		return "", fmt.Errorf("cannot read existing host identity %s; inspect it before binding", name)
	}
	return board, nil
}

// --new-board names a stopped copy whose board ID this computer is joining
// for the first time. Its saved host IDs are evidence about the source.
func bindNewHostAuthority(staged string) error {
	if err := localtransport.CheckDirectoryBoundary(staged); err != nil {
		return err
	}
	if !hostidentity.ForeignProfile(staged) {
		return errors.New("--new-board needs a stopped board copy from another computer; " +
			"use --from for your existing profile")
	}
	board := hostidentity.ProfileBoard(staged)
	if board == "" {
		return errors.New("the stopped copy has no verified board node ID")
	}
	if _, err := ledger.VerifiedSerial(filepath.Join(staged, "ledger.jsonl")); err != nil {
		return fmt.Errorf("verify the stopped board copy before binding: %w", err)
	}
	if saved, err := hostidentity.Bound(board); err != nil || saved != "" {
		if err == nil {
			fmt.Printf("This computer is already bound as host ID %s for board %s.\n", saved, board)
		}
		return err
	}
	here := paths.DataDir()
	if err := requireNoLocalHostEvidence(here); err != nil {
		return err
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return err
	}
	id := hex.EncodeToString(nonce[:])
	if err := hostidentity.Bind(board, id, []string{staged}); err != nil {
		return err
	}
	fmt.Printf("Created and bound a new host ID %s for board %s on this computer.\n", id, board)
	return nil
}

func requireNoLocalHostEvidence(here string) error {
	for _, name := range []string{
		"node_id", "host_id", "machine", joinedHostMode, supgang.NodeIDFile, supgang.PendingNodeIDFile,
	} {
		if _, err := os.Lstat(filepath.Join(here, name)); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("the local profile has existing or unreadable identity evidence at %s; "+
				"inspect it and use dibs host bind --from <profile>", filepath.Join(here, name))
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if id, err := supgang.Status(ctx); err == nil && id.NodeID != "" {
		return errors.New("this computer already has a Supgang identity; " +
			"use the live identity for relocation or bind the existing profile")
	}
	return nil
}

func (d *diagnosis) checkHostAuthority(dir string) {
	board := hostidentity.ProfileBoard(dir)
	joined, _ := joinedHostProfile(dir)
	if board == "" {
		if joined {
			d.warn("the joined profile has no verified machine-local board binding",
				"run dibs host bind --from <this-joined-profile> before moving the board")
		} else if _, err := os.Lstat(filepath.Join(dir, "node_id")); !errors.Is(err, os.ErrNotExist) {
			d.warn("the local board node ID could not be verified", "inspect node_id and run dibs host bind before relocating")
		}
		return
	}
	host, err := hostidentity.Bound(board)
	switch {
	case err != nil:
		d.warn("machine authority could not be verified: "+err.Error(), "inspect this profile and run dibs host bind")
	case host == "":
		d.warn("this computer has no machine-local authority for this board", "run dibs host bind before moving the board")
	default:
		d.ok("machine-local authority preserves host ID " + host)
	}
}
