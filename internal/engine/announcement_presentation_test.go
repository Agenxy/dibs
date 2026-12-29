// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"fmt"
	"strings"
	"testing"

	"github.com/agenxy/dibs/internal/core"
)

func TestAnAnnouncementIsPresentedOnceAndStillNeedsAnAck(t *testing.T) {
	for _, surface := range []string{"Stop", "inbox", "check_in", "read_space"} {
		t.Run(surface, func(t *testing.T) {
			board := newWakeRestartBoard(t)
			e, ctx, stop := board.start(t, nil)
			worker := contactReplayDo(t, e, ctx, &core.Op{
				Kind: core.OpRegister, Name: "worker", SessionID: "sess-worker",
			})["token"].(string)
			sender := registerAgent(t, e, "sender")
			contactReplayDo(t, e, ctx, &core.Op{Kind: core.OpSpaceOpen, Token: sender, Space: "proof", Text: "proof"})
			contactReplayDo(t, e, ctx, &core.Op{Kind: core.OpAckBoard, Token: worker})
			contactReplayDo(t, e, ctx, &core.Op{Kind: core.OpSpaceJoin, Token: worker, Space: "proof"})
			publish := func(body string) uint64 {
				contactReplayDo(t, e, ctx, &core.Op{Kind: core.OpAckBoard, Token: sender})
				return contactReplayDo(t, e, ctx, &core.Op{
					Kind: core.OpSpaceAnnounce, Token: sender, Space: "proof", Body: body,
				})["serial"].(uint64)
			}
			old := publish("an announcement already shown")
			var got core.Result
			var err error
			switch surface {
			case "Stop":
				if !strings.Contains(stopReason(t, e, "worker"), fmt.Sprintf("#%d", old)) {
					t.Fatal("setup: Stop did not show the announcement")
				}
			case "inbox":
				got, err = e.InboxPage(ctx, worker, "", 0)
			case "check_in":
				got, err = e.Do(ctx, &core.Op{Kind: core.OpAckBoard, Token: worker, MailboxPage: true})
			case "read_space":
				got, err = e.SpaceRead(ctx, worker, "proof", 0)
			}
			if surface != "Stop" && (err != nil || !strings.Contains(fmtResult(got), "an announcement already shown")) {
				t.Fatalf("setup: %s did not show the announcement: %v", surface, err)
			}
			stop()
			e, ctx, _ = board.start(t, nil)
			if got := stopReason(t, e, "worker"); got != "" {
				t.Fatalf("unacknowledged announcement repeated after %s and a restart: %q", surface, got)
			}
			mail, err := e.InboxPage(ctx, worker, "", 0)
			if rows, _ := mail["announcements"].([]core.Result); err != nil || len(rows) != 1 || rows[0]["serial"] != old {
				t.Fatalf("seeing the announcement discharged its acknowledgement: %v / %v", mail, err)
			}
			fresh := publish("new announcement after restart")
			reason := stopReason(t, e, "worker")
			items, status, _ := strings.Cut(reason, "\nPending: ")
			wantStatus := fmt.Sprintf("2 unacknowledged announcements (#%d, #%d).", old, fresh)
			if !strings.Contains(items, fmt.Sprintf("#%d ", fresh)) ||
				strings.Contains(items, fmt.Sprintf("#%d ", old)) || status != wantStatus {
				t.Fatalf("only the new announcement should be shown, with both in status: %q", reason)
			}
		})
	}
}
