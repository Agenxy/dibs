// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/paths"
)

const recoveryOldBridgeWarning = "A bridge older than this version does not know the retirement marker " +
	"and could register a second seat for this name."

type recoveryCacheOptions struct {
	retire, restore, name string
	offline, json         bool
}

type recoveryCacheReceipt struct {
	Operation          string              `json:"operation"`
	Bytes              int64               `json:"bytes"`
	Limit              int                 `json:"limit"`
	Names              []recoveryNameCount `json:"names"`
	Name               string              `json:"name,omitempty"`
	RemovedScopes      int                 `json:"removed_scopes"`
	RemovedRows        int                 `json:"removed_rows"`
	RetainedValues     int                 `json:"retained_values"`
	AddedRows          int                 `json:"added_rows"`
	Backup             string              `json:"backup,omitempty"`
	RestoreCommand     string              `json:"restore_command,omitempty"`
	OriginalSHA256     string              `json:"original_sha256,omitempty"`
	ReplacementSHA256  string              `json:"replacement_sha256,omitempty"`
	OlderBridgeWarning string              `json:"older_bridge_warning"`
	OlderBridges       *int                `json:"older_bridges"`
	BoardUnavailable   bool                `json:"board_unavailable,omitempty"`
	CopySHA256         string              `json:"copy_sha256,omitempty"`
	CopyIdentity       string              `json:"copy_identity,omitempty"`
}

func recoveryCacheCmd(args []string) error {
	fs := flag.NewFlagSet("recovery-cache", flag.ContinueOnError)
	var o recoveryCacheOptions
	fs.StringVar(&o.retire, "retire", "", "early-retire untracked scopes for this exact registered name")
	fs.StringVar(&o.restore, "restore", "",
		"add only this name's missing retired rows from a private copy; refuse conflicts")
	fs.StringVar(&o.name, "name", "", "exact retired registered name to restore; required with --restore")
	fs.BoolVar(&o.offline, "allow-board-unavailable", false,
		"explicitly allow retirement when the local board cannot answer; never override an open seat")
	fs.BoolVar(&o.json, "json", false, jsonHelp)
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 || o.retire != "" && o.restore != "" || o.offline && o.retire == "" ||
		(o.restore != "") != (o.name != "") {
		return errors.New("usage: dibs recovery-cache [--retire NAME | --restore PRIVATE_COPY --name NAME] " +
			"[--allow-board-unavailable] [--json]")
	}
	return adminOnly("recovery-cache", func() error { return runRecoveryCache(o) })
}

func runRecoveryCache(o recoveryCacheOptions) error {
	selected, err := paths.SelectDir(false)
	if err != nil {
		return err
	}
	dir := selected.Dir
	if kind, err := clientTransportIn(dir); err != nil || kind != localtransport.Local {
		return errors.New("recovery-cache works only on this computer's private local profile; select its local DIBS_DIR")
	}
	if err := localtransport.CheckDirectoryBoundary(dir); err != nil {
		return err
	}
	path := filepath.Join(dir, scopedNonceStore)
	var receipt recoveryCacheReceipt
	switch {
	case o.retire != "":
		receipt, err = retireRecoveryCache(dir, path, o)
		receipt.Operation = "retire"
	case o.restore != "":
		receipt, err = restoreRecoveryCache(dir, path, o.restore, o.name)
		receipt.Operation = "restore"
	default:
		receipt, err = reportRecoveryCache(dir, path)
		receipt.Operation = "report"
	}
	if err != nil {
		return err
	}
	if o.json {
		return json.NewEncoder(os.Stdout).Encode(receipt)
	}
	return printRecoveryCache(receipt)
}

func printRecoveryCache(r recoveryCacheReceipt) error {
	fmt.Printf("Recovery cache: %d bytes; write limit %d bytes.\n", r.Bytes, r.Limit)
	for _, name := range r.Names {
		fmt.Printf("  %q: %d scopes, %d with a use record, %d untracked, %d distinct values.\n",
			name.Name, name.Scopes, name.WithUseRecord, name.UntrackedScopes, name.DistinctValues)
	}
	fmt.Println(r.OlderBridgeWarning)
	if r.OlderBridges == nil {
		fmt.Println("Older attached bridges: unknown (the board has no complete current inventory).")
	} else {
		fmt.Printf("Older attached bridges reported by the board: %d (other dormant clients are unknown).\n", *r.OlderBridges)
	}
	if r.BoardUnavailable {
		fmt.Println("The board could not answer; its absence was explicitly overridden.")
	}
	if r.CopyIdentity == "marker-verified" {
		fmt.Println("Recovery-copy hash verified against this name's retirement marker.")
	} else if r.CopyIdentity == "not-recorded" {
		fmt.Println("This copy's hash is not recorded by this name's marker; private copy selected explicitly.")
	}
	if r.Backup != "" {
		fmt.Printf("Private recovery copy (never deleted automatically): %s\nRestore by adding missing rows only: %s\n",
			r.Backup, r.RestoreCommand)
	}
	if r.RemovedRows > 0 {
		fmt.Printf("Early-retired %d rows in %d scopes; kept %d disappearing values. "+
			"Implicit access changes for those scopes.\n", r.RemovedRows, r.RemovedScopes, r.RetainedValues)
	}
	if r.AddedRows > 0 {
		fmt.Printf("Restored %d missing retired-name rows; every unrelated/intervening row and marker stays.\n", r.AddedRows)
	}
	if r.Operation == "restore" && r.AddedRows == 0 {
		fmt.Printf("Nothing restored: this copy has no missing retired rows for %q.\n", r.Name)
	}
	if r.Operation == "retire" && r.RemovedRows == 0 {
		fmt.Printf("Nothing retired: this name has no eligible untracked, unowned rows for %q.\n", r.Name)
	}
	return nil
}
