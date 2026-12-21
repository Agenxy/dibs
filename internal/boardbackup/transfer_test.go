// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build darwin || linux

package boardbackup

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func TestBackupTransferUsesPinnedSSHAndPersistsSignedReceipt(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("OpenSSH client is not installed")
	}
	_, hostKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	hostSigner, err := ssh.NewSignerFromKey(hostKey)
	if err != nil {
		t.Fatal(err)
	}
	_, clientKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	clientSigner, err := ssh.NewSignerFromKey(clientKey)
	if err != nil {
		t.Fatal(err)
	}
	config := &ssh.ServerConfig{PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
		if !bytes.Equal(key.Marshal(), clientSigner.PublicKey().Marshal()) {
			return nil, errors.New("unexpected fixture client key")
		}
		return nil, nil
	}}
	config.AddHostKey(hostSigner)
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	dir := filepath.Join(t.TempDir(), "receiver")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	auth := t.TempDir()
	private, err := ssh.MarshalPrivateKey(clientKey, "backup transfer fixture")
	if err != nil {
		t.Fatal(err)
	}
	clientIdentity := filepath.Join(auth, "client")
	if err := os.WriteFile(clientIdentity, pem.EncodeToMemory(private), 0o600); err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	pins := filepath.Join(auth, "known hosts")
	knownHost := fmt.Sprintf("[127.0.0.1]:%d %s", port, ssh.MarshalAuthorizedKey(hostSigner.PublicKey()))
	if err := os.WriteFile(pins, []byte(knownHost), 0o600); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(auth, "verified.age")
	const payload = "fixture for previously verified sealed bytes"
	if err := os.WriteFile(archive, []byte(payload), 0o600); err != nil {
		t.Fatal(err)
	}
	const storage = "loopback"
	receipt := *backupAddRequest(storage, payload).Receipt
	if err := receipt.sign(clientKey); err != nil {
		t.Fatal(err)
	}
	transfer := TransferConfig{
		Enrollment: Enrollment{Storage: storage},
		Host:       "fixture@127.0.0.1", Port: port, SSHKey: clientIdentity, KnownHosts: pins,
	}
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	served := make(chan error, 2)
	go func() {
		for range 2 {
			conn, err := listener.Accept()
			if err == nil {
				err = serveBackupSSHFixture(ctx, conn, config, dir, storage)
			}
			served <- err
		}
	}()
	stored, err := transfer.upload(ctx, archive, receipt)
	if err != nil {
		t.Fatal(err)
	}
	list, err := transfer.ListRemote(ctx)
	if err != nil || len(list) != 1 || list[0] != stored {
		t.Fatalf("archive list differs from upload: %v, %v", list, err)
	}
	for range 2 {
		if err := <-served; err != nil {
			t.Fatal(err)
		}
	}
	sidecar, err := ReadReceipt(filepath.Join(dir, archiveName(stored)+".receipt.json"))
	if err != nil || !bytes.Equal(sidecar.Sig, receipt.Sig) {
		t.Fatalf("receiver did not store the signed receipt: %v", err)
	}
}

func serveBackupSSHFixture(ctx context.Context, conn net.Conn, config *ssh.ServerConfig, dir, storage string) error {
	defer func() { _ = conn.Close() }()
	if deadline, ok := ctx.Deadline(); ok {
		if err := conn.SetDeadline(deadline); err != nil {
			return err
		}
	}
	sshConn, channels, global, err := ssh.NewServerConn(conn, config)
	if err != nil {
		return err
	}
	defer func() { _ = sshConn.Close() }()
	go ssh.DiscardRequests(global)
	session := <-channels
	if session == nil || session.ChannelType() != "session" {
		return errors.New("expected one non-forwarding SSH session")
	}
	channel, requests, err := session.Accept()
	if err != nil {
		return err
	}
	defer func() { _ = channel.Close() }()
	for request := range requests {
		var command struct{ Name string }
		valid := request.Type == "exec" && ssh.Unmarshal(request.Payload, &command) == nil && command.Name == "dibs-backup"
		if err := request.Reply(valid, nil); err != nil {
			return err
		}
		if !valid {
			continue
		}
		err := receive(ctx, dir, DefaultKeep, storage, time.Now(), channel, channel)
		var status uint32
		if err != nil {
			status = 1
			_, _ = fmt.Fprintln(channel.Stderr(), err)
		}
		_, sent := channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{status}))
		return errors.Join(err, sent)
	}
	return errors.New("client did not invoke the backup command")
}
