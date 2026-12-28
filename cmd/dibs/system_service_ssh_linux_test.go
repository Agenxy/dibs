// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"filippo.io/age"
	"github.com/fsnotify/fsnotify"
	"golang.org/x/crypto/ssh"

	"github.com/agenxy/dibs/internal/boardbackup"
	"github.com/agenxy/dibs/internal/machineid"
	"github.com/agenxy/dibs/internal/procexec"
)

func (f *nativeSystemFixture) proveSSHBackup(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	auth := filepath.Join(f.plan.home, "ssh-fixture")
	if err := os.MkdirAll(auth, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(auth, f.uid, f.gid); err != nil {
		t.Fatal(err)
	}
	key, hostSigner, server := f.prepareSSHKeys(t, auth, listener.Addr().String())
	receiver, err := os.MkdirTemp(f.root, "receiver-")
	if err != nil {
		t.Fatal(err)
	}
	storageRaw := "dibs-native-ssh-fixture-" + listener.Addr().String()
	storageCommand := procexec.Command(t.Context(), f.cli, "backup", "machine-id")
	storageCommand.Env = append(diagnosticFixtureEnv(receiver, receiver, "127.0.0.1:1"), machineid.EnvOverride+"="+storageRaw)
	storage, err := storageCommand.Output()
	if err != nil {
		t.Fatal(err)
	}
	signer, err := f.asAccount(t, "backup", "signing-key")
	if err != nil {
		t.Fatal("initialize fixture backup signer as its real owner", err, string(signer))
	}
	hub, err := f.asAccount(t, "backup", "machine-id")
	if err != nil {
		t.Fatal(err)
	}
	identity, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	enrollment := boardbackup.Enrollment{
		Version: 1, Hub: strings.TrimSpace(string(hub)),
		Storage: strings.TrimSpace(string(storage)), Custody: strings.Repeat("c", 32),
		Recipient: identity.Recipient().String(), Signer: strings.TrimSpace(string(signer)),
	}
	public, err := json.Marshal(enrollment)
	if err != nil {
		t.Fatal(err)
	}
	publicPath := filepath.Join(auth, "recipient.json")
	f.writeOwnedFile(t, publicPath, public)
	port := fmt.Sprint(listener.Addr().(*net.TCPAddr).Port)
	configured, err := f.asAccount(t, "backup", "configure", "--recipient", publicPath, "--host", "fixture@127.0.0.1",
		"--port", port, "--ssh-key", key, "--known-hosts", filepath.Join(auth, "known-hosts"))
	if err != nil {
		t.Fatal("configure real SSH backup", err, string(configured))
	}
	completed := make(chan error, 2)
	go func() {
		for range 2 { // one real transfer, then one deliberately mismatched pin
			conn, err := listener.Accept()
			if err == nil {
				err = f.serveSSHReceiver(ctx, conn, server, receiver, storageRaw)
			}
			completed <- err
		}
	}()
	stageSeen, watchError := watchNativeVerificationStage(t, ctx, f.plan.dir)
	// Persistent timers may catch up immediately. Observe before activating
	// the timer so a successful early transfer cannot race past the probe.
	f.installBackupPlan(t)
	f.control(t, "start", systemBackupLabel+".service")
	select {
	case err := <-completed:
		if err != nil {
			t.Fatal("real fixture receiver failed", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("real fixture receiver did not finish")
	}
	select {
	case <-stageSeen:
	case err := <-watchError:
		t.Fatal("verification-stage observer failed", err)
	case <-time.After(5 * time.Second):
		t.Fatal("real backup never entered its local verification stage")
	}
	status, err := boardbackup.LoadStatus(f.plan.dir)
	if err != nil || status.Error != "" || status.Stored == nil || status.LastGood.IsZero() {
		t.Fatal("sandboxed backup did not persist a verified transfer", status, err)
	}
	receipt, err := boardbackup.ReadReceipt(filepath.Join(receiver, status.Stored.Name+".receipt.json"))
	if err != nil || boardbackup.VerifyReceipt(receipt, enrollment.Signer) != nil {
		t.Fatal("real receiver lacks the enrolled signed receipt", err)
	}
	ciphertext, err := os.ReadFile(filepath.Join(receiver, status.Stored.Name))
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(ciphertext)
	if hex.EncodeToString(digest[:]) != receipt.SHA256 || receipt.SHA256 != status.Stored.SHA256 {
		t.Fatal("receiver bytes, signed receipt and sender status disagree")
	}
	// Force the NEXT scheduled transfer, without changing its production argv
	// or the clock. Otherwise the verified-same-UTC-day skip hides the bad pin.
	status.Stored.Day = "2000-01-01"
	data, err := json.Marshal(status)
	if err != nil {
		t.Fatal(err)
	}
	f.writeOwnedFile(t, filepath.Join(f.plan.dir, boardbackup.StatusFile), data)
	_, wrongPrivate, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	wrong, err := ssh.NewSignerFromKey(wrongPrivate)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(wrong.PublicKey().Marshal(), hostSigner.PublicKey().Marshal()) {
		t.Fatal("wrong-host-key control accidentally reused the real key")
	}
	f.writeOwnedFile(t, filepath.Join(auth, "known-hosts"),
		fmt.Appendf(nil, "[127.0.0.1]:%s %s", port, ssh.MarshalAuthorizedKey(wrong.PublicKey())))
	out, runErr := procexec.Command(t.Context(), "/usr/bin/systemctl", "--system", "start", systemBackupLabel+".service").CombinedOutput()
	if runErr == nil {
		t.Fatal("mismatched SSH host key was accepted", string(out))
	}
	failed, err := boardbackup.LoadStatus(f.plan.dir)
	if err != nil || !strings.Contains(strings.ToLower(failed.Error), "host key") {
		t.Fatal("wrong host key did not fail visibly in persisted backup status", failed, err)
	}
}

func watchNativeVerificationStage(t *testing.T, ctx context.Context, dir string) (<-chan struct{}, <-chan error) {
	t.Helper()
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = watcher.Close() })
	if err := watcher.Add(dir); err != nil {
		t.Fatal(err)
	}
	seen := make(chan struct{}, 1)
	failure := make(chan error, 1)
	go func() {
		created := 0
		for {
			select {
			case event, open := <-watcher.Events:
				if !open {
					return
				}
				if event.Has(fsnotify.Create) && strings.HasPrefix(filepath.Base(event.Name), boardbackup.StagePrefix) {
					// One is the daemon's capture; the SECOND is the CLI's
					// plaintext decrypt/replay verification. Seeing only the
					// first must not count as local verification coverage.
					created++
					if created == 2 {
						seen <- struct{}{}
						return
					}
				}
			case err, open := <-watcher.Errors:
				if open {
					failure <- err
				}
				return
			case <-ctx.Done():
				return
			}
		}
	}()
	return seen, failure
}

func (f *nativeSystemFixture) writeOwnedFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(path, f.uid, f.gid); err != nil {
		t.Fatal(err)
	}
}

