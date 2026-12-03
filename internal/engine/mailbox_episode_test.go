// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/agenxy/dibs/internal/core"
)

func TestMailboxFullEpisodeRoutesOnlyToAgentsAndResolvesOnRead(t *testing.T) {
	e, ctx, _ := capacityFixture(t, 2)
	coordinator := registerAgent(t, e, "coordinator")
	if _, err := e.GrantRole(ctx, "coordinator", core.RoleCoordinator); err != nil {
		t.Fatal(err)
	}
	send := func(sender, body string) (uint64, error) {
		t.Helper()
		r, err := e.Do(ctx, &core.Op{
			Kind: core.OpSendMessage, Token: sender, To: "reader", MsgType: core.MsgQuestion, Body: body,
		})
		serial, _ := r["msg_serial"].(uint64)
		return serial, err
	}
	first, err := send("sender-token", "first")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := send("sender-token", "second"); err != nil {
		t.Fatal(err)
	}
	refuse := func(sender string) {
		t.Helper()
		_, err := send(sender, "PRIVATE refused text")
		if !errors.Is(err, core.ErrMailboxFull) || strings.Contains(err.Error(), "PRIVATE refused text") {
			t.Fatalf("sender did not receive a metadata-only capacity refusal: %v", err)
		}
		if strings.Contains(core.ErrMailboxFull.Hint, "send(to:human") {
			t.Error("capacity refusal still directs the sender to the person")
		}
	}
	refuse("sender-token")
	refuse("other-token")
	refuse("sender-token")
	if notices, err := e.PendingForHuman(ctx); err != nil || len(notices) != 0 {
		t.Fatalf("full mailbox routed to the person: %v / %v", notices, err)
	}
	for _, token := range []string{"reader-token", coordinator} {
		_, err := e.query(ctx, func() core.Result {
			actor := e.state.AgentByToken(token)
			got := fmt.Sprint(e.pendingNotices(actor.ID))
			if strings.Count(got, "mailbox is full") != 1 || strings.Contains(got, "PRIVATE") {
				t.Errorf("%s did not receive exactly one metadata-only contact: %s", actor.ID, got)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if got := readContactUpdates(t, e, ctx, coordinator, "check_in"); !strings.Contains(got, "mailbox is full") {
		t.Fatalf("authenticated coordinator did not see the capacity contact: %s", got)
	}
	if _, err := e.query(ctx, func() core.Result {
		// Snapshot bootstrap has the open contact and checkpoint but no event ring.
		restarted := New(e.state, &memLedger{}, deadProber{})
		for _, target := range []struct {
			token string
			want  int
		}{{"reader-token", 1}, {coordinator, 0}} {
			l := e.state.AgentByToken(target.token)
			got := fmt.Sprint(restarted.pendingNotices(l.ID))
			if strings.Count(got, "mailbox is full") != target.want {
				t.Errorf("snapshot restart for %s: want %d capacity contacts, got %s", l.ID, target.want, got)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.GetMessage(ctx, "reader-token", first); err != nil {
		t.Fatal(err)
	}
	if _, err := send("sender-token", "new unread"); err != nil {
		t.Fatalf("reading did not free a slot: %v", err)
	}
	refuse("other-token")
	r, err := e.query(ctx, func() core.Result {
		open, total := 0, 0
		for _, c := range e.state.Contacts {
			if c.MailboxFull && c.Recipient == "reader" {
				total++
				if c.ResolvedAt.IsZero() {
					open++
				}
			}
		}
		return core.Result{"total": total, "open": open}
	})
	if err != nil || r["total"] != 2 || r["open"] != 1 {
		t.Fatalf("episodes were not separated by capacity recovery: %v / %v", r, err)
	}
}
