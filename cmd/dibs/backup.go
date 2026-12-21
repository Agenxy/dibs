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
	"syscall"

	"github.com/agenxy/dibs/internal/boardbackup"
	"github.com/agenxy/dibs/internal/machineid"
	"github.com/agenxy/dibs/internal/paths"
)

const backupUsage = "usage: dibs backup machine-id | keygen | export | restore"

func backupCmd(args []string) error {
	if len(args) == 0 || helpOnly(args) {
		fmt.Println(backupUsage)
		return nil
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	switch args[0] {
	case "machine-id":
		if len(args) != 1 {
			return errors.New("usage: dibs backup machine-id")
		}
		id := machineid.Fingerprint()
		if id == "" {
			return errors.New("this computer has no Dibs machine fingerprint")
		}
		fmt.Println(id)
	case "keygen":
		return backupKeygen(args[1:])
	case "export":
		return backupExport(ctx, args[1:])
	case "restore":
		return backupRestore(ctx, args[1:])
	default:
		return errors.New(backupUsage)
	}
	return nil
}

func backupKeygen(args []string) error {
	fs := flag.NewFlagSet("dibs backup keygen", flag.ContinueOnError)
	hub := fs.String("hub", "", "board computer fingerprint from dibs backup machine-id")
	storage := fs.String("storage", "", "archive computer fingerprint from dibs backup machine-id")
	out := fs.String("out", "", "new private recovery directory on this third computer")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *out == "" || fs.NArg() != 0 {
		return errors.New("usage: dibs backup keygen --hub ID --storage ID --out NEW_DIRECTORY")
	}
	if err := boardbackup.MakeRecoveryKey(*out, *hub, *storage); err != nil {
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
	digest := fs.String("sha256", "", "ciphertext digest from the verified archive receipt")
	out := fs.String("out", "", "new private board directory")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *archive == "" || *identity == "" || *digest == "" || *out == "" || fs.NArg() != 0 {
		return errors.New("usage: dibs backup restore --archive ARCHIVE --identity KEY --sha256 DIGEST --out NEW_DIRECTORY")
	}
	cut, err := boardbackup.Restore(ctx, *archive, *identity, *digest, *out)
	if err != nil {
		return err
	}
	fmt.Printf("Verified board %s at serial %d in %s.\n", cut.Node, cut.Serial, *out)
	fmt.Println("Keep this copy cold. First fence the old writer, then follow docs/STANDBY.md and start the destination with dibd -relocate.")
	return nil
}
