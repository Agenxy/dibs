// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/agenxy/dibs/internal/hostauth"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/paths"
	"github.com/agenxy/dibs/internal/serviceauth"
)

const serviceProfileMode = "service.sender"

func serviceProfile(dir string) (bool, error) {
	raw, err := os.ReadFile(filepath.Join(dir, serviceProfileMode)) // #nosec G304 -- operator-selected profile
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil || string(raw) != "v1\n" {
		return false, errors.New("invalid service profile marker; restore this profile, never use fallback authority")
	}
	return true, nil
}

func readServiceCredential(dir string) (string, error) {
	raw, err := localtransport.ReadPrivateFile(filepath.Join(dir, serviceauth.File))
	if err != nil {
		return "", errors.New("cannot read service credential; run dibs service import in this profile")
	}
	key := strings.TrimSpace(string(raw))
	if _, ok := serviceauth.Verifier(key); !ok {
		return "", errors.New("invalid service credential; import the admin-issued replacement")
	}
	return key, nil
}

func serviceCmd(args []string) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" {
		fmt.Println("usage: dibs service add <name> --to <stable-id>... | remint <service> --to <stable-id>... | " +
			"list | revoke <service> | import")
		fmt.Println("  Admin mint/list/revoke on the hub. Import the secret on stdin into a separate DIBS_DIR HTTPS profile.")
		fmt.Println("  Mint/remint: --may-alert-human grants high/urgent paging; omitted means low/normal only.")
		return nil
	}
	action := args[0]
	p := map[string]any{"action": action}
	switch action {
	case "add", "remint":
		if err := serviceIssueArguments(args[1:], action, p); err != nil {
			return err
		}
	case "list":
		if len(args) != 1 {
			return errors.New("usage: dibs service list")
		}
	case "revoke":
		if len(args) != 2 {
			return errors.New("usage: dibs service revoke <service-ID-or-name>")
		}
		p["service"] = args[1]
	case "import":
		return serviceImportCmd(args[1:])
	default:
		return errors.New("unknown service subcommand; run dibs service --help")
	}
	return adminOnly("service "+action, func() error {
		body, err := adminPost("/api/admin/service-senders", p)
		if err != nil {
			return err
		}
		_, err = fmt.Println(strings.TrimSpace(string(body)))
		return err
	})
}

func serviceIssueArguments(args []string, action string, p map[string]any) error {
	if len(args) < 3 {
		return errors.New("usage: dibs service add <name> --to <stable-id>... | remint <service> --to <stable-id>")
	}
	field := "name"
	if action == "remint" {
		field = "service"
	}
	p[field] = args[0]
	var recipients []string
	options := args[1:]
	for len(options) > 0 {
		option := options[0]
		options = options[1:]
		switch option {
		case "--may-alert-human":
			p["may_alert_human"] = true
		case "--to":
			if len(options) == 0 || strings.HasPrefix(options[0], "--") {
				return errors.New("--to needs a stable recipient ID; run dibs service --help")
			}
			recipients = append(recipients, options[0])
			options = options[1:]
		default:
			return errors.New("unknown service option; run dibs service --help")
		}
	}
	if len(recipients) == 0 {
		return errors.New("service add needs at least one --to stable recipient ID")
	}
	p["recipients"] = recipients
	return nil
}

func serviceImportCmd(args []string) error {
	if len(args) != 0 || os.Getenv("DIBS_DIR") == "" {
		return errors.New("select a separate HTTPS profile with DIBS_DIR; dibs service import reads the secret on stdin")
	}
	if err := importServiceCredential(paths.DataDir(), os.Stdin); err != nil {
		return err
	}
	fmt.Println("Service credential stored. Use dibs send --to <minted-id> in this HTTPS profile, " +
		"without DIBS_TOKEN or DIBS_INVITE.")
	return nil
}

func importServiceCredential(dir string, input io.Reader) error {
	for _, name := range []string{"node_id", joinedHostMode, hostauth.File} {
		if _, err := os.Lstat(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
			return errors.New("service credentials need a separate profile, without daemon or host authority")
		}
	}
	raw, err := io.ReadAll(io.LimitReader(input, 256))
	if err != nil {
		return err
	}
	key := strings.TrimSpace(string(raw))
	if _, ok := serviceauth.Verifier(key); !ok || len(raw) == 256 {
		return errors.New("invalid service credential; supply only the issued secret on stdin")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if localtransport.Supported() {
		if err := localtransport.CheckDir(dir, false); err != nil {
			return err
		}
	}
	// Mode first: a partial import refuses instead of using a local secret.
	if err := publishProfileFile(dir, serviceProfileMode, "v1\n"); err != nil {
		return err
	}
	return publishProfileFile(dir, serviceauth.File, key+"\n")
}
