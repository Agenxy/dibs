// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/agenxy/dibs/internal/boardbackup"
	"github.com/agenxy/dibs/internal/machineid"
	"github.com/agenxy/dibs/internal/paths"
	"github.com/agenxy/dibs/internal/privatelog"
)

const backupUsage = "usage: dibs backup machine-id | signing-key | keygen | export | restore | " +
	"configure | run | list | receive | schedule | custody"

func backupCmd(args []string) error {
	if len(args) == 0 || helpOnly(args) {
		fmt.Println(backupUsage)
		return nil
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	switch args[0] {
	case "machine-id":
		return backupMachineID(args[1:])
	case "signing-key":
		return backupSigningKey(args[1:])
	case "keygen":
		return backupKeygen(args[1:])
	case "export":
		return backupExport(ctx, args[1:])
	case "restore":
		return backupRestore(ctx, args[1:])
	case "custody":
		return backupCustody(ctx, args[1:])
	case "configure":
		return backupConfigure(args[1:])
	case "run":
		return backupRun(ctx, args[1:])
	case "list":
		return backupList(ctx, args[1:])
	case "receive":
		return backupReceive(ctx, args[1:])
	case "schedule":
		return backupSchedule(ctx, args[1:])
	default:
		return errors.New(backupUsage)
	}
}

func backupMachineID(args []string) error {
	if len(args) != 0 {
		return errors.New("usage: dibs backup machine-id")
	}
	id := machineid.Fingerprint()
	if id == "" {
		return errors.New("this computer has no Dibs machine fingerprint")
	}
	fmt.Println(id)
	return nil
}

func backupSigningKey(args []string) error {
	if len(args) != 0 {
		return errors.New("usage: dibs backup signing-key")
	}
	public, err := boardbackup.InitSigningKey(paths.DataDir())
	if err != nil {
		return err
	}
	fmt.Println(public)
	return nil
}

func backupKeygen(args []string) error {
	fs := flag.NewFlagSet("dibs backup keygen", flag.ContinueOnError)
	hub := fs.String("hub", "", "board computer fingerprint from dibs backup machine-id")
	storage := fs.String("storage", "", "archive computer fingerprint from dibs backup machine-id")
	signer := fs.String("signer", "", "hub public signing key, from a trusted channel")
	out := fs.String("out", "", "new private recovery directory on this third computer")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *out == "" || fs.NArg() != 0 {
		return errors.New("usage: dibs backup keygen --hub ID --storage ID --signer PUBLIC_KEY --out NEW_DIRECTORY")
	}
	if err := boardbackup.MakeRecoveryKey(*out, *hub, *storage, *signer); err != nil {
		return err
	}
	fmt.Printf("Copy only %s to the hub. Keep %s here.\n", boardbackup.EnrollmentFile, boardbackup.RecoveryIdentityFile)
	return nil
}

func backupExport(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("dibs backup export", flag.ContinueOnError)
	public := fs.String("recipient", "", "public enrollment file from the recovery computer")
	out := fs.String("out", "", "new encrypted archive path")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *public == "" || *out == "" || fs.NArg() != 0 {
		return errors.New("usage: dibs backup export --recipient ENROLLMENT --out ARCHIVE")
	}
	if err := boardbackup.CheckCustodyAbsent(filepath.Dir(*public)); err != nil {
		return err
	}
	enrollment, err := boardbackup.ReadEnrollment(*public)
	if err != nil {
		return err
	}
	receipt, err := boardbackup.Export(ctx, paths.DataDir(), *out, enrollment)
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(receipt)
}

func backupRestore(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("dibs backup restore", flag.ContinueOnError)
	archive := fs.String("archive", "", "encrypted board archive")
	identity := fs.String("identity", "", "private recovery identity file")
	receiptPath := fs.String("receipt", "", "signed archive receipt")
	out := fs.String("out", "", "new private board directory")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *archive == "" || *identity == "" || *receiptPath == "" || *out == "" || fs.NArg() != 0 {
		return errors.New("usage: dibs backup restore --archive ARCHIVE --identity KEY --receipt RECEIPT --out NEW_DIRECTORY")
	}
	receipt, err := boardbackup.ReadReceipt(*receiptPath)
	if err != nil {
		return err
	}
	cut, err := boardbackup.Restore(ctx, *archive, *identity, receipt, *out)
	if err != nil {
		return err
	}
	fmt.Printf("Verified board %s at serial %d (%s) in %s.\n",
		cut.Node, cut.Serial, cut.At.UTC().Format(time.RFC3339), *out)
	fmt.Println("Keep this copy cold. Fence the old writer before promotion. For a legacy board, follow " +
		"docs/STANDBY.md and use dibd -relocate. For a protected board, obtain a signed custodian grant " +
		"using the ordinary restore procedure in docs/HUB-MOVE.md.")
	return nil
}

func backupConfigure(args []string) error {
	fs := flag.NewFlagSet("dibs backup configure", flag.ContinueOnError)
	recipient := fs.String("recipient", "", "public enrollment file from the recovery computer")
	var config boardbackup.TransferConfig
	fs.StringVar(&config.Host, "host", "", "SSH user@host for the archive receiver")
	fs.IntVar(&config.Port, "port", 22, "SSH receiver port")
	fs.StringVar(&config.SSHKey, "ssh-key", "", "absolute path to the restricted SSH transport key")
	fs.StringVar(&config.KnownHosts, "known-hosts", "", "absolute path to the trusted receiver host key file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *recipient == "" || fs.NArg() != 0 {
		return errors.New("usage: dibs backup configure --recipient FILE --host USER@HOST --ssh-key FILE --known-hosts FILE")
	}
	if err := boardbackup.CheckCustodyAbsent(filepath.Dir(*recipient)); err != nil {
		return err
	}
	enrollment, err := boardbackup.ReadEnrollment(*recipient)
	if err != nil {
		return err
	}
	config.Enrollment = enrollment
	return boardbackup.Configure(paths.DataDir(), config)
}

func backupRun(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("dibs backup run", flag.ContinueOnError)
	scheduled := fs.Bool("scheduled", false, "skip when this hub already stored a verified backup this UTC day")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("usage: dibs backup run [--scheduled]")
	}
	dir := paths.DataDir()
	if *scheduled && os.Getenv("DIBS_SERVICE_LOG") == "1" {
		privatelog.Configure(dir, "backup.log")
	}
	status, err := boardbackup.RunBackup(ctx, dir, *scheduled)
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(status)
}

func backupList(ctx context.Context, args []string) error {
	if len(args) != 0 {
		return errors.New("usage: dibs backup list")
	}
	config, err := boardbackup.ReadConfig(paths.DataDir())
	if err != nil {
		return err
	}
	archives, err := config.ListRemote(ctx)
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(archives)
}

func backupReceive(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("dibs backup receive", flag.ContinueOnError)
	dir := fs.String("dir", "", "receiver-owned private archive directory")
	keep := fs.Int("keep", boardbackup.DefaultKeep, "successful UTC dates to retain (receiver policy)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *dir == "" || fs.NArg() != 0 {
		return errors.New("usage: dibs backup receive --dir ARCHIVE_DIRECTORY [--keep 30]")
	}
	return boardbackup.Receive(ctx, *dir, *keep, os.Stdin, os.Stdout)
}
