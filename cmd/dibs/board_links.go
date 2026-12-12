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
	"accept <code|-> [--as <alias>] | discover | fingerprint | list | retry | revoke <alias|generation>\n" +
	"       dibs link propose <full-node-id> --as <alias> --via <host:port>\n" +
	"       dibs link accept-hive <generation> --as <alias> --via <host:port> | retry-hive <generation>"

func linkCmd(args []string) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" {
		fmt.Println(linkUsage)
		fmt.Println("  Pass - instead of a code to read it from stdin.")
		return nil
	}
	input, err := parseLinkInput(args)
	if err != nil {
		return err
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

func parseLinkInput(args []string) (map[string]string, error) {
	input := map[string]string{"action": args[0]}
	switch args[0] {
	case "create":
		if len(args) != 4 || args[2] != "--peer" {
			return nil, errors.New(linkUsage)
		}
		input["alias"], input["peer"] = args[1], args[3]
	case "accept":
		if err := parseLinkAcceptance(args, input); err != nil {
			return nil, err
		}
	case "discover", "fingerprint", "list", "retry":
		if len(args) != 1 {
			return nil, errors.New(linkUsage)
		}
	case "revoke":
		if len(args) != 2 {
			return nil, errors.New(linkUsage)
		}
		input["alias"] = args[1]
	default:
		if err := parseHiveLinkAction(args, input); err != nil {
			return nil, err
		}
	}
	return input, nil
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

func parseHiveLinkRoute(args []string, input map[string]string) error {
	if len(args) != 6 || args[2] != "--as" || args[4] != "--via" {
		return errors.New(linkUsage)
	}
	sel := "id"
	if args[0] == "propose" {
		sel = "node"
	}
	input[sel], input["alias"], input["peer"] = args[1], args[3], args[5]
	return nil
}

func parseHiveLinkAction(args []string, input map[string]string) error {
	switch args[0] {
	case "propose", "accept-hive":
		return parseHiveLinkRoute(args, input)
	case "retry-hive":
		if len(args) == 2 {
			input["id"] = args[1]
			return nil
		}
	}
	return errors.New(linkUsage)
}
