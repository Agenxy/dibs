// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/agenxy/dibs/internal/boardconfig"
	"github.com/agenxy/dibs/internal/hostauth"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/paths"
	"github.com/agenxy/dibs/internal/supgang"
)

type defaultJoin struct {
	board, from, pin string
	importCredential bool
}

func (j defaultJoin) run() error {
	for _, name := range []string{"DIBS_DIR", "DIBS_ADDR", clientTransportEnv, boardPeerEnv, "DIBS_HOST_ID"} {
		if os.Getenv(name) != "" {
			return fmt.Errorf("default-profile join requires the normal selection; unset %s and retry", name)
		}
	}
	selected, err := paths.SelectDir(false)
	if err != nil {
		return err
	}
	dir := filepath.Clean(selected.Dir)
	if !filepath.IsAbs(dir) {
		return errors.New("cannot resolve the absolute default profile path; check the home directory or service pin")
	}
	if err := checkJoinDirectory(dir); err != nil {
		return err
	}
	if j.from == "" {
		return errors.New("--default needs --from <fenced-board>; " +
			"stop the old board and move its entire directory aside first")
	}
	from, err := filepath.Abs(j.from)
	if err != nil {
		return err
	}
	host, err := fencedHostID(from)
	if err != nil {
		return err
	}
	remote, pin, err := j.target()
	if err != nil {
		return err
	}
	if !j.importCredential {
		label, _ := os.Hostname()
		if label == "" {
			label = "joined-host"
		}
		fmt.Printf("Default profile: %s\nOn the hub, run:\n  dibs host add %s --host-id %s\n",
			dir, shellArg(label), shellArg(host))
		fmt.Printf("Transfer the issued host credential privately and supply it on stdin to:\n"+
			"  dibs mcp-config --board %s --default --from %s --pin %s --credential-stdin\n",
			shellArg(remote), shellArg(from), pin)
		return nil
	}
	return installDefaultJoin(dir, from, remote, pin, host)
}

func (j defaultJoin) target() (string, string, error) {
	remote, peer, err := resolveBoardPeer(j.board)
	if errors.Is(err, errNotAPeer) {
		remote, err = j.board, checkBoardAddr(j.board)
	}
	if err != nil {
		return "", "", err
	}
	remote, err = authenticatedRemote(remote)
	if err != nil {
		return "", "", err
	}
	pin := j.pin
	if pin == "" && peer != nil {
		if svc, ok := peer.Service(supgang.ServiceName); ok && svc.Valid() == nil && port(remote) == fmt.Sprint(svc.Port) {
			pin = svc.KeyPin
		}
	}
	if pin == "" {
		return "", "", errors.New("use --pin with the board key from dibs fingerprint on the hub " +
			"(dibs fingerprint --join for the joined listener), or name a Supgang peer advertising that key")
	}
	return remote, pin, checkPinShape(pin)
}

func checkJoinDirectory(dir string) error {
	if err := ensureJoinStopped(dir); err != nil {
		return err
	}
	return checkEmptyJoinDirectory(dir)
}

func ensureJoinStopped(dir string) error {
	live, err := paths.LiveDaemons()
	if err != nil {
		return fmt.Errorf("cannot check local daemons; repair the run registry and retry: %w", err)
	}
	for _, d := range live {
		if d.Unknown || !d.IsStranger(dir) {
			return fmt.Errorf("cannot join in %s while a local dibd may be serving it; "+
				"run dibs stop, disable its service, then move the board aside", dir)
		}
	}
	return nil
}

