// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/cliadmin"
	"github.com/agenxy/dibs/internal/humanauth"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/paths"
	"github.com/mattn/go-isatty"
)

const cliAdminFile = "cli-admin.session"

// adminAuth attaches the person's credential to one admin request.
type adminAuth func(*http.Request)

var (
	adminPresenceAvailable = humanauth.Available
	adminTerminal          = func() bool { return isatty.IsTerminal(os.Stdin.Fd()) }
	errCLIAdminRequired    = errors.New("a CLI admin session or an admin password is required; " +
		"run the command in your terminal to confirm it")
)

func adminCredential(stepUp string) (adminAuth, error) {
	selected, err := paths.SelectDir(false)
	if err != nil {
		return nil, err
	}
	secret, err := localSecretIn(selected.Dir)
	if err != nil {
		return nil, err
	}
	kind, err := clientTransportIn(selected.Dir)
	if err != nil {
		return nil, err
	}
	interactive := adminTerminal()
	if stepUp != "" {
		if interactive && kind == localtransport.Local && adminPresenceAvailable() {
			return stepUpAdminAuth(secret, stepUp)
		}
		return passwordAdminAuth(secret, interactive)
	}
	if kind == localtransport.Local {
		auth, err := localAdminCredential(selected.Dir, secret, interactive)
		if auth != nil || err != nil {
			return auth, err
		}
	}
	return passwordAdminAuth(secret, interactive)
}

func stepUpAdminAuth(secret, command string) (adminAuth, error) {
	code, err := presenceCode()
	if err != nil {
		return nil, err
	}
	fmt.Fprintf(os.Stderr, "# Confirm %s on the sheet showing code %s.\n", command, code)
	return func(r *http.Request) {
		r.Header.Set("X-Dibs-Local", secret)
		r.Header.Set(cliadmin.StepUpHeader, "1")
		r.Header.Set(cliadmin.CodeHeader, code)
	}, nil
}

func localAdminCredential(dir, secret string, interactive bool) (adminAuth, error) {
	token, err := loadCLIAdmin(dir)
	if err != nil {
		return nil, err
	}
	if token != "" {
		status, err := cliAdminControl(dir, http.MethodHead, secret, token)
		switch {
		case err != nil:
			return nil, err
		case status == http.StatusNoContent:
			return cliSessionAuth(secret, token), nil
		case status != http.StatusUnauthorized:
			return nil, fmt.Errorf("could not check the CLI admin session (%d); "+
				"check that dibs and dibd are upgraded together", status)
		}
	}
	if !interactive || !adminPresenceAvailable() {
		return nil, nil // the existing admin password is the remaining proof
	}
	auth, err := presenceAdminAuth(dir, secret, cliAdminCommand(os.Args[1:]))
	if errors.Is(err, errNoPresenceHere) {
		return nil, nil
	}
	return auth, err
}

func passwordAdminAuth(secret string, interactive bool) (adminAuth, error) {
	if _, err := os.Stat(adminHashPath()); err != nil {
		return nil, errCLIAdminRequired
	}
	var pass string
	var err error
	if interactive {
		pass, err = promptAdminForGodView()
	} else if os.Getenv("DIBS_ADMIN") == "1" && !adminTerminal() {
		// Scripts already supply the existing password on stdin. Keep that
		// explicit proof without opening a sheet or printing a password prompt.
		var line []byte
		line, err = bufio.NewReaderSize(os.Stdin, 4096).ReadSlice('\n')
		if errors.Is(err, io.EOF) && len(line) != 0 {
			err = nil
		}
		pass = strings.TrimRight(string(line), "\r\n")
	}
	if err != nil || pass == "" {
		return nil, errCLIAdminRequired
	}
	return func(r *http.Request) {
		r.Header.Set("X-Dibs-Local", secret)
		r.Header.Set("X-Dibs-Admin", pass)
	}, nil
}

func cliAdminCommand(args []string) string {
	if len(args) == 0 {
		return ""
	}
	switch args[0] {
	case "doctor":
		return "dibs doctor --links"
	case "desktop-approvals":
		for _, arg := range args[1:] {
			if arg == "on" || arg == "off" {
				return "dibs desktop-approvals " + arg
			}
		}
		return "dibs desktop-approvals status"
	case "invite":
		if len(args) >= 2 && (args[1] == "list" || args[1] == "revoke") {
			return "dibs invite " + args[1]
		}
		return "dibs invite create"
	}
	if len(args) < 2 {
		return ""
	}
	command := "dibs " + args[0] + " " + args[1]
	if len(args) >= 3 && command == "dibs host add" {
		labelled := command + " " + args[2]
		if cliadmin.ValidCommand(labelled) {
			return labelled
		}
	}
	return command
}

