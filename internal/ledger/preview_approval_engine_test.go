// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package ledger

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/engine"
	"github.com/agenxy/dibs/internal/humanask"
)

type previewSetupLedger struct{ last uint64 }

func (l *previewSetupLedger) Append(serial uint64, _ time.Time, _ *core.Op) error {
	if serial != l.last+1 {
		return fmt.Errorf("fixture serial gap: previous=%d next=%d", l.last, serial)
	}
	l.last = serial
	return nil
}

type previewUnavailableDesktop struct{}

func (previewUnavailableDesktop) Available() bool { return false }
func (previewUnavailableDesktop) Ask(humanask.Message) (humanask.Answer, error) {
	return humanask.Answer{}, errors.New("fixture has no desktop notification authority")
}

func previewSnapshotEngine(t *testing.T, s *core.State) (*engine.Engine, context.Context, func()) {
	t.Helper()
	e := engine.New(s, &previewSetupLedger{last: s.Serial}, nil)
	e.SetHostID("h")
	e.SetHumanNotifier(previewUnavailableDesktop{})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	go e.Run(ctx)
	stop := func() { cancel(); <-e.Done() }
	t.Cleanup(stop)
	return e, ctx, stop
}

// This combines encrypted restore with the actual respond/approve engine door.
// The unavailable desktop fixture cannot ask the real person or post a notice.
func TestOldMergeApprovalExecutesOnlyUntamperedSnapshotThroughEngine(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("CODEX_HOME", t.TempDir())
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())
	t.Setenv("DIBS_NOTIFY", "off")
	for _, tampered := range []bool{false, true} {
		t.Run(fmt.Sprintf("tampered=%t", tampered), func(t *testing.T) {
			led, path := newLedger(t)
			live := oldCollectionApprovalState()
			// The frozen wire fixture dates from 1970. Give this fixture an
			// explicitly unexpired lifecycle policy instead of changing its
			// fingerprinted identities or suppressing the production boot sweep.
			live.Limits.IdleTTL, live.Limits.DormancyMax = time.Duration(1<<63-1), time.Duration(1<<63-1)
			live.Limits.AgentTTL = time.Duration(1<<63 - 1) // boot grace uses this separate lease
			for _, message := range live.Messages {
				message.SentAt, message.Deadline = time.Now(), time.Now().Add(time.Hour)
			}
			live.Agents["lead"] = &core.Agent{
				ID: "lead", Name: "lead", Kind: core.KindPersistent,
				Status: core.StatusActive, CreatedSerial: 3, Token: "fixture-lead-token",
			}
			before, err := json.Marshal([]any{live.Agents["source"], live.Agents["survivor"], live.Spaces["fixture"]})
			if err != nil {
				t.Fatal(err)
			}
			setup, ctx, stop := previewSnapshotEngine(t, live)
			human, _, err := setup.HumanAgent(ctx)
			if err != nil {
				t.Fatal("setup: real human identity", err)
			}
			stop()
			// Put the historical control envelope AFTER the human's creation;
			// otherwise ingress correctly treats it as somebody else's mail.
			// The control envelope itself is excluded from this commitment.
			pending := live.Messages[7]
			delete(live.Messages, 7)
			serial := live.Serial + 1
			pending.Serial, pending.To = serial, human
			live.Messages[serial], live.Serial = pending, serial
			if changes := live.MergeApprovalChanges(pending.Merge, serial); len(changes) != 0 {
				after, encodeErr := json.Marshal([]any{live.Agents["source"], live.Agents["survivor"], live.Spaces["fixture"]})
				t.Logf("fixture boot changed fenced rows: err=%v\nbefore=%s\nafter=%s", encodeErr, before, after)
				t.Fatal("setup changed historical approval inputs", changes)
			}
			snapshot := filepath.Join(filepath.Dir(path), SnapshotName)
			if err := writeSnapshot(snapshot, SnapshotHeader{Serial: live.Serial, Node: live.NodeID}, live, led.box); err != nil {
				t.Fatal(err)
			}
			_, restored, exists, err := readSnapshot(snapshot, led.box)
			if err != nil || !exists || restored.Spaces["fixture"].Members["source"].Evidence != nil {
				t.Fatal("setup: actual erased-array encrypted snapshot", err)
			}
			if tampered {
				restored.Spaces["fixture"].Members["source"].Score = 0.25
			}
			running, ctx, stop := previewSnapshotEngine(t, restored)
			actor, token, err := running.HumanAgent(ctx)
			if err != nil || actor != human {
				t.Fatal("setup: restore same human authority", err)
			}
			_, err = running.Do(ctx, &core.Op{Kind: core.OpRespond, Token: token, MsgSerial: serial, Disposition: "approve"})
			stop()
			if tampered {
				var fault *core.Error
				if !errors.As(err, &fault) || fault.Code != "E_MERGE_STALE" ||
					restored.Agents["source"].MergedInto != "" || restored.Messages[serial].State != core.MsgStatePending {
					t.Fatalf("changed input must be refused without partial merge: %v", err)
				}
			} else if err != nil || restored.Agents["source"].MergedInto != "survivor" ||
				restored.Messages[serial].State != core.MsgStateApproved {
				t.Fatalf("the real human could not approve the unchanged restored legacy effect: %v", err)
			}
		})
	}
}