func checkEmptyJoinDirectory(dir string) error {
	if localtransport.Supported() {
		if err := localtransport.CheckDir(dir, false); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, item := range entries {
		switch item.Name() {
		case "ledger.jsonl", "snapshot.dibs", "node_id":
			return fmt.Errorf("%s is still a local board (%s); "+
				"run dibs stop, disable its service, and move the whole board directory aside", dir, item.Name())
		}
	}
	for _, item := range entries {
		if item.Name() != "lock" || !item.Type().IsRegular() {
			return fmt.Errorf("%s already holds a profile; move it aside before joining the default profile", dir)
		}
	}
	return nil
}

func fencedHostID(dir string) (string, error) {
	if err := ensureJoinStopped(dir); err != nil {
		return "", err
	}
	if localtransport.Supported() {
		if err := localtransport.CheckDir(dir, false); err != nil {
			return "", fmt.Errorf("--from needs the private fenced board directory: %w", err)
		}
	}
	if info, err := os.Lstat(filepath.Join(dir, "ledger.jsonl")); err != nil || !info.Mode().IsRegular() {
		return "", errors.New("--from needs the fenced board's ledger.jsonl; " +
			"use the whole directory moved aside after stopping its daemon")
	}
	id := identityOnDisk(dir)
	if id == "" {
		return "", errors.New("the fenced board has no recorded HostID; " +
			"restore the old directory and confirm the host identity before joining")
	}
	return id, nil
}

func installDefaultJoin(dir, from, remote, pin, host string) error {
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return err
	}
	stage, err := os.MkdirTemp(filepath.Dir(dir), ".dibs-join-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(stage) }()
	if _, err := trustPinned(stage, hostPort(remote), pin); err != nil {
		return err
	}
	if err := stageDefaultJoin(stage, from, remote, host); err != nil {
		return err
	}
	if err := verifyJoinHost(stage, remote, host); err != nil {
		return err
	}
	if err := publishDefaultJoin(stage, dir); err != nil {
		return err
	}
	fmt.Printf("Default profile at %s joined %s as %s. Run dibs doctor.\n", dir, remote, host)
	return nil
}

func stageDefaultJoin(stage, from, remote, host string) error {
	cfg, err := boardconfig.Load(from)
	if err != nil {
		return fmt.Errorf("cannot read fenced board configuration: %w", err)
	}
	var body bytes.Buffer
	settings := map[string]any{"addr": hostPort(remote), "client_transport": "https"}
	if len(cfg.Wake.Exec) != 0 {
		settings["wake"] = map[string]any{"exec": cfg.Wake.Exec}
	}
	if err := toml.NewEncoder(&body).Encode(settings); err != nil {
		return err
	}
	for name, value := range map[string]string{"dibs.toml": body.String(), "host_id": host + "\n"} {
		if err := publishProfileFile(stage, name, value); err != nil {
			return err
		}
	}
	for _, name := range []string{nonceStore, scopedNonceStore} {
		data, err := localtransport.ReadPrivateFile(filepath.Join(from, name))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if err := publishProfileFile(stage, name, string(data)); err != nil {
			return err
		}
	}
	return importHostCredential(stage, os.Stdin)
}

// The host wake fence is read-only and checks the enrolled HostID even when
// the named wake is absent. Authentication alone would accept another host's
// otherwise valid credential.
func verifyJoinHost(dir, remote, host string) error {
	body, err := json.Marshal(map[string]any{"id": 1, "host": host})
	if err != nil {
		return err
	}
	req, err := http.NewRequest(http.MethodPost, remote+"/api/wake-owed", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Dibs-Local", "joined-host-profile")
	transport := &guardedTransport{dir: dir, next: &http.Transport{}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second, CheckRedirect: localtransport.RefuseRedirect}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("cannot verify the hub and host credential: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	var result struct {
		Owed     *bool
		Accepted *bool
		Error    string
	}
	if json.NewDecoder(http.MaxBytesReader(nil, resp.Body, 4096)).Decode(&result) == nil {
		if resp.StatusCode == http.StatusOK && result.Owed != nil {
			return nil
		}
		// With no pending wake, the authenticated handler denies the lookup
		// after checking the HostID. The credential gate returns a different
		// envelope (code/message/hint) and a HostID mismatch returns 403.
		if resp.StatusCode == http.StatusUnauthorized && result.Accepted != nil &&
			!*result.Accepted && result.Error == "wake fence not available" {
			return nil
		}
	}
	return fmt.Errorf("hub did not verify the host credential for %s; "+
		"ask the hub admin to check dibs host list (%s)", host, resp.Status)
}

func publishDefaultJoin(stage, dir string) error {
	if err := checkJoinDirectory(dir); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	// #nosec G304 -- selected user's private profile.
	lock, err := os.OpenFile(filepath.Join(dir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	if err := paths.LockExclusive(lock, false); err != nil {
		_ = lock.Close()
		return fmt.Errorf("cannot lock %s for joining; stop the local dibd with dibs stop and retry: %w", dir, err)
	}
	defer func() { _ = paths.UnlockAndClose(lock) }()
	if err := checkEmptyJoinDirectory(dir); err != nil {
		return err
	}
	return moveJoinedFiles(stage, dir, hostPort(configuredAddr(stage)))
}

func moveJoinedFiles(stage, dir, authority string) (err error) {
	// Mark the client profile before publishing any settings, with the
	// credential last. Daemons recheck the marker while holding this lock.
	files := []string{
		joinedHostMode, "dibs.toml", "host_id", "trusted-certs.pem",
		forwardTrustName(authority), nonceStore, scopedNonceStore, hostauth.File,
	}
	var moved []string
	defer func() {
		if err != nil {
			for i := len(moved) - 1; i >= 0; i-- {
				err = errors.Join(err, os.Remove(moved[i]))
			}
		}
	}()
	for _, name := range files {
		from, to := filepath.Join(stage, name), filepath.Join(dir, name)
		if _, statErr := os.Lstat(from); errors.Is(statErr, os.ErrNotExist) {
			continue
		}
		if err := os.Rename(from, to); err != nil {
			return err
		}
		moved = append(moved, to)
	}
	return nil
}
