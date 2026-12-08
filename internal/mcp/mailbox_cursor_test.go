// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package mcp

import (
	"encoding/base64"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/engine"
)

func TestUnseenRequestLeadsFYIBacklogAcrossMailboxPages(t *testing.T) {
	for _, tc := range []struct {
		name, version, entry string
		legacyCursor         bool
	}{
		{"check_in", "2026-07-28", "check_in", false},
		{"inbox", "2025-11-25", "inbox", false},
		{"cursor from before upgrade", "2026-07-28", "inbox", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, eng, _ := newServerWithEngine(t)
			eng.SetWakePolicy(engine.WakeNone)
			register := func(name string) string {
				t.Helper()
				res := waitingCall(t, srv, tc.version, "register", map[string]any{"name": name})
				token, _ := res["token"].(string)
				if token == "" {
					t.Fatalf("setup: %s registration failed: %v", name, res)
				}
				return token
			}
			sender, reader := register("sender"), register("reader")
			send := func(kind string) uint64 {
				t.Helper()
				res := waitingCall(t, srv, tc.version, "send", map[string]any{
					"token": sender, "to": "reader", "type": kind, "body": "fixture mail",
				})
				id, _ := res["msg_serial"].(float64)
				if id <= 0 {
					t.Fatalf("setup: %s send failed: %v", kind, res)
				}
				return uint64(id)
			}
			var fyis []uint64
			for i := range 100 {
				if i%10 == 0 {
					if err := eng.SetRateTokens(t.Context(), "sender", 60); err != nil {
						t.Fatal(err)
					}
				}
				fyis = append(fyis, send("notify"))
			}
			request := send("request")
			limit := 8
			if tc.legacyCursor {
				limit = 1 // Keep all FYIs available for the old traversal.
			}
			page := waitingCall(t, srv, tc.version, tc.entry, map[string]any{"token": reader, "limit": limit})
			items := asMaps(page["inbox"])
			if len(items) == 0 || items[0]["serial"] != float64(request) {
				t.Errorf("unseen request %d did not lead page one with limit %d", request, limit)
			}

			walk := func(t *testing.T, page map[string]any) []uint64 {
				t.Helper()
				var ids []uint64
				for range len(fyis) + 2 {
					for _, item := range asMaps(page["inbox"]) {
						ids = append(ids, uint64(item["serial"].(float64)))
					}
					cursor, _ := page["next_cursor"].(string)
					if cursor == "" {
						return ids
					}
					page = waitingCall(t, srv, tc.version, "inbox", map[string]any{
						"token": reader, "limit": 8, "cursor": cursor,
					})
				}
				t.Fatal("cursor walk did not terminate")
				return nil
			}
			want := append([]uint64{request}, fyis...)
			if tc.legacyCursor {
				// Keep the original receiver and cutoff. At this position the
				// old order had shown one FYI and the newer ask remained unseen.
				suffix, ok := strings.CutPrefix(page["next_cursor"].(string), "asks-first.")
				if !ok {
					t.Fatal("new cursor does not identify its ranking order")
				}
				raw, err := base64.RawURLEncoding.DecodeString(suffix)
				if err != nil {
					t.Fatal(err)
				}
				var cursorFields map[string]any
				if err := json.Unmarshal(raw, &cursorFields); err != nil {
					t.Fatal(err)
				}
				cursorFields["rank"], cursorFields["serial"] = 0, fyis[0]
				raw, err = json.Marshal(cursorFields)
				if err != nil {
					t.Fatal(err)
				}
				cursor := base64.RawURLEncoding.EncodeToString(raw)
				page = waitingCall(t, srv, tc.version, "inbox", map[string]any{
					"token": reader, "limit": 8, "cursor": cursor,
				})
				want = append(slices.Clone(fyis[1:]), request)
			}
			if got := walk(t, page); !slices.Equal(got, want) {
				t.Errorf("cursor walk = %v, want each item once in order %v", got, want)
			}
		})
	}
}

func TestCheckInMakesRoomForUnseenFYIsBeforeOwedWork(t *testing.T) {
	const version = "2026-07-28"
	srv, _, eng := boundedMailServer(t)
	send := func(kind, body string) uint64 {
		t.Helper()
		out := waitingCall(t, srv, version, "send", map[string]any{
			"token": "sender-token", "to": "reader", "type": kind, "body": body,
		})
		id, _ := out["msg_serial"].(float64)
		if id == 0 {
			t.Fatalf("setup send failed: %v", out)
		}
		return uint64(id)
	}
	for range 18 {
		id := send("request", "old request")
		out := waitingCall(t, srv, version, "respond", map[string]any{
			"token": "reader-token", "msg_serial": id, "disposition": "approve",
		})
		if out["state"] != "approved" {
			t.Fatalf("setup approval failed: %v", out)
		}
	}
	body := strings.Repeat("status note ", 90) + "FULL-NOTE-TAIL"
	var ids []uint64
	for range 7 {
		ids = append(ids, send("notify", body))
	}
	page := waitingCall(t, srv, version, "check_in", map[string]any{"token": "reader-token", "limit": 8})
	rows := asMaps(page["inbox"])
	var got []uint64
	for _, row := range rows {
		if row["type"] == "notify" {
			got = append(got, uint64(row["serial"].(float64)))
		}
	}
	if !slices.Equal(got, ids) {
		t.Fatalf("first checkpoint showed FYIs %v, want %v ahead of owed work", got, ids)
	}
	if cursor, _ := page["next_cursor"].(string); cursor == "" {
		t.Fatal("the older work has no continuation")
	}
	previewed := 0
	for i, id := range ids {
		m := mailboxReceipt(t, eng, id)
		if rows[i]["type"] != "notify" || m.DeliveredAt == 0 || m.Body != body {
			t.Fatalf("mail %d lost its place, delivery receipt or retained body", id)
		}
		if rows[i]["body_truncated"] == true {
			previewed++
			if m.Consumed {
				t.Fatalf("preview of %d consumed its full body", id)
			}
		}
	}
	if previewed == 0 {
		t.Fatal("fixture never exercised a preview under pressure")
	}
}

func TestMailboxCursorAndLimitsRefuseBeforeDelivery(t *testing.T) {
	for _, version := range []string{"2026-07-28", "2025-11-25"} {
		t.Run(version, func(t *testing.T) {
			srv, _, eng := boundedMailServer(t)
			first := waitingCall(t, srv, version, "inbox", map[string]any{"token": "reader-token"})
			cursor, _ := first["next_cursor"].(string)
			if cursor == "" {
				t.Fatal("retained backlog has no cursor")
			}
			fresh := waitingCall(t, srv, version, "send", map[string]any{"token": "sender-token", "to": "reader", "type": "notify", "body": "untouched"})
			id := uint64(fresh["msg_serial"].(float64))
			for _, method := range []string{"inbox", "check_in"} {
				for _, args := range []map[string]any{
					{"token": "reader-token", "cursor": "not-a-cursor"},
					{"token": "sender-token", "cursor": cursor},
					{"token": "reader-token", "limit": 0},
					{"token": "reader-token", "limit": -1},
					{"token": "reader-token", "limit": 9},
				} {
					out := rpc(t, srv, version, "tools/call", map[string]any{"name": method, "arguments": args})
					r, ok := out["result"].(map[string]any)
					if !ok || r["isError"] != true {
						t.Fatalf("invalid mailbox selector succeeded: %v", out)
					}
					if m := mailboxReceipt(t, eng, id); m.State != core.MsgStatePending || m.DeliveredAt != 0 {
						t.Fatal("refusal delivered an omitted envelope")
					}
				}
			}
		})
	}
}
