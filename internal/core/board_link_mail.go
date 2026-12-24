// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// Link delivery has its own durable transition and snapshot vocabulary.
const (
	OpLinkEnqueue         = "link_enqueue"
	OpLinkReceive         = "link_receive"
	OpLinkRefuse          = "link_refuse"
	OpLinkReceipt         = "link_receipt"
	FeatureBoardLinkMail  = "board-link-mail/v1"
	MsgStateLinkQueued    = "link_queued"
	MsgStateLinkRefused   = "link_refused"
	MsgStateLinkDelivered = "link_delivered"
	linkPendingLimit      = 64
	allLinkPendingLimit   = 1024
)

// LinkTransfer carries data only, with an ordered sequence scoped to the
// enclosing generation. IDs in From and To are local to opposite boards.
type LinkTransfer struct {
	Sequence    uint64 `json:"sequence"`
	Origin      uint64 `json:"origin"`
	From        string `json:"from"`
	To          string `json:"to"`
	Type        string `json:"type"`
	Body        string `json:"body"`
	DeadlineSec int    `json:"deadline_s,omitempty"`
	ReplyTo     uint64 `json:"reply_to,omitempty"`
	Outcome     string `json:"outcome,omitempty"`
}

// LinkReceipt names the receiver's durable decision for exactly one sequence.
type LinkReceipt struct {
	Sequence uint64 `json:"sequence"`
	Serial   uint64 `json:"serial"`
	Refusal  string `json:"refusal,omitempty"`
	Digest   string `json:"digest"`
}

// BoardLinkMail is bounded by pending transfers and one received receipt.
type BoardLinkMail struct {
	Sent     uint64
	Pending  []LinkTransfer
	Received LinkReceipt
}

// LinkedMail is the local view of one envelope and its delivery evidence.
type LinkedMail struct {
	Generation    string `json:"generation"`
	Origin        uint64 `json:"origin"`
	Sequence      uint64 `json:"sequence"`
	Outbound      bool   `json:"outbound,omitempty"`
	State         string `json:"state"`
	ReceiptSerial uint64 `json:"receipt_serial,omitempty"`
	Refusal       string `json:"refusal,omitempty"`
}