func (f *nativeSystemFixture) prepareSSHKeys(t *testing.T, auth, address string) (string, ssh.Signer, *ssh.ServerConfig) {
	t.Helper()
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	client, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := ssh.MarshalPrivateKey(private, "isolated system-unit fixture")
	if err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(auth, "transport-key")
	f.writeOwnedFile(t, key, pem.EncodeToMemory(encoded))
	_, hostPrivate, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	host, err := ssh.NewSignerFromKey(hostPrivate)
	if err != nil {
		t.Fatal(err)
	}
	_, port, err := net.SplitHostPort(address)
	if err != nil {
		t.Fatal(err)
	}
	f.writeOwnedFile(t, filepath.Join(auth, "known-hosts"),
		fmt.Appendf(nil, "[127.0.0.1]:%s %s", port, ssh.MarshalAuthorizedKey(host.PublicKey())))
	server := &ssh.ServerConfig{PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
		if !bytes.Equal(key.Marshal(), client.PublicKey().Marshal()) {
			return nil, errors.New("fixture refused an unexpected client key")
		}
		return nil, nil
	}}
	server.AddHostKey(host)
	return key, host, server
}

func (f *nativeSystemFixture) serveSSHReceiver(
	ctx context.Context, conn net.Conn, config *ssh.ServerConfig, receiver, storageRaw string,
) error {
	defer func() { _ = conn.Close() }()
	if err := conn.SetDeadline(time.Now().Add(30 * time.Second)); err != nil {
		return err
	}
	server, channels, requests, err := ssh.NewServerConn(conn, config)
	if err != nil {
		return err
	}
	defer func() { _ = server.Close() }()
	go ssh.DiscardRequests(requests)
	session := <-channels
	if session == nil || session.ChannelType() != "session" {
		return errors.New("fixture requires an SSH session channel")
	}
	channel, calls, err := session.Accept()
	if err != nil {
		return err
	}
	defer func() { _ = channel.Close() }()
	for call := range calls {
		var command struct{ Name string }
		valid := call.Type == "exec" && ssh.Unmarshal(call.Payload, &command) == nil && command.Name == "dibs-backup"
		if err := call.Reply(valid, nil); err != nil {
			return err
		}
		if !valid {
			continue
		}
		cmd := procexec.Command(ctx, f.cli, "backup", "receive", "--dir", receiver)
		cmd.Env = append(diagnosticFixtureEnv(receiver, receiver, "127.0.0.1:1"), machineid.EnvOverride+"="+storageRaw)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = channel, channel, channel.Stderr()
		err := cmd.Run()
		var status uint32
		if err != nil {
			status = 1
		}
		if _, sendErr := channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{status})); sendErr != nil {
			return errors.Join(err, sendErr)
		}
		_ = channel.Close()
		_ = server.Wait() // OpenSSH disconnects after receiving exit status and EOF.
		return err
	}
	return errors.New("fixture SSH client did not request the forced receiver command")
}