func loadCLIAdmin(dir string) (string, error) {
	raw, err := localtransport.ReadPrivateFile(filepath.Join(dir, cliAdminFile))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("cannot read the CLI admin session; inspect this profile's %s: %w", cliAdminFile, err)
	}
	token := strings.TrimSpace(string(raw))
	if !cliadmin.ValidToken(token) {
		return "", errors.New("invalid CLI admin session file; " +
			"remove cli-admin.session from this profile and run the command again")
	}
	return token, nil
}

func cliSessionAuth(secret, token string) adminAuth {
	return func(r *http.Request) {
		r.Header.Set("X-Dibs-Local", secret)
		r.Header.Set(cliadmin.Header, token)
	}
}

func cliAdminControl(dir, method, secret, token string) (int, error) {
	req, err := http.NewRequest(method, originIn(dir)+cliadmin.Path, nil)
	if err != nil {
		return 0, err
	}
	cliSessionAuth(secret, token)(req)
	resp, err := daemonClientIn(dir, 5*time.Second).Do(req)
	if err != nil {
		return 0, reachErr(err)
	}
	defer func() { _ = resp.Body.Close() }()
	return resp.StatusCode, nil
}

func presenceAdminAuth(dir, secret, command string) (adminAuth, error) {
	if !cliadmin.ValidCommand(command) {
		return nil, errors.New("could not identify the CLI command for confirmation; use dibs web to administer the board")
	}
	code, err := presenceCode()
	if err != nil {
		return nil, err
	}
	fmt.Fprintf(os.Stderr, "# Confirm %s on the sheet showing code %s.\n", command, code)
	grant, err := requestCLIAdminSession(dir, secret, command, code)
	if err != nil {
		return nil, err
	}
	if err := publishProfileFile(dir, cliAdminFile, grant.Token+"\n"); err != nil {
		_, _ = cliAdminControl(dir, http.MethodDelete, secret, grant.Token)
		return nil, fmt.Errorf("could not store the CLI admin session; check the profile directory: %w", err)
	}
	if grant.Mocked {
		fmt.Fprintln(os.Stderr, "# NO HUMAN WAS CHECKED: scripted verdict from a dev build")
	}
	return cliSessionAuth(secret, grant.Token), nil
}

func requestCLIAdminSession(dir, secret, command, code string) (cliadmin.Grant, error) {
	var grant cliadmin.Grant
	req, err := http.NewRequest(http.MethodPost, originIn(dir)+cliadmin.Path, nil)
	if err != nil {
		return grant, err
	}
	req.Header.Set("X-Dibs-Local", secret)
	req.Header.Set(cliadmin.CommandHeader, command)
	req.Header.Set(cliadmin.CodeHeader, code)
	// The daemon owns the time allowed for the system sheet.
	resp, err := daemonClientIn(dir, 0).Do(req)
	if err != nil {
		return grant, reachErr(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusPreconditionFailed {
		return grant, errNoPresenceHere
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return grant, fmt.Errorf("could not open a CLI admin session (%s): %s", resp.Status, strings.TrimSpace(string(body)))
	}
	err = json.NewDecoder(io.LimitReader(resp.Body, 512)).Decode(&grant)
	if err != nil || !cliadmin.ValidToken(grant.Token) {
		return cliadmin.Grant{}, errors.New("the board did not return a usable CLI admin session; check the daemon and retry")
	}
	return grant, nil
}

func lockCLIAdmin() error {
	dir := paths.DataDir()
	token, err := loadCLIAdmin(dir)
	if err != nil {
		return err
	}
	if token == "" {
		fmt.Println("No CLI admin session in this profile.")
		return nil
	}
	// Forget our capability even when the daemon is unavailable or protection
	// refuses its legacy DELETE. Removing this file is not server revocation.
	if err := os.Remove(filepath.Join(dir, cliAdminFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("could not remove this profile's CLI admin session: %w", err)
	}
	secret, err := localSecretIn(dir)
	if err != nil {
		return fmt.Errorf("local CLI admin session removed; server did not confirm revocation: %w", err)
	}
	status, err := cliAdminControl(dir, http.MethodDelete, secret, token)
	if err != nil {
		return fmt.Errorf("local CLI admin session removed; server did not confirm revocation: %w", err)
	}
	if status != http.StatusNoContent {
		return fmt.Errorf("local CLI admin session removed; server did not confirm revocation (HTTP %d); "+
			"check that this profile points to the local daemon", status)
	}
	fmt.Println("CLI admin session locked.")
	return nil
}
