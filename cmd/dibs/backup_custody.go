// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/agenxy/dibs/internal/boardbackup"
	"github.com/agenxy/dibs/internal/incidentfloor"
)

const custodyUsage = "usage: dibs backup custody init|status|take-over|enroll|intake|preview|authorize " +
	"--dir CUSTODY_DIRECTORY [options]"

func backupCustody(ctx context.Context, args []string) error {
	if len(args) == 0 || helpOnly(args) {
		fmt.Println(custodyUsage)
		return nil
	}
	switch args[0] {
	case "init", "status", "take-over":
		return custodyLifecycle(args[0], args[1:])
	case "enroll", "intake":
		return custodyIntake(args[0], args[1:])
	case "preview", "authorize":
		return custodyGrant(ctx, args[0], args[1:])
	default:
		return errors.New(custodyUsage)
	}
}

type custodyFlags struct {
	fs  *flag.FlagSet
	dir *string
}

func newCustodyFlags(action string) custodyFlags {
	fs := flag.NewFlagSet("dibs backup custody "+action, flag.ContinueOnError)
	return custodyFlags{fs, fs.String("dir", "", "existing absolute private custodian directory")}
}

func (f custodyFlags) parse(args []string) error {
	if err := f.fs.Parse(args); err != nil {
		return err
	}
	if !filepath.IsAbs(*f.dir) || f.fs.NArg() != 0 {
		return errors.New(custodyUsage)
	}
	return nil
}

func custodyLifecycle(action string, args []string) error {
	flags := newCustodyFlags(action)
	var checkpoint *string
	var fence *fenceFlags
	if action == "take-over" {
		checkpoint = flags.fs.String("checkpoint", "", "latest independently verified custodian checkpoint SHA-256")
		fence = addFenceFlags(flags.fs, "")
	}
	if err := flags.parse(args); err != nil {
		return err
	}
	var status boardbackup.CustodyStatus
	var err error
	switch action {
	case "init":
		status, err = boardbackup.InitIncidentCustodian(*flags.dir)
	case "status":
		status, err = boardbackup.IncidentCustodyStatus(*flags.dir)
	case "take-over":
		status, err = boardbackup.TakeOverIncidentCustody(*flags.dir, *checkpoint, fence.value())
	}
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(status)
}

func custodyIntake(action string, args []string) error {
	flags := newCustodyFlags(action)
	if action == "enroll" {
		cutFile := flags.fs.String("source-cut", "", "independently carried cut from dibd -incident-cut")
		backupEnrollment := flags.fs.String("backup-enrollment", "", "approved public backup-recipient.json")
		if err := flags.parse(args); err != nil {
			return err
		}
		return custodyEnroll(*flags.dir, *cutFile, *backupEnrollment)
	}
	archive := flags.fs.String("archive", "", "received ciphertext archive")
	receiptFile := flags.fs.String("receipt", "", "signed receipt for the received archive")
	if err := flags.parse(args); err != nil {
		return err
	}
	receipt, err := boardbackup.ReadReceipt(*receiptFile)
	if err != nil {
		return err
	}
	return boardbackup.RecordIncidentArchive(*flags.dir, *archive, receipt)
}

func custodyEnroll(dir, cutFile, backupEnrollment string) error {
	raw, err := readCustodyArtifact(cutFile)
	if err != nil {
		return err
	}
	cut, err := incidentfloor.DecodeCut(raw)
	if err != nil {
		return err
	}
	backup, err := boardbackup.ReadEnrollment(backupEnrollment)
	if err != nil {
		return err
	}
	if cut.Machine == "" || cut.Machine != backup.Hub {
		return errors.New("backup enrollment does not name the computer which supplied the stopped cut")
	}
	signed, err := boardbackup.EnrollIncidentBoard(dir,
		incidentfloor.Enrollment{Version: 1, Source: cut, BackupSigner: backup.Signer})
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(signed)
}