func (t LinkTransfer) digest() string {
	raw, _ := json.Marshal(t)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func (s *State) linkMail(id string) *BoardLinkMail {
	if s.BoardLinkMail == nil {
		s.BoardLinkMail = make(map[string]*BoardLinkMail)
	}
	row := s.BoardLinkMail[id]
	if row == nil {
		row = &BoardLinkMail{}
		s.BoardLinkMail[id] = row
	}
	return row
}

func (s *State) admitLinkMail(op *Op) error {
	switch op.Kind {
	case OpLinkEnqueue:
		return s.admitLinkEnqueue(op)
	case OpLinkReceive, OpLinkRefuse:
		return s.admitLinkReceive(op)
	case OpLinkReceipt:
		return s.admitLinkReceipt(op)
	case OpRespond:
		return s.admitLinkReply(op)
	default:
		return nil
	}
}

func (s *State) admitLinkEnqueue(op *Op) error {
	actor := s.AgentByToken(op.Token)
	if actor == nil || actor.Gone() {
		return ErrBadToken
	}
	link := s.BoardLinks[op.LinkID]
	if !link.Ready {
		return BoardLinkError()
	}
	if len(op.Body) > min(s.Limits.MaxBodyBytes, 32<<10) || len(op.OpID) > s.Limits.MaxIDBytes {
		return errf("E_TOO_LARGE", "shorten the linked body to 32 KiB or less and use a short op_id",
			"linked mail body or op_id exceeded its limit")
	}
	if err := checkLinkSend(op); err != nil {
		return err
	}
	if op.OpID != "" && s.Dedup[dedupKey(actor.ID, op.OpID)] != nil {
		return nil
	}
	if !actor.IsAdmin() && !op.ProjectMailHuman {
		if hint := s.linkOutsideMailHint(actor); hint != "" {
			return errf("E_PROJECT_MAIL", hint, "your accepted charter routes outside mail via a manager")
		}
	}
	return s.admitLinkQueueSpace(link.ID)
}

func checkLinkSend(op *Op) error {
	if op.LinkTransfer == nil || !validLinkParty(op.LinkTransfer.To) || !linkMailType(op.MsgType) {
		return errf("E_LINK_ARGUMENT", "use send with the exported agent ID at its local board alias and a supported type",
			"invalid linked destination or message type")
	}
	if op.Grant != "" || op.Adopt != "" || len(op.Attachments) != 0 || len(op.Choices) != 0 ||
		len(op.Milestones) != 0 || op.Track || len(op.Supersedes) != 0 || op.RequestPriority != "" {
		return errf("E_LINK_ARGUMENT", "send the text without local authority effects, attachments, or task options",
			"this linked send only carries plain mail")
	}
	return nil
}

func linkMailType(kind string) bool {
	switch kind {
	case MsgNotify, MsgQuestion, MsgRequest, MsgHandoff:
		return true
	}
	return false
}

func validLinkParty(id string) bool {
	return id != "" && len(id) <= 128 && !strings.ContainsAny(id, "@ \r\n\t")
}

func (s *State) linkOutsideMailHint(a *Agent) string {
	for _, id := range sortedKeys(s.Projects) {
		p := s.Projects[id]
		if p.member(a) && !p.manager(a) && p.Charters[p.Members[a.ID].AcceptedVersion] == projectViaManager {
			return p.mailHint(s)
		}
	}
	return ""
}

func (s *State) admitLinkQueueSpace(id string) error {
	if row := s.BoardLinkMail[id]; row != nil && len(row.Pending) >= linkPendingLimit {
		return linkQueueFull()
	}
	total := 0
	for _, row := range s.BoardLinkMail {
		total += len(row.Pending)
	}
	if total >= allLinkPendingLimit {
		return linkQueueFull()
	}
	return nil
}

func linkQueueFull() error {
	return errf("E_LINK_QUEUE_FULL", "ask the board admin to restore the peer and run dibs link retry, then retry send",
		"the linked mail queue is full")
}

func (s *State) admitLinkReceive(op *Op) error {
	if err := s.AuthorizeBoardLink(op.LinkID, op.LinkPeerPin); err != nil {
		return err
	}
	t := op.LinkTransfer
	if err := checkLinkTransfer(t, min(s.Limits.MaxBodyBytes, 32<<10)); err != nil {
		return err
	}
	row := s.BoardLinkMail[op.LinkID]
	if row != nil && t.Sequence == row.Received.Sequence && row.Received.Digest == t.digest() {
		return nil
	}
	want := uint64(1)
	if row != nil {
		want = row.Received.Sequence + 1
	}
	if t.Sequence != want {
		return errf("E_LINK_ORDER", "retry this link from the sender's current queue head",
			"linked message sequence is stale or out of order")
	}
	if op.Kind == OpLinkRefuse {
		return nil // the authenticated writer already classified the refusal
	}
	if t.ReplyTo != 0 {
		return s.admitLinkOutcome(op)
	}
	return s.admitInboundLinkedMail(op)
}

func checkLinkTransfer(t *LinkTransfer, bodyLimit int) error {
	if t == nil || t.Sequence == 0 || t.Origin == 0 || !validLinkParty(t.From) || !validLinkParty(t.To) ||
		!linkMailType(t.Type) || len(t.Body) > bodyLimit || t.DeadlineSec < 0 {
		return errf("E_LINK_ARGUMENT", "send one bounded text envelope with its issued sequence",
			"invalid linked envelope")
	}
	return nil
}

func (s *State) admitInboundLinkedMail(op *Op) error {
	t := op.LinkTransfer
	if op.LinkHiddenRecipient || !s.ExportLinkAgent(t.To) {
		return errf("E_LINK_DESTINATION", "choose an address from the other board's exported directory",
			"this address does not receive linked mail")
	}
	to := s.Agents[t.To]
	if !to.IsAdmin() {
		if hint := s.linkOutsideMailHint(to); hint != "" {
			return errf("E_PROJECT_MAIL", hint, "this member accepts outside mail through a manager")
		}
	}
	send := linkInboundSend(t)
	if _, full := s.capacityDisplacement(&send); full {
		return ErrMailboxFull
	}
	return nil
}

func linkInboundSend(t *LinkTransfer) Op {
	return Op{
		To: t.To, MsgType: t.Type, Body: t.Body, DeadlineSec: t.DeadlineSec,
		MailboxCapacity: true, MailboxUnreadOnly: true, DeliveryStart: t.Type == MsgQuestion || t.Type == MsgRequest,
	}
}

func (s *State) admitLinkReceipt(op *Op) error {
	row, receipt := s.BoardLinkMail[op.LinkID], op.LinkedReceipt
	if row == nil || len(row.Pending) == 0 || receipt == nil || receipt.Serial == 0 {
		return BoardLinkError()
	}
	t := row.Pending[0]
	if receipt.Sequence != t.Sequence || receipt.Digest != t.digest() {
		return errf("E_LINK_RECEIPT", "retain the queue and retry the current link",
			"receipt did not identify the queued envelope")
	}
	return nil
}

func (s *State) applyLinkEnqueue(a *Agent, op *Op, now time.Time) (Result, []Event, error) {
	digest := sendDigest(op)
	if op.OpID != "" {
		if rec := s.Dedup[dedupKey(a.ID, op.OpID)]; rec != nil {
			if rec.Digest != digest {
				return nil, nil, errf("E_OP_ID_CONFLICT", "retry the original payload or use a new op_id",
					"op_id already names a different send")
			}
			return Result{
				"ok": true, "msg_serial": rec.Serial, "deduplicated": true,
				"link_state": s.Messages[rec.Serial].linkedState(),
			}, nil, nil
		}
	}
	t := *op.LinkTransfer
	t.Origin, t.From = s.Serial+1, a.ID
	t.Type, t.Body, t.DeadlineSec = op.MsgType, op.Body, max(op.DeadlineSec, 0)
	t.Sequence = s.enqueueLinkTransfer(op.LinkID, t)
	m := &Message{
		Serial: t.Origin, From: a.ID, To: op.To, Type: t.Type, Body: t.Body, SentAt: now,
		State: MsgStateLinkQueued, LinkMail: &LinkedMail{
			Generation: op.LinkID, Origin: t.Origin,
			Sequence: t.Sequence, Outbound: true, State: "queued",
		},
	}
	s.Messages[m.Serial] = m
	s.mailChanged()
	if op.OpID != "" {
		s.Dedup[dedupKey(a.ID, op.OpID)] = &DedupRec{
			Agent: a.ID, ID: op.OpID, Digest: digest, Serial: m.Serial, Activation: a.Activation, At: now,
		}
	}
	return Result{
			"ok": true, "msg_serial": m.Serial, "link_state": "queued",
			"hint": "read_mail shows the remote receipt. If the peer stays offline, ask the board admin to run dibs link retry.",
		},
		[]Event{{Type: "link.queued", Agent: a.ID, Data: map[string]any{"msg_serial": m.Serial, "link_id": op.LinkID}}}, nil
}

func (m *Message) linkedState() string {
	if m == nil || m.LinkMail == nil {
		return "unavailable"
	}
	return m.LinkMail.State
}

func (s *State) enqueueLinkTransfer(id string, t LinkTransfer) uint64 {
	row := s.linkMail(id)
	row.Sent++
	t.Sequence = row.Sent
	row.Pending = append(row.Pending, t)
	return t.Sequence
}

func (s *State) applyLinkReceive(op *Op, now time.Time) (Result, []Event, error) {
	t := op.LinkTransfer
	row := s.linkMail(op.LinkID)
	if t.Sequence == row.Received.Sequence {
		return Result{"receipt": row.Received}, nil, nil
	}
	receipt := LinkReceipt{Sequence: t.Sequence, Serial: s.Serial + 1, Digest: t.digest()}
	var events []Event
	switch {
	case op.Kind == OpLinkRefuse:
		receipt.Refusal = op.LinkedReceipt.Refusal
		events = []Event{{Type: "link.refused", Data: map[string]any{"link_id": op.LinkID, "sequence": t.Sequence}}}
	case t.ReplyTo != 0:
		events = s.applyLinkOutcome(op, now)
	default:
		link := s.BoardLinks[op.LinkID]
		actor := &Agent{ID: t.From + "@" + link.Alias}
		send := linkInboundSend(t)
		send.Retention = op.Retention
		send.Fold = op.Fold
		result, evs, err := s.applySend(actor, &send, now)
		if err != nil {
			return nil, nil, err
		}
		receipt.Serial = result["msg_serial"].(uint64)
		s.Messages[receipt.Serial].LinkMail = &LinkedMail{
			Generation: op.LinkID, Origin: t.Origin,
			Sequence: t.Sequence, State: "received",
		}
		events = evs
	}
	row.Received = receipt
	s.finish(&events, now)
	return Result{"receipt": receipt}, events, nil
}

func (s *State) applyLinkReceipt(op *Op, now time.Time) (Result, []Event, error) {
	row := s.BoardLinkMail[op.LinkID]
	t := row.Pending[0]
	row.Pending[0] = LinkTransfer{}
	row.Pending = row.Pending[1:]
	receipt := op.LinkedReceipt
	state := "delivered"
	if receipt.Refusal != "" {
		state = "refused"
	}
	data := map[string]any{"link_id": op.LinkID, "receipt_serial": receipt.Serial}
	event := Event{Type: "link." + state, Agent: t.From, To: t.From, Data: data}
	if m := s.Messages[t.Origin]; t.ReplyTo == 0 && m != nil && m.LinkMail != nil {
		m.LinkMail.State, m.LinkMail.ReceiptSerial, m.LinkMail.Refusal = state, receipt.Serial, receipt.Refusal
		if m.State == MsgStateLinkQueued {
			m.State = MsgStateDelivered
			switch {
			case receipt.Refusal != "":
				m.State, m.TerminalAt = MsgStateLinkRefused, now
			case m.Expecting():
				m.Deadline = now.Add(op.linkedDeadline(s))
			default:
				m.State, m.TerminalAt = MsgStateLinkDelivered, now
			}
		}
		data["msg_serial"] = m.Serial
	}
	events := []Event{event}
	s.finish(&events, now)
	return Result{"ok": true, "link_state": state}, events, nil
}

func (s *State) revokeLinkMail(id string, now time.Time) {
	if row := s.BoardLinkMail[id]; row != nil {
		for _, t := range row.Pending {
			if m := s.Messages[t.Origin]; t.ReplyTo == 0 && m != nil && m.LinkMail != nil {
				m.State, m.TerminalAt = MsgStateLinkRefused, now
				m.LinkMail.State, m.LinkMail.Refusal = "refused", "E_LINK_REVOKED"
			}
		}
		delete(s.BoardLinkMail, id)
	}
}

// LinkAddress resolves a qualified destination without exposing a local row.
func (s *State) LinkAddress(address string) (BoardLink, string, error) {
	party, alias, _ := strings.Cut(address, "@")
	link, ok := s.BoardLinkByAlias(alias)
	if !ok || !link.Ready || !validLinkParty(party) {
		return BoardLink{}, "", errf("E_LINK_DESTINATION", "use a linked board alias and an exported agent ID",
			"no active link for qualified address %q", address)
	}
	return link, party, nil
}

// LinkDeliveryHint describes the next corrective action on an outgoing receipt.
func LinkDeliveryHint(refusal string) string {
	switch refusal {
	case "E_PROJECT_MAIL":
		return "send through the recipient's project manager listed in the exported directory"
	case "E_LINK_DESTINATION":
		return "use an address from the other board's exported directory"
	case "E_LINK_REVOKED":
		return "ask the board admin to enroll a new link before sending again"
	default:
		return fmt.Sprintf("ask the peer operator to check the refused mail (%s)", refusal)
	}
}

// HasBoardLinkMailData fences a snapshot even after its active queue was revoked.
func (s *State) HasBoardLinkMailData() bool {
	if len(s.BoardLinkMail) != 0 {
		return true
	}
	for _, m := range s.Messages {
		if m.LinkMail != nil {
			return true
		}
	}
	return false
}
