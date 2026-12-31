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
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"filippo.io/age"
	"golang.org/x/crypto/ssh"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/ledger"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/machineid"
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
	t.Setenv(machineid.EnvOverride, "daily-backup-transport-fixture")
	hubDir, calls := backupCaptureFixture(t)
	identity, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	signer, err := InitSigningKey(hubDir)
	if err != nil {
		t.Fatal(err)
	}
	storage := strings.Repeat("b", 32)
	transfer := TransferConfig{
		Enrollment: Enrollment{
			Version: 1, Hub: machineid.Fingerprint(), Storage: storage, Custody: strings.Repeat("c", 32),
			Recipient: identity.Recipient().String(), Signer: signer,
		},
		Host: "fixture@127.0.0.1", Port: port, SSHKey: clientIdentity, KnownHosts: pins,
	}
	if err := Configure(hubDir, transfer); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	now := time.Now().UTC()
	served := make(chan error, 4)
	go func() {
		for range 4 {
			conn, err := listener.Accept()
			if err == nil {
				err = serveBackupSSHFixture(ctx, conn, config, dir, storage, now)
			}
			served <- err
		}
	}()
	first, err := runBackupAt(ctx, hubDir, true, now, true)
	if err != nil || first.Stored == nil || calls.Load() != 1 {
		t.Fatalf("first scheduled backup did not capture and store one copy: %+v %v", first, err)
	}
	skipped, err := runBackupAt(ctx, hubDir, true, now, true)
	if err != nil || skipped.SkipReason == "" || calls.Load() != 1 {
		t.Fatalf("second scheduled run did not report a skip: %+v %v", skipped, err)
	}
	fresh, err := runBackupAt(ctx, hubDir, false, now, true)
	if err != nil || fresh.Stored == nil || fresh.Stored.Name == first.Stored.Name || calls.Load() != 2 {
		t.Fatalf("explicit run did not capture a second backup: %+v %v", fresh, err)
	}
	offline, err := runBackupAt(ctx, hubDir, true, now, false)
	if err != nil || offline.Stored == nil || offline.SkipReason != "" || calls.Load() != 3 {
		t.Fatalf("an unsynchronized scheduled backup was skipped: %+v, %v", offline, err)
	}
	list, err := transfer.ListRemote(ctx)
	if err != nil || len(list) != 3 || list[0] != *first.Stored || list[1] != *fresh.Stored || list[2] != *offline.Stored {
		t.Fatalf("archive list differs from the uploads: %v, %v", list, err)
	}

	for range 4 {
		if err := <-served; err != nil {
			t.Fatal(err)
		}
	}
	sidecar, err := ReadReceipt(filepath.Join(dir, fresh.Stored.Name+".receipt.json"))
	if err != nil || VerifyReceipt(sidecar, signer) != nil {
		t.Fatalf("receiver did not store the signed receipt: %v", err)
	}
}

func serveBackupSSHFixture(
	ctx context.Context, conn net.Conn, config *ssh.ServerConfig, dir, storage string, now time.Time,
) error {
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
		err := receiveAt(ctx, dir, DefaultKeep, storage, now, true, channel, channel)
		var status uint32
		if err != nil {
			status = 1
			_, _ = fmt.Fprintln(channel.Stderr(), err)
		}
		_, sent := channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{status}))
		return errors.Join(err, sent, closeAfterClient(sshConn, channel))
	}
	return errors.New("client did not invoke the backup command")
}

// closeAfterClient ends the session the way sshd does: the client disconnects
// first. Closing the TCP connection straight after exit-status races OpenSSH's
// own disconnect, and a client that loses that race exits 255 over a completed
// command. The connection deadline bounds the wait.
func closeAfterClient(conn *ssh.ServerConn, channel ssh.Channel) error {
	if err := channel.Close(); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	_ = conn.Wait() // The client's own disconnect is reported as an error.
	return nil
}

func backupCaptureFixture(t *testing.T) (string, *atomic.Int32) {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "dibs-backup-fixture-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	const node = "backup-transfer-fixture"
	for name, content := range map[string]string{"node_id": node, "local.secret": "backup-transfer-fixture-secret"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	box, err := ledger.LoadOrCreateKey(filepath.Join(dir, "key"))
	if err != nil {
		t.Fatal(err)
	}
	led, err := ledger.Open(filepath.Join(dir, ledgerName), node, box)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = led.Close() }()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	cut := new(Capture)
	defer cut.Close()
	if err := cut.Open(root, led, node, 0, core.DefaultLimits(), nil); err != nil {
		t.Fatal(err)
	}
	stage := t.TempDir()
	if err := cut.Stage(t.Context(), stage); err != nil {
		t.Fatal(err)
	}
	var tar bytes.Buffer
	if err := Pack(t.Context(), stage, &tar); err != nil {
		t.Fatal(err)
	}
	listener, err := localtransport.Listen(dir)
	if err != nil {
		t.Fatal(err)
	}
	calls := new(atomic.Int32)
	server := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost || req.URL.Path != CapturePath ||
			req.Header.Get("X-Dibs-Backup") != "capture" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		calls.Add(1)
		w.Header().Set("Trailer", CompleteHeader)
		if _, err := io.Copy(w, bytes.NewReader(tar.Bytes())); err == nil {
			w.Header().Set(CompleteHeader, "yes")
		}
	})}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	t.Cleanup(func() {
		_ = server.Close()
		if err := <-done; err != nil && !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("fixture capture socket shutdown: %v", err)
		}
	})
	return dir, calls
}
