// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

func (e *Engine) resolveIngressAddresses(op *core.Op) (map[string]string, error) {
	if op.Kind != core.OpSendMessage || !strings.Contains(op.To, "@") {
		return e.resolveAgentRefs(op)
	}
	link, party, err := e.state.LinkAddress(op.To)
	if err != nil {
		return nil, err
	}
	actor := e.state.AgentByToken(op.Token)
	op.ProjectMailHuman = actor != nil && e.isTheHuman(actor.ID)
	op.Kind, op.LinkID = core.OpLinkEnqueue, link.ID
	op.LinkTransfer = &core.LinkTransfer{To: party}
	return nil, nil
}

// LinkWork describes ready peer endpoints and the current durable queue head.
type LinkWork struct {
	Link core.BoardLink
	Head *core.LinkTransfer
}

// PendingLinks snapshots at most one transfer per ready peer.
func (e *Engine) PendingLinks(ctx context.Context) ([]LinkWork, error) {
	r, err := e.query(ctx, func() core.Result {
		rows := []LinkWork{}
		for _, id := range slices.Sorted(maps.Keys(e.state.BoardLinks)) {
			link := e.state.BoardLinks[id]
			if link.Ready {
				rows = append(rows, LinkWork{Link: link, Head: e.linkHead(id)})
			}
		}
		return core.Result{"links": rows}
	})
	if err != nil {
		return nil, err
	}
	rows, _ := r["links"].([]LinkWork)
	return rows, nil
}

func (e *Engine) linkHead(id string) *core.LinkTransfer {
	if q := e.state.BoardLinkMail[id]; q != nil && len(q.Pending) != 0 {
		head := q.Pending[0]
		return &head
	}
	return nil
}

// noteLinkContact runs on the writer after authentication. Only this peer's
// pending queue is eligible, and repeated contact coalesces by generation.
func (e *Engine) noteLinkContact(id string) {
	if e.linkHead(id) == nil {
		return
	}
	if e.linkContacts == nil {
		e.linkContacts = make(map[string]struct{})
	}
	e.linkContacts[id] = struct{}{}
	select {
	case e.linkContact <- struct{}{}:
	default:
	}
}

// LinkContactEvents signals that an authenticated peer has contacted us.
func (e *Engine) LinkContactEvents() <-chan struct{} { return e.linkContact }

// TakeLinkContacts snapshots pending work for the peers that just contacted us.
func (e *Engine) TakeLinkContacts(ctx context.Context) ([]LinkWork, error) {
	r, err := e.query(ctx, func() core.Result {
		rows := []LinkWork{}
		for _, id := range slices.Sorted(maps.Keys(e.linkContacts)) {
			link := e.state.BoardLinks[id]
			if head := e.linkHead(id); link.Ready && head != nil {
				rows = append(rows, LinkWork{Link: link, Head: head})
			}
		}
		e.linkContacts = nil
		return core.Result{"links": rows}
	})
	if err != nil {
		return nil, err
	}
	rows, _ := r["links"].([]LinkWork)
	return rows, nil
}

// SignalLinkWork coalesces new work and recovery events without polling.
func (e *Engine) SignalLinkWork() {
	select {
	case e.linkWork <- struct{}{}:
	default:
	}
}

// LinkWorkEvents wakes an adapter after an enqueue, readiness or admin retry.
func (e *Engine) LinkWorkEvents() <-chan struct{} { return e.linkWork }

// LinkReady authorizes a peer's explicit readiness event on the writer.
func (e *Engine) LinkReady(ctx context.Context, id, peerPin string) (core.Result, error) {
	return e.query(ctx, func() core.Result {
		if err := e.state.AuthorizeBoardLink(id, peerPin); err != nil {
			return core.Result{"error": err}
		}
		e.SignalLinkWork()
		return core.Result{"ok": true}
	})
}

// ReceiveLinkMail binds a transport-authenticated envelope to the receiver
// writer. The status response is produced only after the append completed.
func (e *Engine) ReceiveLinkMail(
	ctx context.Context, id, pin string, transfer core.LinkTransfer, contactRetry bool,
) (core.Result, error) {
	return e.query(ctx, func() core.Result {
		if !contactRetry && e.state.AuthorizeBoardLink(id, pin) == nil {
			e.noteLinkContact(id)
		}
		op := &core.Op{
			Kind: core.OpLinkReceive, LinkID: id, LinkPeerPin: pin, LinkTransfer: &transfer,
			To: transfer.To, MsgSerial: transfer.ReplyTo,
		}
		if err := e.state.Admit(op); err != nil {
			var domain *core.Error
			if !errors.As(err, &domain) || domain.Code != "E_LINK_DESTINATION" && domain.Code != "E_PROJECT_MAIL" {
				return core.Result{"error": err}
			}
			op.Kind, op.LinkedReceipt = core.OpLinkRefuse, &core.LinkReceipt{Refusal: domain.Code}
			if err := e.state.Admit(op); err != nil {
				return core.Result{"error": err}
			}
		}
		before := e.state.Serial
		res := e.commitLinkMail(op)
		// A contact retry can cause more work only when it commits a new
		// envelope. Duplicate or refused transport attempts must not echo.
		if contactRetry && e.state.Serial != before && res["error"] == nil {
			e.noteLinkContact(id)
		}
		return res
	})
}

// RecordLinkReceipt advances only the exact head whose peer committed it.
func (e *Engine) RecordLinkReceipt(ctx context.Context, id string, receipt core.LinkReceipt) error {
	_, err := e.query(ctx, func() core.Result {
		op := &core.Op{Kind: core.OpLinkReceipt, LinkID: id, LinkedReceipt: &receipt}
		if q := e.state.BoardLinkMail[id]; q != nil && len(q.Pending) != 0 {
			op.MsgSerial = q.Pending[0].Origin
		}
		if err := e.state.Admit(op); err != nil {
			return core.Result{"error": err}
		}
		return e.commitLinkMail(op)
	})
	return err
}

func (e *Engine) commitLinkMail(op *core.Op) core.Result {
	res, err := e.applyAndLedger(op, time.Now())
	if err != nil {
		return core.Result{"error": err}
	}
	return res
}

// ObserveLinkDirectory keeps remote addresses in a separate derived view.
func (e *Engine) ObserveLinkDirectory(ctx context.Context, id, pin string, rows []core.Result) {
	_, _ = e.query(ctx, func() core.Result {
		if e.state.AuthorizeBoardLink(id, pin) != nil {
			return nil
		}
		if e.linkDirectories == nil {
			e.linkDirectories = make(map[string][]core.Result)
		}
		e.linkDirectories[id] = rows
		return core.Result{"ok": true}
	})
}

func (e *Engine) linkedDirectory() []core.Result {
	boards := []core.Result{}
	for _, id := range slices.Sorted(maps.Keys(e.state.BoardLinks)) {
		link := e.state.BoardLinks[id]
		if !link.Ready {
			continue
		}
		agents, known := e.linkDirectories[id]
		boards = append(boards, core.Result{"board": link.Alias, "directory_known": known, "agents": agents})
	}
	return boards
}

func (e *Engine) observeLinkEvents(events []core.Event) {
	for _, ev := range events {
		switch ev.Type {
		case "link.queued", core.OpLinkConfirm, core.OpLinkRedeem:
			e.SignalLinkWork()
			return
		}
	}
}
