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
	"time"

	"github.com/agenxy/dibs/internal/boardbackup"
	"github.com/agenxy/dibs/internal/incidentfloor"
)

const custodyUsage = "usage: dibs backup custody " +
	"init|status|take-over|enroll|enroll-successor|intake|preview|authorize --dir CUSTODY_DIRECTORY [options]"

func backupCustody(ctx context.Context, args []string) error {
	if len(args) == 0 || helpOnly(args) {
		fmt.Println(custodyUsage)
		return nil
	}
	switch args[0] {
	case "init", "status", "take-over":
		return custodyLifecycle(args[0], args[1:])
	case "enroll-successor":
		return custodyEnrollSuccessor(args[1:])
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
	description := "existing absolute private custodian directory"
	if action == "init" {
		description = "absolute custodian directory, new under an existing trusted parent or empty and private"
	}
	return custodyFlags{fs, fs.String("dir", "", description)}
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
	var folders []string
	flags.fs.Func("folder", "backup location containing archive and signed receipt pairs; repeat for every location",
		func(folder string) error {
			if folder == "" {
				return errors.New("provide a backup location after --folder")
			}
			folders = append(folders, folder)
			return nil
		})
	if err := flags.parse(args); err != nil {
		return err
	}
	return recordCustodyIntake(*flags.dir, *archive, *receiptFile, folders)
}

func recordCustodyIntake(dir, archive, receiptFile string, folders []string) error {
	var received []boardbackup.CustodyArchive
	if archive != "" || receiptFile != "" {
		if archive == "" || receiptFile == "" || len(folders) != 0 {
			return errors.New("use --archive and --receipt together, or use --folder for each backup location")
		}
		receipt, err := boardbackup.ReadReceipt(receiptFile)
		if err != nil {
			return err
		}
		received = append(received, boardbackup.CustodyArchive{Path: archive, Receipt: receipt})
	}
	for _, folder := range folders {
		batch, err := boardbackup.ReadCustodyArchiveFolder(folder)
		if err != nil {
			return err
		}
		received = append(received, batch...)
	}
	intake, err := boardbackup.RecordIncidentArchives(dir, received)
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "Verified receipt signatures and ciphertext for %d archives. The inner cuts were not opened.\n",
		intake.Count)
	for _, item := range intake.Newest {
		cut := item.Receipt.Cut
		fmt.Fprintf(os.Stderr, "Newest recorded archive in this intake for board %s is "+
			"generation %d serial %d at %s from %q.\n",
			cut.Node, item.Generation, cut.Serial, cut.At.UTC().Format(time.RFC3339Nano), item.Path)
	}
	printCustodyCheckpoint(intake.Checkpoint)
	return nil
}

func printCustodyCheckpoint(checkpoint string) {
	if checkpoint != "" {
		fmt.Fprintln(os.Stderr, "Custody checkpoint SHA-256", checkpoint)
	}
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
	signed, checkpoint, err := boardbackup.EnrollIncidentBoard(dir,
		// The stopped cut identifies the old writer; the backup pin is for the serving destination.
		incidentfloor.Enrollment{Version: 1, Source: cut, BackupSigner: backup.Signer, BackupHub: backup.Hub})
	if err != nil {
		return err
	}
	printCustodyCheckpoint(checkpoint)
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
	incident, checkpoint               *string
	acceptOlder                        *bool
	abandonGeneration                  *uint64
	retired, retirement                *string
	fence, previous                    *fenceFlags
}

func addGrantFlags(fs *flag.FlagSet) grantFlags {
	return grantFlags{
		archive:     fs.String("archive", "", "previously verified ciphertext archive"),
		identity:    fs.String("identity", "", "offline recovery identity"),
		receipt:     fs.String("receipt", "", "signed archive receipt"),
		incident:    fs.String("incident", "", "ordinary-loss; stop if any compromise is suspected"),
		checkpoint:  fs.String("checkpoint", "", "independently retained current custody checkpoint SHA-256"),
		review:      fs.String("credential-review", "", "operator decision reconciling authority and revocations"),
		acceptOlder: fs.Bool("accept-older-cut", false, "acknowledge the selected older backup and loss after its serial"),
		abandonGeneration: fs.Uint64("abandon-generation", 0,
			"abandon the latest unenrolled generation after fencing its replacement and supervisor"),
		retired:    fs.String("retired-installation", "", "old disk or installation identified by the named operator"),
		retirement: fs.String("retirement", "", "permanently-fenced or stopped-inaccessible for same-computer rebuild"),
		fence:      addFenceFlags(fs, ""),
		previous:   addFenceFlags(fs, "previous-"),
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
	printRestoreChoice(choice)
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
	var retirement *incidentfloor.Retirement
	if *flags.retired != "" || *flags.retirement != "" {
		retirement = &incidentfloor.Retirement{Installation: *flags.retired, Disposition: *flags.retirement}
	}
	signed, checkpoint, err := boardbackup.AuthorizeIncidentRestore(ctx, dir, boardbackup.CustodyAuthorization{
		Archive: *flags.archive, Identity: *flags.identity, Receipt: receipt, Request: request, Incident: *flags.incident,
		Checkpoint: *flags.checkpoint, Fence: flags.fence.value(), Previous: flags.previous.value(),
		CredentialReview: *flags.review, AcceptOlder: *flags.acceptOlder, Retirement: retirement,
		AbandonGeneration: *flags.abandonGeneration,
	})
	printCustodyCheckpoint(checkpoint)
	if checkpoint != "" && *flags.abandonGeneration != 0 {
		fmt.Fprintf(os.Stderr, "Abandoned generation %d. Anything written in that generation is lost.\n",
			*flags.abandonGeneration)
	}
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
	if !before.Mode().IsRegular() || before.Size() > incidentfloor.TransferLimit {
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
	return io.ReadAll(io.LimitReader(file, incidentfloor.TransferLimit+1))
}
