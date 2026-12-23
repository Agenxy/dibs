// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package ledger

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/boardconfig"
	"github.com/agenxy/dibs/internal/core"
)

func TestRepro901ConfigScopeControls(t *testing.T) {
	for _, cap := range []int64{128 << 20, 64 << 20} {
		dir := t.TempDir()
		raw := fmt.Sprintf("[limits]\nblob_store_bytes = %d\nblob_max_age = \"72h\"\n", cap)
		if err := os.WriteFile(filepath.Join(dir, "dibs.toml"), []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := boardconfig.Load(dir)
		if err != nil || cfg.Limits.BlobStoreBytes != cap {
			t.Fatal("supported store-cap fixture rejected or ignored:", cap, err)
		}
	}
	for _, raw := range []string{"72h", "1h"} {
		if age, err := boardconfig.CheckBlobMaxAge(raw); err != nil || age <= 0 {
			t.Fatal("supported age fixture rejected:", raw, err)
		}
	}
	for _, key := range []string{"post_retention", "terminal_retention"} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "dibs.toml"), []byte("[limits]\n"+key+" = 8\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := boardconfig.Load(dir); err == nil {
			t.Fatal("scope control: this safety default unexpectedly became an operator setting:", key)
		}
	}
}

// Historical nil carriers intentionally keep the old divergence. This test
// first ran RED expecting equality on cd211103; the captured baseline is not a
// claim that the new policy retroactively repairs already-written operations.
func TestLegacy901HistoricalLimitDependenceIsUnchanged(t *testing.T) {
	for _, kind := range []string{"posts", "terminal-mail", "blob-store-cap", "recorded-blob-age-control"} {
		t.Run(kind, func(t *testing.T) {
			high, low := retention901Limits(kind)
			led, path := newLedger(t)
			live := core.NewState("test", high)
			retention901History(t, led, live, kind, false)
			want := retention901View(live, kind)
			if len(want) != map[string]int{"posts": 5, "terminal-mail": 5, "blob-store-cap": 3, "recorded-blob-age-control": 3}[kind] {
				t.Fatal("setup: writer did not retain the intended high-limit history:", want)
			}
			if err := led.Close(); err != nil {
				t.Fatal(err)
			}
			control := retention901Replay(t, path, high, false)
			if !reflect.DeepEqual(retention901View(control, kind), want) || control.Serial != live.Serial {
				t.Fatal("setup: same-limit raw replay differs from the writer")
			}
			lowerRaw := retention901Replay(t, path, low, false)
			compacted := retention901Replay(t, path, high, true)
			if !reflect.DeepEqual(retention901View(compacted, kind), want) || compacted.Serial != live.Serial {
				t.Fatal("setup: same-limit compaction changed the historical contents")
			}
			header, exists, err := SnapshotAnchor(path)
			info, statErr := os.Stat(path)
			if err != nil || !exists || header.Serial != live.Serial || statErr != nil || info.Size() != 0 {
				t.Fatal("setup: actual compactor did not move the complete prefix into its snapshot:", header, err, statErr)
			}
			lowerSnapshot := retention901Replay(t, path, low, false)
			for _, state := range []*core.State{lowerRaw, lowerSnapshot} {
				if state.Serial != live.Serial || state.Limits != low {
					t.Fatal("setup: replay did not use the requested policy at the same historical serial")
				}
			}
			rawView, snapshotView := retention901View(lowerRaw, kind), retention901View(lowerSnapshot, kind)
			t.Logf("kind=%s serial=%d writer=%v same-policy=%v lower-raw=%v lower-snapshot=%v",
				kind, live.Serial, want, retention901View(control, kind), rawView, snapshotView)
			expectedRaw := want
			if kind != "recorded-blob-age-control" {
				expectedRaw = want[len(want)-2:]
			}
			if !reflect.DeepEqual(rawView, expectedRaw) || !reflect.DeepEqual(snapshotView, want) {
				t.Error("known legacy behavior changed; nil carriers must keep the historical fold")
			}
		})
	}
}

func TestRecorded901RawAndSnapshotTailIgnoreCurrentDropLimits(t *testing.T) {
	for _, kind := range []string{"posts", "terminal-mail", "blob-store-cap", "recorded-blob-age-control"} {
		t.Run(kind, func(t *testing.T) {
			written, low := retention901Limits(kind)
			high := written
			high.PostRetention, high.TerminalRetention, high.BlobStoreBytes = 128, 128, 512<<20
			led, path := newLedger(t)
			live := core.NewState("test", written)
			retention901History(t, led, live, kind, true)
			if len(retention901View(live, kind)) != map[string]int{"posts": 5, "terminal-mail": 5, "blob-store-cap": 3, "recorded-blob-age-control": 3}[kind] {
				t.Fatal("setup: recorded policy did not retain the intended prefix")
			}
			// Real recent tail remains in the ledger when the default-window
			// compactor snapshots the old prefix. No snapshot is installed by hand.
			apply(t, live, led, &core.Op{Kind: core.OpSetSlot, Token: "reader", Text: "recent tail"}, t0.Add(49*time.Hour))
			if err := led.Close(); err != nil {
				t.Fatal(err)
			}
			for _, current := range []core.Limits{low, written, high} {
				retention901EqualState(t, retention901Replay(t, path, current, false), live, current)
			}
			retention901EqualState(t, retention901Replay(t, path, written, true), live, written)
			header, exists, err := SnapshotAnchor(path)
			info, statErr := os.Stat(path)
			if err != nil || !exists || header.Serial != live.Serial-1 || statErr != nil || info.Size() == 0 ||
				!slices.Contains(header.Features, core.FeatureRetentionInputs) {
				t.Fatal("setup: expected a fenced native snapshot AND a nonempty tail:", header, err, statErr)
			}
			for _, current := range []core.Limits{low, written, high} {
				retention901EqualState(t, retention901Replay(t, path, current, false), live, current)
			}
		})
	}
}

