// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/ledger"
)

// Set DIBS_TEST_LINK_V024_DAEMON to a dibd built at the published v0.0.24
// tag to exercise its actual read-only preflight against the encrypted tail.
func TestV024ReaderRefusesUncompactedBoardLinkLedgerWithUpgrade(t *testing.T) {
	dir := t.TempDir()
	node := "standalone-link-fence"
	for name, body := range map[string]string{"node_id": node, "local.secret": strings.Repeat("a", 64)} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	box, err := ledger.LoadOrCreateKey(filepath.Join(dir, "key"))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "ledger.jsonl")
	disk, err := ledger.Open(path, node, box)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = disk.Close() })
	e := New(core.NewState(node, core.DefaultLimits()), disk, deadProber{})
	ctx, cancel := context.WithCancel(t.Context())
	go e.Run(ctx)
	t.Cleanup(func() { cancel(); <-e.Done() })

	// A standalone invitation is a real writer entry point and a board can
	// create it before any agent is registered.
	id, proof := strings.Repeat("c", 32), strings.Repeat("b", 64)
	if _, err := e.WriteBoardLink(ctx, core.OpLinkInvite, core.BoardLink{
		ID: id, Alias: "peer", Remote: "127.0.0.1:4780", Issuer: true,
		InviteVerifier: proof, InviteUntil: time.Now().Add(time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	pin := strings.Repeat("d", 64)
	if _, err := e.WriteBoardLink(ctx, core.OpLinkRedeem, core.BoardLink{
		ID: id, PeerPin: pin, InviteVerifier: proof,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.ReceiveLinkMail(ctx, id, pin, core.LinkTransfer{
		Sequence: 1, Origin: 1, From: "sender", To: "missing", Type: core.MsgNotify, Body: "fixture",
	}, false); err != nil {
		t.Fatal(err)
	}
	cancel()
	<-e.Done()
	if err := disk.Close(); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(filepath.Join(dir, ledger.SnapshotName)); !os.IsNotExist(err) {
		t.Fatalf("fixture must have a bare ledger tail: %v", err)
	}
	if old := os.Getenv("DIBS_TEST_LINK_V024_DAEMON"); old != "" {
		out, err := oldReaderPreflight(t, old, dir, path)
		t.Logf("v0.0.24 preflight: %v %s", err, out)
		if err == nil || !strings.Contains(out, "unsupported reader feature") ||
			!strings.Contains(out, core.FeatureBoardLinks) || !strings.Contains(out, "upgrade dibd") {
			t.Fatalf("v0.0.24 did not give the board-link upgrade message: %v %s", err, out)
		}
	}
	readOnly, err := ledger.OpenReadOnly(path, node, box)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = readOnly.Close() })
	replayed := core.NewState(node, core.DefaultLimits())
	if _, err := readOnly.Replay(replayed); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(replayed.RequiredFeatures, core.FeatureBoardLinks) ||
		!slices.Contains(replayed.RequiredFeatures, core.FeatureBoardLinkMail) ||
		!replayed.BoardLinks[id].Ready || replayed.BoardLinkMail[id] == nil {
		t.Fatalf("replay lost the reader requirement or the link invitation: %v", replayed.RequiredFeatures)
	}
}

func TestBoardLinkReaderRequirementCoversEnrollmentAndMail(t *testing.T) {
	for _, feature := range []struct {
		name  string
		kinds []string
	}{
		{core.FeatureBoardLinks, []string{
			core.OpLinkInvite, core.OpLinkPrepare, core.OpLinkRedeem, core.OpLinkConfirm, core.OpLinkRevoke,
		}},
		{core.FeatureBoardLinkMail, []string{
			core.OpLinkEnqueue, core.OpLinkReceive, core.OpLinkRefuse, core.OpLinkReceipt,
		}},
	} {
		for _, kind := range feature.kinds {
			if got := v24Requirements(&core.Op{Kind: kind}); !slices.Equal(got, []string{feature.name}) {
				t.Errorf("%s reader requirements = %v, want %s", kind, got, feature.name)
			}
		}
	}
}
