// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/agenxy/dibs/internal/boardbackup"
	"github.com/agenxy/dibs/internal/incidentfloor"
)

func custodyEnrollSuccessor(args []string) error {
	flags := newCustodyFlags("enroll-successor")
	readyFile := flags.fs.String("ready", "", "signed ready receipt printed on the stopped replacement")
	checkpoint := flags.fs.String("checkpoint", "", "latest independently retained custody checkpoint SHA-256")
	operator := flags.fs.String("operator", "", "name of the operator who compared the fingerprint on the replacement")
	fingerprint := flags.fs.String("fingerprint", "", "exact ready SHA-256 independently checked on the replacement")
	renew := flags.fs.Bool("renew-accept-uncertain-lineage", false,
		"renew after ordinary loss only; a higher serial cannot prove ancestry and writes may be lost")
	if err := flags.parse(args); err != nil {
		return err
	}
	raw, err := readCustodyArtifact(*readyFile)
	if err != nil {
		return err
	}
	ready, err := incidentfloor.DecodeSignedReady(raw)
	if err != nil {
		return err
	}
	signed, durable, err := boardbackup.EnrollIncidentSuccessor(*flags.dir, *checkpoint, incidentfloor.SuccessorEnrollment{
		Version: 1, Ready: ready, Operator: *operator, Fingerprint: *fingerprint, AcceptUncertainLineage: *renew,
	})
	printCustodyCheckpoint(durable)
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(signed)
}

func printRestoreChoice(choice boardbackup.RestoreChoice) {
	fmt.Fprintf(os.Stderr, "Selected generation %d serial %d (head %s, archive %s).\n",
		choice.Selected.Generation, choice.Selected.Serial, choice.Selected.Head, choice.Selected.Digest)
	if !choice.HasLatestBackup {
		fmt.Fprintf(os.Stderr, "Latest reserved generation %d has no recorded backup.\n", choice.LatestGeneration)
	}
	fmt.Fprintf(os.Stderr, "Newest recorded archive is generation %d serial %d (head %s, archive %s).\n",
		choice.Newest.Generation, choice.Newest.Serial, choice.Newest.Head, choice.Newest.Digest)
	fmt.Fprintln(os.Stderr, "Changes after the selected cut will be lost.")
	if choice.Lineage != "" {
		fmt.Fprintln(os.Stderr, choice.Lineage)
	}
}
