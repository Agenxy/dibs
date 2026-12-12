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
	const node = "standalone-link-fence"
	fixture := openLinkFenceLedger(t, node)

	// A standalone invitation is a real writer entry point and a board can
	// create it before any agent is registered.
	id, proof := strings.Repeat("c", 32), strings.Repeat("b", 64)
	if _, err := fixture.engine.WriteBoardLink(fixture.ctx, core.OpLinkInvite, core.BoardLink{
		ID: id, Alias: "peer", Remote: "127.0.0.1:4780", Issuer: true,
		InviteVerifier: proof, InviteUntil: time.Now().Add(time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	pin := strings.Repeat("d", 64)
	if _, err := fixture.engine.WriteBoardLink(fixture.ctx, core.OpLinkRedeem, core.BoardLink{
		ID: id, PeerPin: pin, InviteVerifier: proof,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.engine.ReceiveLinkMail(fixture.ctx, id, pin, core.LinkTransfer{
		Sequence: 1, Origin: 1, From: "sender", To: "missing", Type: core.MsgNotify, Body: "fixture",
	}, false); err != nil {
		t.Fatal(err)
	}
	fixture.close(t)

	if _, err := os.Stat(filepath.Join(fixture.dir, ledger.SnapshotName)); !os.IsNotExist(err) {
		t.Fatalf("fixture must have a bare ledger tail: %v", err)
	}
	if old := os.Getenv("DIBS_TEST_LINK_V024_DAEMON"); old != "" {
		out, err := oldReaderPreflight(t, old, fixture.dir, fixture.ledgerPath())
		t.Logf("v0.0.24 preflight: %v %s", err, out)
		if err == nil || !strings.Contains(out, "unsupported reader feature") ||
			!strings.Contains(out, core.FeatureBoardLinks) || !strings.Contains(out, "upgrade dibd") {
			t.Fatalf("v0.0.24 did not give the board-link upgrade message: %v %s", err, out)
		}
	}
	readOnly, err := ledger.OpenReadOnly(fixture.ledgerPath(), node, fixture.box)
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

// DIBS_TEST_LINK_V025_DAEMON can point to the signed v0.0.25 release binary.
func TestV025ReaderRefusesUncompactedHiveLinkLedgerWithUpgrade(t *testing.T) {
	const node = "hive-link-fence"
	fixture := openLinkFenceLedger(t, node)

	now := time.Now()
	offer := core.HiveLinkOffer{
		SourceNode: strings.Repeat("a", 64), TargetNode: strings.Repeat("b", 64),
		SourcePin: strings.Repeat("c", 64), TargetPin: strings.Repeat("d", 64),
		Nonce: strings.Repeat("1", 32), ExpiresAt: now.Add(time.Minute).Unix(),
	}
	link := core.BoardLink{
		ID: offer.ID(), PeerPin: offer.SourcePin,
		Hive: &core.HiveBoardLink{
			Offer: offer,
			Evidence: core.HiveLinkEvidence{
				HiveID: strings.Repeat("f", 64), PeerGeneration: 14, PeerSequence: 40,
				LocalGeneration: 3, LocalSequence: 6, ObservedAt: now, RecordsExpireAt: now.Add(time.Hour).Unix(),
			},
		},
	}
	if _, err := fixture.engine.WriteBoardLink(fixture.ctx, core.OpHiveLinkOffer, link); err != nil {
		t.Fatal("write offer:", err)
	}
	link.Alias, link.Remote = "alpha", "127.0.0.1:4780"
	link.Hive.AcceptedBy = core.HiveLinkLocalAdmin
	if _, err := fixture.engine.WriteBoardLink(fixture.ctx, core.OpHiveLinkAccept, link); err != nil {
		t.Fatal("accept offer:", err)
	}
	fixture.close(t)

	if _, err := os.Stat(filepath.Join(fixture.dir, ledger.SnapshotName)); !os.IsNotExist(err) {
		t.Fatalf("fixture must have a bare ledger tail: %v", err)
	}
	if old := os.Getenv("DIBS_TEST_LINK_V025_DAEMON"); old != "" {
		out, err := oldReaderPreflight(t, old, fixture.dir, fixture.ledgerPath())
		t.Logf("v0.0.25 preflight: %v %s", err, out)
		if err == nil || !strings.Contains(out, "unsupported reader feature") ||
			!strings.Contains(out, core.FeatureHiveLinks) || !strings.Contains(out, "upgrade dibd") {
			t.Errorf("v0.0.25 did not give the hive-link upgrade message: %v %s", err, out)
		}
	}
	readOnly, err := ledger.OpenReadOnly(fixture.ledgerPath(), node, fixture.box)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = readOnly.Close() })
	replayed := core.NewState(node, core.DefaultLimits())
	if _, err := readOnly.Replay(replayed); err != nil {
		t.Fatal(err)
	}
	accepted := replayed.BoardLinks[link.ID]
	if !slices.Contains(replayed.RequiredFeatures, core.FeatureHiveLinks) ||
		!accepted.Ready || accepted.Hive == nil || accepted.Hive.ReceiptSerial != replayed.Serial {
		t.Fatalf("replay lost the reader requirement or accepted hive offer: %v %+v", replayed.RequiredFeatures, accepted)
	}
}

func TestHiveLinkReaderRequirementCoversOfferAcceptAndConfirm(t *testing.T) {
	for _, kind := range []string{core.OpHiveLinkOffer, core.OpHiveLinkAccept, core.OpHiveLinkConfirm} {
		if got := v24Requirements(&core.Op{Kind: kind}); !slices.Equal(got, []string{core.FeatureHiveLinks}) {
			t.Errorf("%s reader requirements = %v, want %s", kind, got, core.FeatureHiveLinks)
		}
	}
}

type linkFenceLedger struct {
	dir    string
	box    *ledger.Box
	disk   *ledger.Ledger
	engine *Engine
	ctx    context.Context
	cancel context.CancelFunc
}

func (f linkFenceLedger) ledgerPath() string {
	return filepath.Join(f.dir, "ledger.jsonl")
}

func (f linkFenceLedger) close(t *testing.T) {
	t.Helper()
	f.cancel()
	<-f.engine.Done()
	if err := f.disk.Close(); err != nil {
		t.Fatal(err)
	}
}

func openLinkFenceLedger(t *testing.T, node string) linkFenceLedger {
	t.Helper()
	dir := t.TempDir()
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
	return linkFenceLedger{dir: dir, box: box, disk: disk, engine: e, ctx: ctx, cancel: cancel}
}