// Compare the complete JSON-visible historical state, not just counts or boot
// success. Limits alone are intentionally current configuration, not history.
func retention901EqualState(t *testing.T, got, want *core.State, current core.Limits) {
	t.Helper()
	if got.Limits != current {
		t.Fatal("replay replaced the current admission policy with historical configuration")
	}
	left, right := *got, *want
	left.Limits, right.Limits = core.Limits{}, core.Limits{}
	a, err := json.Marshal(left)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(right)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b) {
		t.Fatalf("historical state differs under changed current limits:\ngot %s\nwant %s", a, b)
	}
}

func retention901Limits(kind string) (core.Limits, core.Limits) {
	high := core.DefaultLimits()
	high.PostRetention, high.TerminalRetention = 8, 8
	high.BlobStoreBytes, high.BlobMaxAge = 128<<20, 72*time.Hour
	low := high
	switch kind {
	case "posts":
		low.PostRetention = 2
	case "terminal-mail":
		low.TerminalRetention = 2
	case "blob-store-cap":
		low.BlobStoreBytes = 64 << 20 // both caps can hold the production maximum blob
	case "recorded-blob-age-control":
		low.BlobMaxAge = time.Hour // Sweep already carries its accepted max age
	}
	return high, low
}

func retention901History(t *testing.T, led *Ledger, state *core.State, kind string, recorded bool) {
	t.Helper()
	now := t0
	write := func(op *core.Op) core.Result {
		t.Helper()
		if recorded {
			op.Retention = core.PlanRetentionInputs(op, state.Limits)
		}
		if op.Kind == core.OpPutBlob {
			var err error
			op.BlobAdmission, err = state.PlanBlobAdmission(op, now)
			if err != nil {
				t.Fatal("setup: modern blob policy:", err)
			}
		}
		if err := state.Admit(op); err != nil {
			t.Fatal("setup: admission:", op.Kind, err)
		}
		before := state.Serial
		result := apply(t, state, led, op, now)
		if state.Serial != before+1 {
			t.Fatal("setup: intended historical operation was not actually ledgered:", op.Kind)
		}
		now = now.Add(time.Millisecond)
		return result
	}
	if recorded {
		write(&core.Op{Kind: core.OpRequireV24Features, RequiredFeatures: []string{core.FeatureRetentionInputs}})
	}
	for _, name := range []string{"writer", "reader"} {
		write(&core.Op{Kind: core.OpRegister, Name: name, NewToken: name, Nonce: name, AgentKind: core.KindPersistent})
		write(&core.Op{Kind: core.OpAckBoard, Token: name})
	}
	switch kind {
	case "posts":
		write(&core.Op{Kind: core.OpSpaceOpen, Token: "writer", Space: "history", Text: "history"})
		for n := range 5 {
			write(&core.Op{Kind: core.OpSpacePost, Token: "writer", Space: "history", Body: fmt.Sprintf("post-%d", n)})
		}
	case "terminal-mail":
		for n := range 5 {
			r := write(&core.Op{Kind: core.OpSendMessage, Token: "writer", To: "reader", MsgType: core.MsgNotify, Body: fmt.Sprintf("mail-%d", n)})
			write(&core.Op{Kind: core.OpAckMessage, Token: "reader", MsgSerial: r["msg_serial"].(uint64)})
		}
	default:
		write(&core.Op{Kind: core.OpRequireV24Features, RequiredFeatures: []string{core.FeatureBlobAdmissionInputs}})
		for n := range 3 {
			// Metadata-only puts: no claim about staging attachment bytes.
			write(&core.Op{Kind: core.OpPutBlob, Token: "writer", Blob: fmt.Sprintf("sha256:%064x", n+1), Size: 24 << 20})
		}
	}
	if kind != "posts" {
		// A no-op sweep would not exist in the ledger. A recorded liveness
		// transition makes this a real sweep even when high retention keeps all
		// objects. Recorded age stays 72h in BOTH replays (negative control).
		now = t0.Add(time.Second)
		if kind == "recorded-blob-age-control" {
			now = t0.Add(2 * time.Hour)
		}
		write(&core.Op{Kind: core.OpSweep, StaleAgents: []string{"writer"}, BlobMaxAge: 72 * time.Hour})
	}
}

func retention901Replay(t *testing.T, path string, limits core.Limits, compact bool) *core.State {
	t.Helper()
	box, err := LoadKey(filepath.Join(filepath.Dir(path), "key"))
	if err != nil {
		t.Fatal(err)
	}
	open := OpenReadOnly
	if compact {
		open = Open
	}
	led, err := open(path, "test", box)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = led.Close() }()
	if compact {
		led.KeepHistory(boardconfig.DefaultLedgerHistory)
		led.clock = func() time.Time { return t0.Add(boardconfig.DefaultLedgerHistory + 24*time.Hour) }
		t.Logf("native compactor history=%s", boardconfig.DefaultLedgerHistory)
	}
	state := core.NewState("test", limits)
	if _, err := led.Replay(state); err != nil {
		t.Fatal("native replay refused fixture:", err)
	}
	return state
}

func retention901View(state *core.State, kind string) []string {
	var view []string
	switch kind {
	case "posts":
		for _, post := range state.Spaces["history"].Posts {
			view = append(view, post.Body)
		}
	case "terminal-mail":
		for _, message := range state.Messages {
			view = append(view, message.Body)
		}
	default:
		for id := range state.Blobs {
			view = append(view, id)
		}
	}
	slices.Sort(view)
	return view
}
