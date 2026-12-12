// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func linkedFixture(t *testing.T) (*State, string, string) {
	t.Helper()
	s, project := charterState(t)
	id, pin := strings.Repeat("7", 32), strings.Repeat("8", 64)
	link := &BoardLink{ID: id, Alias: "beta", Remote: "127.0.0.1:4780", PeerPin: pin}
	enterProject(t, s, &Op{Kind: OpLinkPrepare, BoardLink: link})
	enterProject(t, s, &Op{Kind: OpLinkConfirm, BoardLink: link})
	if !s.HasBoardLinkMailData() && project != "" {
		return s, id, project
	}
	t.Fatal("setup: link enrollment affected the mail queue")
	return nil, "", ""
}

func TestLinkedQueueBindsEachReceiptAndReleasesSpace(t *testing.T) {
	s, id, _ := linkedFixture(t)
	send := &Op{
		Kind: OpLinkEnqueue, Token: "member", LinkID: id, To: "manager@beta",
		LinkTransfer: &LinkTransfer{To: "manager"}, MsgType: MsgNotify, Body: "hello", OpID: "once",
	}
	first := enterProject(t, s, send)["msg_serial"]
	serial := s.Serial
	if retry := enterProject(t, s, send); retry["msg_serial"] != first || s.Serial != serial {
		t.Fatalf("replay of identified send changed the outbox: %v", retry)
	}
	send.Body = "different"
	if _, _, err := s.Apply(send, t0); err == nil {
		t.Fatal("changed payload reused a recorded op_id")
	}
	send.OpID = ""
	for i := 1; i < linkPendingLimit; i++ {
		enterProject(t, s, send)
	}
	charterError(t, s, send, "E_LINK_QUEUE_FULL")
	head := s.BoardLinkMail[id].Pending[0]
	receipt := &Op{
		Kind: OpLinkReceipt, LinkID: id,
		LinkedReceipt: &LinkReceipt{Sequence: head.Sequence, Serial: 99, Digest: "wrong"},
	}
	charterError(t, s, receipt, "E_LINK_RECEIPT")
	receipt.LinkedReceipt.Digest = head.digest()
	enterProject(t, s, receipt)
	got := s.Messages[first.(uint64)]
	if len(s.BoardLinkMail[id].Pending) != linkPendingLimit-1 || got.LinkMail.ReceiptSerial != 99 ||
		got.LinkMail.State != "delivered" || !got.Terminal() {
		t.Fatalf("exact receipt did not release the queue head: %+v", got)
	}
	enterProject(t, s, send)
	enterProject(t, s, &Op{Kind: OpLinkRevoke, BoardLink: &BoardLink{ID: id}})
	if len(s.BoardLinkMail) != 0 || !s.HasBoardLinkMailData() {
		t.Fatal("revocation lost receipt history or left the queue in memory")
	}
	if last := s.Messages[s.Serial-1]; last.LinkMail.Refusal != "E_LINK_REVOKED" || !last.Terminal() {
		t.Fatalf("revoked message has no terminal receipt: %+v", last)
	}
}

