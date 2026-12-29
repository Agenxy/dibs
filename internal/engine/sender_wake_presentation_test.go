// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
)

func TestRoutineSenderWakeReportsStayInPullViews(t *testing.T) {
	for _, report := range []string{
		"turn started at", "queued behind a running turn since", "covered by the wake queued at",
	} {
		t.Run(report, func(t *testing.T) {
			for _, withMail := range []bool{false, true} {
				label := "alone"
				if withMail {
					label = "with new mail"
				}
				t.Run(label, func(t *testing.T) {
					f := newDaemonEconomyFixture(t)
					installObservedSenderReport(t, f, report)
					if withMail {
						f.do(t, &core.Op{Kind: core.OpSendMessage, Token: f.sender, To: "worker", MsgType: core.MsgQuestion, Body: "new mail marker"})
						if got := f.receive(t, time.Second); !strings.Contains(got, "new mail marker") || strings.Contains(got, report) || strings.Contains(got, "Pending:") {
							t.Errorf("socket should show just the fresh question: %q", got)
						}
					} else {
						if got, err := f.e.SocketOfferFor(f.ctx, f.token, f.sid, "", false); err != nil || got["digest"] != "" {
							t.Errorf("a routine report alone offered a socket write: %v / %v", got, err)
						}
					}
					stop := f.hook(t, "Stop", false)
					if got := fmtResult(stop); strings.Contains(got, report) || strings.Contains(got, "Pending:") ||
						(!withMail && stop["decision"] == "block") || (withMail && !strings.Contains(got, "new mail marker")) {
						t.Errorf("Stop expected to act only on actual incoming mail: %q", got)
					}
					for _, event := range []string{"UserPromptSubmit", "SessionStart"} {
						if got := fmtResult(f.hook(t, event, false)); strings.Contains(got, report) || strings.Contains(got, "1 update") {
							t.Errorf("%s repeated a routine delivery report: %q", event, got)
						}
					}
					got, err := f.e.Inbox(f.ctx, f.token)
					if err != nil || !strings.Contains(fmtResult(got), report) {
						t.Errorf("explicit inbox lost the report: %v / %v", got, err)
					}
				})
			}
		})
	}
}

func TestSenderDelayAndFailureStayVisibleOnceOnActualActivation(t *testing.T) {
	for _, report := range []string{"not started after", "turn failed"} {
		t.Run(report, func(t *testing.T) {
			t.Run("natural activation", func(t *testing.T) {
				f := newDaemonEconomyFixture(t)
				installObservedSenderReport(t, f, report)
				if got, err := f.e.SocketOfferFor(f.ctx, f.token, f.sid, "", false); err != nil || got["digest"] != "" {
					t.Errorf("report alone offered a socket write: %v / %v", got, err)
				}
				if got := f.hook(t, "Stop", false); got["decision"] == "block" {
					t.Errorf("report alone continued Stop: %v", got)
				}
				if got := fmtResult(f.hook(t, "UserPromptSubmit", false)); !strings.Contains(got, report) {
					t.Fatalf("first natural activation lost the report: %q", got)
				}
				if got := fmtResult(f.hook(t, "SessionStart", false)); strings.Contains(got, report) || strings.Contains(got, "1 update") {
					t.Errorf("reopened session repeated the presented report: %q", got)
				}
			})
			t.Run("with new mail", func(t *testing.T) {
				f := newDaemonEconomyFixture(t)
				installObservedSenderReport(t, f, report)
				f.do(t, &core.Op{Kind: core.OpSendMessage, Token: f.sender, To: "worker", MsgType: core.MsgQuestion, Body: "new mail marker"})
				if got := f.receive(t, time.Second); !strings.Contains(got, "new mail marker") || strings.Count(got, report) != 1 || strings.Contains(got, "Pending:") {
					t.Errorf("new mail socket must include the report once: %q", got)
				}
				// A socket write alone cannot mark the report seen. The hook
				// presents it if the harness holds the peer notice.
				if got := fmtResult(f.hook(t, "Stop", false)); !strings.Contains(got, "new mail marker") || strings.Count(got, report) != 1 || strings.Contains(got, "Pending:") {
					t.Errorf("Stop must surface the held mail and report: %q", got)
				}
				if got := fmtResult(f.hook(t, "UserPromptSubmit", false)); strings.Contains(got, report) {
					t.Errorf("prompt repeated the report presented at Stop: %q", got)
				}
			})
		})
	}
}

func TestStartedTurnReplacesAnUnseenSenderDelay(t *testing.T) {
	f := newDaemonEconomyFixture(t)
	installObservedSenderReport(t, f, "turn started after delay")
	if got := fmtResult(f.hook(t, "SessionStart", false)); strings.Contains(got, "not started after") || strings.Contains(got, "turn started at") || strings.Contains(got, "Pending:") {
		t.Fatalf("old delay or routine recovery appeared at SessionStart: %q", got)
	}
	got, err := f.e.Inbox(f.ctx, f.token)
	if err != nil || !strings.Contains(fmtResult(got), "turn started at") || strings.Contains(fmtResult(got), "not started after") {
		t.Fatalf("explicit inbox should report only the latest start: %v / %v", got, err)
	}
}

// Project the real typed sender report from a recipient turn/queue
// observation. Do not preseed the notice, its eligibility, or its text.
func installObservedSenderReport(t *testing.T, f *daemonEconomyFixture, report string) {
	t.Helper()
	target := f.do(t, &core.Op{Kind: core.OpRegister, Name: "target", SessionID: "target-session"})["agent_id"].(string)
	id := f.do(t, &core.Op{Kind: core.OpSendMessage, Token: f.token, To: target, MsgType: core.MsgQuestion, Body: "outgoing question"})["msg_serial"].(uint64)
	got, err := f.e.query(f.ctx, func() core.Result {
		now := time.Now()
		row := f.e.state.Agents[target]
		watch := senderWakeWatch{fence: nativeContactFence{created: row.CreatedSerial, session: wakeSessionOf(row), thread: threadIDOf(row)}}
		receipt := senderWakeReceipt{offered: f.e.state.Messages[id].SentAt}
		switch report {
		case "turn started at":
			receipt.turnID = "next-turn"
			watch.turn.ID, watch.turn.StartedAt = receipt.turnID, now
		case "queued behind a running turn since":
			watch.turn.State, watch.turn.StartedAt = harnessenv.TurnInProgress, now.Add(-time.Second)
			watch.turn.ObservedAt = now
		case "covered by the wake queued at":
			receipt.retained, receipt.queued = true, now
		case "not started after", "turn started after delay":
			receipt.offered = now.Add(-senderWakeDelay - time.Second)
			f.e.alertSenderWakeDelay(f.e.state.Messages[id], &watch, &receipt, now)
			if report == "turn started after delay" {
				receipt.turnID = "late-turn"
				watch.turn.ID, watch.turn.StartedAt = receipt.turnID, now
			}
		case "turn failed":
			receipt.turnID = "failed-turn"
			watch.turn.Completed[0] = harnessenv.WakeTurnCompletion{
				ID: receipt.turnID, StartedAt: receipt.offered, CompletedAt: now, Outcome: core.CodexTurnError,
			}
		}
		f.e.projectSenderWake(&watch, f.e.state.Messages[id], &receipt, now)
		return core.Result{"text": strings.Join(f.e.pendingNotices("worker"), "\n")}
	})
	if report == "turn started after delay" {
		report = "turn started at"
	}
	if err != nil || !strings.Contains(fmtResult(got), report) {
		t.Fatalf("setup: expected a real sender report for %q: %v / %v", report, got, err)
	}
}
