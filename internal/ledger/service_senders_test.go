// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package ledger

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/procexec"
)

func TestServiceAuthorityReplaySnapshotAndActualOldReader(t *testing.T) {
	dir := t.TempDir()
	for name, body := range map[string]string{"node_id": "service-reader", "local.secret": strings.Repeat("a", 64)} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	box, err := LoadOrCreateKey(filepath.Join(dir, "key"))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "ledger.jsonl")
	l, err := Open(path, "service-reader", box)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	s := core.NewState("service-reader", core.DefaultLimits())
	// JSON canonicalizes a zero-offset timestamp to time.UTC. A time.Local
	// pointer in a UTC host represents the same instant but is not DeepEqual;
	// canonical fixture input keeps the full authority/dedup assertions exact.
	now := time.Unix(100, 0).UTC()
	apply(t, s, l, &core.Op{Kind: core.OpRegister, Name: "recipient", NewToken: "fixture-token"}, now)
	apply(t, s, l, &core.Op{Kind: core.OpRequireV24Features, RequiredFeatures: []string{core.FeatureServiceSenders}}, now)
	apply(t, s, l, &core.Op{Kind: core.OpServiceAdd, ServiceSender: &core.ServiceSender{
		ID: "service-job", Name: "Job", Recipients: []string{"recipient"}, RecipientCreated: map[string]uint64{"recipient": s.Agents["recipient"].CreatedSerial}, Verifier: strings.Repeat("b", 64),
		MayAlertHuman: true,
	}}, now)
	apply(t, s, l, &core.Op{Kind: core.OpServiceNotify, ServiceID: "service-job", To: "recipient", MsgType: core.MsgNotify, Body: "PRIVATE-SERVICE-BODY", OpID: "event"}, now)
	apply(t, s, l, &core.Op{Kind: core.OpServiceRevoke, ServiceID: "service-job"}, now)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil || bytes.Contains(raw, []byte("PRIVATE-SERVICE-BODY")) {
		t.Fatal("service body was not encrypted on the normal ledger path", err)
	}
	l, err = Open(path, "service-reader", box)
	if err != nil {
		t.Fatal(err)
	}
	replayed := core.NewState("service-reader", core.DefaultLimits())
	if _, err := l.Replay(replayed); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(s.ServiceSenders, replayed.ServiceSenders) || !reflect.DeepEqual(s.Dedup, replayed.Dedup) || len(replayed.Messages) != 1 {
		t.Fatalf("service authority equal=%v; retry history equal=%v; messages=%d",
			reflect.DeepEqual(s.ServiceSenders, replayed.ServiceSenders),
			reflect.DeepEqual(s.Dedup, replayed.Dedup), len(replayed.Messages))
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	t.Run("old-ledger-reader", func(t *testing.T) { assertActualServiceOldReader(t, dir, path) })
	snapshot := filepath.Join(dir, SnapshotName)
	if err := writeSnapshot(snapshot, SnapshotHeader{Serial: s.Serial, Head: l.headHash, Node: s.NodeID, Created: now}, s, box); err != nil {
		t.Fatal(err)
	}
	_, saved, ok, err := readSnapshot(snapshot, box)
	if err != nil || !ok || !reflect.DeepEqual(saved.ServiceSenders, s.ServiceSenders) {
		t.Fatal("snapshot lost revoked service authority or incarnation pins", err)
	}
	t.Run("old-snapshot-reader", func(t *testing.T) { assertActualServiceOldReader(t, dir, snapshot) })
}

func assertActualServiceOldReader(t *testing.T, dir, path string) {
	t.Helper()
	old := os.Getenv("DIBS_TEST_SERVICE_OLD_DAEMON")
	if old == "" {
		t.Skip("set DIBS_TEST_SERVICE_OLD_DAEMON to the unmodified pre-service dibd for the actual old-reader proof")
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := procexec.Command(ctx, old, "-dir", dir, "-check", "-addr", "127.0.0.1:4777")
	cmd.WaitDelay = time.Second
	cmd.Env = append(os.Environ(), "DIBS_DIR="+dir, "DIBS_NOTIFY=off")
	out, runErr := cmd.CombinedOutput()
	t.Logf("old reader err=%v output=%s", runErr, out)
	if runErr == nil || !strings.Contains(string(out), core.FeatureServiceSenders) {
		t.Fatalf("old reader did not refuse the service feature: %v %s", runErr, out)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("old reader altered protected authority bytes", err)
	}
}
