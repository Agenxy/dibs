// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/agenxy/dibs/internal/hostauth"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/paths"
	"github.com/agenxy/dibs/internal/serviceauth"
)

const joinedHostMode = paths.JoinedHostMode

func joinedHostProfile(dir string) (bool, error) {
	joined, err := paths.JoinedHostProfile(dir)
	if err != nil {
		return false, fmt.Errorf("cannot read joined-host profile mode: %w", err)
	}
	return joined, nil
}

func readHostCredential(dir string) (string, error) {
	raw, err := localtransport.ReadPrivateFile(filepath.Join(dir, hostauth.File))
	if err != nil {
		return "", fmt.Errorf("cannot read the joined host credential; run dibs host import in this profile: %w", err)
	}
	key := strings.TrimSpace(string(raw))
	if _, ok := hostauth.Verifier(key); !ok {
		return "", errors.New("invalid joined host credential; run dibs host import with the key issued by the hub")
	}
	return key, nil
}

// A nonempty marker tells guardedTransport to authenticate. A joined bridge
// holds no bearer in memory between calls, even during an offline reconnect.
func coordinationCredential() (string, error) {
	selected, err := paths.SelectDir(false)
	if err != nil {
		return "", err
	}
	return coordinationCredentialIn(selected.Dir)
}

func coordinationCredentialIn(dir string) (string, error) {
	if service, err := serviceProfile(dir); err != nil {
		return "", err
	} else if service {
		if _, err := readServiceCredential(dir); err != nil {
			return "", err
		}
		return "service-sender-profile", nil
	}
	joined, err := joinedHostProfile(dir)
	if err != nil {
		return "", err
	}
	if !joined {
		return localSecretIn(dir)
	}
	if _, err = readHostCredential(dir); err != nil {
		return "", err
	}
	return "joined-host-profile", nil
}

func refreshCoordinationCredential(r *http.Request, dir string) error {
	if r.Header.Get("X-Dibs-Local") == "" {
		return nil
	}
	if service, err := serviceProfile(dir); err != nil {
		return err
	} else if service {
		if r.URL.Scheme != "https" {
			return errors.New("service credentials require verified HTTPS")
		}
		key, err := readServiceCredential(dir)
		if err != nil {
			return err
		}
		r.Header.Del("X-Dibs-Local")
		r.Header.Set(serviceauth.Header, key)
		return nil
	}
	joined, err := joinedHostProfile(dir)
	if err != nil {
		return err
	}
	if !joined {
		return refreshLocalSecret(r, dir)
	}
	if r.URL.Scheme != "https" {
		return errors.New("joined host credentials require verified HTTPS; use the profile from dibs mcp-config --board")
	}
	key, err := readHostCredential(dir)
	if err != nil {
		return err
	}
	r.Header.Del("X-Dibs-Local")
	r.Header.Set(hostauth.Header, key)
	return nil
}

func hostCmd(args []string) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" {
		fmt.Println("usage: dibs host add <label> --host-id <id> | list | revoke <id> | import")
		fmt.Println("       dibs host bind [--from <profile>]... | bind --new-board <stopped-copy>")
		fmt.Println("  Run add/list/revoke on the hub. Run import in the join profile and supply the credential on stdin.")
		return nil
	}
	action := args[0]
	if action == "bind" {
		return bindHostAuthority(args[1:])
	}
	p := map[string]string{"action": action}
	switch action {
	case "add":
		if len(args) != 4 || args[2] != "--host-id" {
			return errors.New("usage: dibs host add <label> --host-id <id>; use the command printed by the joining machine")
		}
		p["label"], p["host_id"] = args[1], args[3]
	case "revoke":
		if len(args) != 2 {
			return errors.New("usage: dibs host revoke <host-id>; see dibs host list")
		}
		p["host_id"] = args[1]
	case "list":
		if len(args) != 1 {
			return errors.New("usage: dibs host list")
		}
	case "import":
		return hostImportCmd(args[1:])
	default:
		return errors.New("unknown host subcommand; run dibs host --help")
	}
	return adminOnly("host "+action, func() error {
		body, err := adminPost("/api/admin/host-credentials", p)
		if err != nil {
			return err
		}
		_, err = fmt.Println(strings.TrimSpace(string(body)))
		return err
	})
}

func hostImportCmd(args []string) error {
	if len(args) != 0 {
		return errors.New("usage: dibs host import; supply the credential on stdin")
	}
	if os.Getenv("DIBS_DIR") == "" {
		return errors.New("select the join profile with DIBS_DIR as printed by dibs mcp-config --board")
	}
	dir := paths.DataDir()
	if _, err := os.Lstat(filepath.Join(dir, "node_id")); !errors.Is(err, os.ErrNotExist) {
		return errors.New("select a joining directory separate from the daemon's own data directory")
	}
	if err := importHostCredential(dir, os.Stdin); err != nil {
		return err
	}
	fmt.Println("Joined host credential stored in the selected profile.")
	return nil
}

func importHostCredential(dir string, input io.Reader) error {
	if service, err := serviceProfile(dir); err != nil {
		return err
	} else if service {
		return errors.New("a service profile cannot hold host authority; select a separate DIBS_DIR")
	}
	raw, err := io.ReadAll(io.LimitReader(input, 256))
	if err != nil {
		return err
	}
	key := strings.TrimSpace(string(raw))
	if len(raw) == 256 {
		return errors.New("host credential input is too long; pass only the issued key on stdin")
	}
	if _, ok := hostauth.Verifier(key); !ok {
		return errors.New("invalid host credential; pass only the issued key on stdin")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if localtransport.Supported() {
		if err := localtransport.CheckDir(dir, false); err != nil {
			return err
		}
	}
	// Publish the mode before the key. Missing, invalid or unreadable keys
	// in this mode always refuse, even if a legacy local.secret is present.
	if err := publishProfileFile(dir, joinedHostMode, "v1\n"); err != nil {
		return err
	}
	return publishProfileFile(dir, hostauth.File, key+"\n")
}

func publishProfileFile(dir, name, value string) error {
	f, err := os.CreateTemp(dir, ".profile-credential-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	if _, err = f.WriteString(value); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), filepath.Join(dir, name))
}