func TestLinkedReceiveChecksOrderAuthorityAndMailboxBudget(t *testing.T) {
	s, id, _ := linkedFixture(t)
	link := s.BoardLinks[id]
	s.Limits.MaxMailboxDepth = 1
	incoming := &Op{Kind: OpLinkReceive, LinkID: id, LinkPeerPin: link.PeerPin, LinkTransfer: &LinkTransfer{
		Sequence: 1, Origin: 6, From: "peer", To: "member", Type: MsgQuestion, Body: "outside",
	}}
	wrongKey := *incoming
	wrongKey.LinkPeerPin = strings.Repeat("4", 64)
	charterError(t, s, &wrongKey, "E_LINK_CREDENTIAL")
	charterError(t, s, incoming, "E_LINK_DESTINATION")
	incoming.LinkTransfer.To = "manager"
	incoming.LinkTransfer.Sequence = 2
	charterError(t, s, incoming, "E_LINK_ORDER")
	incoming.LinkTransfer.Sequence = 1
	blocker := enterProject(t, s, &Op{
		Kind: OpSendMessage, Token: "member", To: "manager",
		MsgType: MsgQuestion, Body: "one open ask",
	})["msg_serial"].(uint64)
	if err := s.Admit(incoming); !errors.Is(err, ErrMailboxFull) {
		t.Fatalf("mailbox budget not enforced: %v", err)
	}
	enterProject(t, s, &Op{Kind: OpRespond, Token: "manager", MsgSerial: blocker, Disposition: "answer"})
	first := enterProject(t, s, incoming)["receipt"].(LinkReceipt)
	if m := s.Messages[first.Serial]; m.From != "peer@beta" || m.LinkMail.Origin != 6 || s.Agents[m.From] != nil {
		t.Fatalf("foreign sender gained a local row or lost its origin: %+v", m)
	}
	serial := s.Serial
	if again := enterProject(t, s, incoming)["receipt"]; again != first || s.Serial != serial {
		t.Fatalf("duplicate repeated a real receive: %v", again)
	}
	incoming.LinkTransfer.Body = "changed"
	charterError(t, s, incoming, "E_LINK_ORDER")
}

func TestLinkedAnswerCanArriveBeforeTheSenderPersistsDelivery(t *testing.T) {
	s, id, _ := linkedFixture(t)
	q := enterProject(t, s, &Op{
		Kind: OpLinkEnqueue, Token: "member", LinkID: id, To: "peer@beta",
		LinkTransfer: &LinkTransfer{To: "peer"}, MsgType: MsgQuestion, Body: "which receipt first?",
	})["msg_serial"].(uint64)
	link := s.BoardLinks[id]
	answer := &Op{Kind: OpLinkReceive, LinkID: id, LinkPeerPin: link.PeerPin, LinkTransfer: &LinkTransfer{
		Sequence: 1, Origin: 11, From: "peer", To: "member", Type: MsgQuestion, Body: "the answer",
		ReplyTo: q, Outcome: MsgStateAnswered,
	}}
	enterProject(t, s, answer)
	head := s.BoardLinkMail[id].Pending[0]
	enterProject(t, s, &Op{Kind: OpLinkReceipt, LinkID: id, LinkedReceipt: &LinkReceipt{
		Sequence: head.Sequence, Serial: 8, Digest: head.digest(),
	}})
	m := s.Messages[q]
	if m.State != MsgStateAnswered || m.LinkMail.ReceiptSerial != 8 || m.Response != "the answer" {
		t.Fatalf("delivery receipt overwrote a received answer: %+v", m)
	}
	answer.LinkTransfer.Sequence++
	charterError(t, s, answer, "E_LINK_DESTINATION")
}

func TestProjectPublicDirectoryUsesCurrentMembershipAndConsent(t *testing.T) {
	s, _, id := linkedFixture(t)
	join := &Op{Kind: OpProjectJoin, Token: "member", ProjectID: id, ProjectVersion: 1}
	enterProject(t, s, join)
	if s.ExportLinkAgent("member") || !s.ExportLinkAgent("manager") || !s.ExportLinkAgent("admin") {
		t.Fatal("default export is not confined to managers and admins")
	}
	public := []string{"outsider"}
	publish := &Op{Kind: OpProjectPublish, Token: "manager", ProjectID: id, ProjectVersion: 2, PublicMembers: &public}
	charterError(t, s, publish, "E_PROJECT_PUBLIC")
	public = []string{"member"}
	enterProject(t, s, publish)
	if !s.ExportLinkAgent("member") || !s.HasProjectPublicDirectory() {
		t.Fatal("explicit export did not become visible")
	}
	enterProject(t, s, &Op{Kind: OpProjectLeave, Token: "member", ProjectID: id})
	join.ProjectVersion = 2
	enterProject(t, s, join)
	if s.ExportLinkAgent("member") {
		t.Fatal("a new membership inherited an old export choice")
	}
}

