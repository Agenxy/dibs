// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"errors"
	"fmt"
	"os"
	"strings"
)

const linkUsage = "usage: dibs link create <alias> --peer <host:port> | " +
	"accept <code|-> [--as <alias>] | discover | fingerprint | list | retry | revoke <alias>"

func linkCmd(args []string) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" {
		fmt.Println(linkUsage)
		fmt.Println("  Pass - instead of a code to read it from stdin.")
		return nil
	}
	input := map[string]string{"action": args[0]}
	switch args[0] {
	case "create":
		if len(args) != 4 || args[2] != "--peer" {
			return errors.New(linkUsage)
		}
		input["alias"], input["peer"] = args[1], args[3]
	case "accept":
		if err := parseLinkAcceptance(args, input); err != nil {
			return err
		}
	case "discover", "fingerprint", "list", "retry":
		if len(args) != 1 {
			return errors.New(linkUsage)
		}
	case "revoke":
		if len(args) != 2 {
			return errors.New(linkUsage)
		}
		input["alias"] = args[1]
	default:
		return errors.New(linkUsage)
	}
	return adminOnly("link "+args[0], func() error {
		body, err := adminPost("/api/admin/links", input)
		if err != nil {
			return err
		}
		_, err = fmt.Println(strings.TrimSpace(string(body)))
		return err
	})
}

func parseLinkAcceptance(args []string, input map[string]string) error {
	if len(args) != 2 && (len(args) != 4 || args[2] != "--as") {
		return errors.New(linkUsage)
	}
	code := args[1]
	if code == "-" {
		if _, err := fmt.Fscan(os.Stdin, &code); err != nil {
			return errors.New("could not read the link code; supply the code from dibs link create on stdin")
		}
	}
	input["code"] = code
	if len(args) == 4 {
		input["alias"] = args[3]
	}
	return nil
}