type fenceFlags struct {
	mode, person, reason *string
}

func addFenceFlags(fs *flag.FlagSet, prefix string) *fenceFlags {
	return &fenceFlags{
		fs.String(prefix+"fence", "", "checked or named-attestation"),
		fs.String(prefix+"operator", "", "named operator responsible for fencing"),
		fs.String(prefix+"reason", "", "independently verified evidence or reason for a dead-server attestation"),
	}
}

func (f *fenceFlags) value() incidentfloor.FenceAttestation {
	return incidentfloor.FenceAttestation{Mode: *f.mode, Person: *f.person, Reason: *f.reason}
}

type grantFlags struct {
	archive, identity, receipt, review *string
	incident                           *string
	acceptOlder                        *bool
	fence, previous                    *fenceFlags
}

func addGrantFlags(fs *flag.FlagSet) grantFlags {
	return grantFlags{
		archive:     fs.String("archive", "", "previously verified ciphertext archive"),
		identity:    fs.String("identity", "", "offline recovery identity"),
		receipt:     fs.String("receipt", "", "signed archive receipt"),
		incident:    fs.String("incident", "", "ordinary-loss; stop if any compromise is suspected"),
		review:      fs.String("credential-review", "", "operator decision reconciling authority and revocations"),
		acceptOlder: fs.Bool("accept-older-cut", false, "acknowledge the selected older backup and loss after its serial"),
		fence:       addFenceFlags(fs, ""),
		previous:    addFenceFlags(fs, "previous-"),
	}
}

func custodyGrant(ctx context.Context, action string, args []string) error {
	flags := newCustodyFlags(action)
	requestFile := flags.fs.String("request", "", "cold destination's independently carried request")
	var grant grantFlags
	if action == "authorize" {
		grant = addGrantFlags(flags.fs)
	}
	if err := flags.parse(args); err != nil {
		return err
	}
	raw, err := readCustodyArtifact(*requestFile)
	if err != nil {
		return err
	}
	request, err := incidentfloor.DecodeRestoreRequest(raw)
	if err != nil {
		return err
	}
	choice, err := boardbackup.PreviewIncidentRestore(*flags.dir, request)
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "Selected serial %d (head %s, archive %s).\nNewest verified serial %d (head %s, archive %s).\n"+
		"Writes after selected serial %d are lost.\n",
		choice.Selected.Serial, choice.Selected.Head, choice.Selected.Digest,
		choice.Newest.Serial, choice.Newest.Head, choice.Newest.Digest, choice.Selected.Serial)
	if action == "preview" {
		return json.NewEncoder(os.Stdout).Encode(choice)
	}
	return authorizeCustodyGrant(ctx, *flags.dir, request, grant)
}

func authorizeCustodyGrant(
	ctx context.Context, dir string, request incidentfloor.RestoreRequest, flags grantFlags,
) error {
	receipt, err := boardbackup.ReadReceipt(*flags.receipt)
	if err != nil {
		return err
	}
	signed, err := boardbackup.AuthorizeIncidentRestore(ctx, dir, boardbackup.CustodyAuthorization{
		Archive: *flags.archive, Identity: *flags.identity, Receipt: receipt, Request: request, Incident: *flags.incident,
		Fence: flags.fence.value(), Previous: flags.previous.value(),
		CredentialReview: *flags.review, AcceptOlder: *flags.acceptOlder,
	})
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(signed)
}

func readCustodyArtifact(path string) ([]byte, error) {
	before, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() || before.Size() > 8<<10 {
		return nil, errors.New("custody transfer file must be regular JSON of at most 8 KiB")
	}
	file, err := os.Open(path) // #nosec G304 -- explicit operator-supplied custody transfer file
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	after, err := file.Stat()
	if err != nil || !os.SameFile(before, after) {
		return nil, errors.New("custody transfer file changed while opening")
	}
	return io.ReadAll(io.LimitReader(file, (8<<10)+1))
}
