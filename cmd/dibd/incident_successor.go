// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"github.com/agenxy/dibs/internal/boardbackup"
	"github.com/agenxy/dibs/internal/incidentfloor"
)

func successorCustodyCommand(dir, file string) error {
	unlock, limits, err := prepareConversionCut(dir)
	if err != nil {
		return err
	}
	defer unlock()
	if file == "" {
		ready, err := incidentfloor.InspectSuccessorReady(dir, limits)
		if err != nil {
			return err
		}
		fmt.Fprintln(os.Stderr, "Compare this ready SHA-256 at the replacement:", ready.Fingerprint())
		return json.NewEncoder(os.Stdout).Encode(ready)
	}
	raw, err := readOfflineArtifact(dir, file)
	if err != nil {
		return err
	}
	signed, err := incidentfloor.DecodeSignedSuccessor(raw)
	if err != nil {
		return err
	}
	return incidentfloor.InstallSuccessor(dir, limits, signed)
}

func selectRestoreArchive(
	cold, signerFile string, custody incidentfloor.Custodian, rebuild bool,
) (incidentfloor.Archive, string, error) {
	initial := custody.Enrollment.Enrollment
	pin, machine, generation := initial.BackupSigner, initial.BackupHub, uint64(0)
	if signerFile != "" {
		raw, err := readOfflineArtifact(cold, signerFile)
		if err != nil {
			return incidentfloor.Archive{}, "", err
		}
		signed, err := incidentfloor.DecodeSignedSuccessor(raw)
		if err != nil {
			return incidentfloor.Archive{}, "", err
		}
		if err := signed.Verify(custody.Pin); err != nil {
			return incidentfloor.Archive{}, "", err
		}
		r := signed.Enrollment.Ready.Receipt
		if r.Cut.Board != initial.Source.Board {
			return incidentfloor.Archive{}, "", errors.New("successor signer certificate belongs to a different board")
		}
		pin, machine, generation = r.Signer, r.Cut.Machine, r.Floor.Number
	}
	archive, err := boardbackup.VerifiedRestoredArchive(cold, pin)
	if err != nil {
		return incidentfloor.Archive{}, "", err
	}
	recorded, err := checkRestoreComputer(cold, rebuild)
	if err != nil {
		return incidentfloor.Archive{}, "", err
	}
	if recorded != machine {
		return incidentfloor.Archive{}, "", errors.New("cold archive does not record the approved backup signer computer")
	}
	archive.Generation = generation
	return archive, recorded, nil
}