func TestLinkedAskExpiresAsAWaitingLimit(t *testing.T) {
	s, id, _ := linkedFixture(t)
	q := enterProject(t, s, &Op{
		Kind: OpLinkEnqueue, Token: "member", LinkID: id, To: "peer@beta",
		LinkTransfer: &LinkTransfer{To: "peer"}, MsgType: MsgRequest, Body: "waiting",
	})["msg_serial"].(uint64)
	head := s.BoardLinkMail[id].Pending[0]
	enterProject(t, s, &Op{Kind: OpLinkReceipt, LinkID: id, LinkedReceipt: &LinkReceipt{
		Sequence: head.Sequence, Serial: 8, Digest: head.digest(),
	}})
	mustApply(t, s, &Op{Kind: OpSweep}, t0.Add(s.Limits.MaxDeadlineDormant+time.Second))
	if m := s.Messages[q]; m.State != MsgStateExpiredSilent || !strings.Contains(m.ExpireDetail, "local waiting limit") {
		t.Fatalf("expiry assigned foreign liveness without evidence: %+v", m)
	}
}

func TestLinkedSendRefusalsAndBoardWideBudget(t *testing.T) {
	s, id, project := linkedFixture(t)
	send := &Op{
		Kind: OpLinkEnqueue, Token: "missing", LinkID: id, To: "manager@beta",
		LinkTransfer: &LinkTransfer{To: "manager"}, MsgType: MsgRequest, Body: "work",
	}
	charterError(t, s, send, "E_BAD_TOKEN")
	send.Token = "member"
	send.Grant = RoleCoordinator
	charterError(t, s, send, "E_LINK_ARGUMENT")
	send.Grant = ""
	send.Body = strings.Repeat("b", s.Limits.MaxBodyBytes+1)
	charterError(t, s, send, "E_TOO_LARGE")
	send.Body = "work"
	enterProject(t, s, &Op{
		Kind: OpProjectPublish, Token: "manager", ProjectID: project, ProjectVersion: 2,
		ProjectCharter: map[string]string{"outside_mail": projectViaManager},
	})
	enterProject(t, s, &Op{Kind: OpProjectJoin, Token: "member", ProjectID: project, ProjectVersion: 2})
	charterError(t, s, send, "E_PROJECT_MAIL")
	send.Token = "admin"
	if err := s.Admit(send); err != nil {
		t.Fatalf("admin lost the existing outside-mail exemption: %v", err)
	}
	s.BoardLinkMail = map[string]*BoardLinkMail{"existing": {Pending: make([]LinkTransfer, allLinkPendingLimit)}}
	charterError(t, s, send, "E_LINK_QUEUE_FULL")
}

func TestLinkedReplyQueuesAndReportsRevocation(t *testing.T) {
	s, id, _ := linkedFixture(t)
	receive := &Op{Kind: OpLinkReceive, LinkID: id, LinkPeerPin: s.BoardLinks[id].PeerPin, LinkTransfer: &LinkTransfer{
		Sequence: 1, Origin: 5, From: "peer", To: "manager", Type: MsgQuestion, Body: "please reply",
	}}
	receipt := enterProject(t, s, receive)["receipt"].(LinkReceipt)
	answer := &Op{Kind: OpRespond, Token: "manager", MsgSerial: receipt.Serial, Disposition: "answer", Body: "the reply"}
	if got := enterProject(t, s, answer); got["link_outcome"] != "queued" {
		t.Fatalf("the answer did not enter the durable outbox: %v", got)
	}
	reply := s.BoardLinkMail[id].Pending[0]
	if reply.ReplyTo != 5 || reply.To != "peer" || reply.Outcome != MsgStateAnswered || reply.Body != answer.Body {
		t.Fatalf("queued answer lost the original foreign serial: %+v", reply)
	}
	receive.LinkTransfer.Sequence++
	next := enterProject(t, s, receive)["receipt"].(LinkReceipt)
	enterProject(t, s, &Op{Kind: OpLinkRevoke, BoardLink: &BoardLink{ID: id}})
	answer.MsgSerial = next.Serial
	if got := enterProject(t, s, answer); got["link_outcome"] != "revoked" {
		t.Fatalf("an isolated local answer did not report revocation: %v", got)
	}
}
