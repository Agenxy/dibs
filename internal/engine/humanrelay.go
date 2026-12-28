// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
	hostdisplay "github.com/agenxy/dibs/internal/hostname"
	"github.com/agenxy/dibs/internal/humanask"
)

// The human relay: the person's own Mac, attached to a board that runs
// somewhere else. docs/NETWORK.md §8.
//
// While one is attached, mail to the person goes to it instead of to this
// machine's screen, because this machine may be a server in a room nobody is
// in. The relay shows it on the person's Mac and answers through the same op
// every other answer uses (respondAsHuman), so an agent cannot tell, or need
// to tell, which screen the answer came from.

// HumanNotice is one message for the person, as a relay shows it.
type HumanNotice struct {
	Serial    uint64                `json:"serial"`
	Type      string                `json:"type"`
	Priority  string                `json:"priority,omitempty"`
	From      string                `json:"from"`
	FromName  string                `json:"from_name,omitempty"`
	Who       string                `json:"who,omitempty"`
	Body      string                `json:"body"`
	Choices   []string              `json:"choices,omitempty"`
	Grant     string                `json:"grant,omitempty"`
	Adopt     string                `json:"adopt,omitempty"`
	Merge     *core.MergeRequest    `json:"merge,omitempty"`
	Recovery  *core.RecoveryRequest `json:"recovery,omitempty"`
	AdoptName string                `json:"adopt_name,omitempty"`
	Node      string                `json:"node,omitempty"`
	Cleanup   *NotificationCleanup  `json:"notification_cleanup,omitempty"`
	Contact   *humanask.Contact     `json:"contact,omitempty"`
	Deadline  time.Time             `json:"deadline,omitzero"`
}

// Privileged is whether approving this grants something: a role, a
// permission, or another agent's mail. Approving one needs a fresh signature.
func (n HumanNotice) Privileged() bool {
	m := core.Message{Grant: n.Grant, Adopt: n.Adopt, Merge: n.Merge, Recovery: n.Recovery}
	return m.HasApprovalEffect()
}

// relayQueue bounds what one relay may fall behind by. A relay that cannot
// keep up loses notices, never the mail: everything is still on the board.
const relayQueue = 64

type humanRelays struct {
	mu   sync.Mutex
	next int
	subs map[int]chan HumanNotice
}

// AttachHumanRelay admits a legacy relay before installing its subscription.
// Detach is always safe to call and never makes another authority decision.
func (e *Engine) AttachHumanRelay() (<-chan HumanNotice, func(), error) {
	if err := e.AdmitLegacyHumanAuthority(core.HumanAuthoritySession); err != nil {
		return nil, func() {}, err
	}
	r := &e.relays
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.subs == nil {
		r.subs = map[int]chan HumanNotice{}
	}
	id := r.next
	r.next++
	ch := make(chan HumanNotice, relayQueue)
	r.subs[id] = ch
	return ch, func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if c, ok := r.subs[id]; ok {
			delete(r.subs, id)
			close(c)
		}
	}, nil
}

// HumanRelays is how many relays are attached right now.
func (e *Engine) HumanRelays() int {
	e.relays.mu.Lock()
	defer e.relays.mu.Unlock()
	return len(e.relays.subs)
}

// enqueueHumanNotice hands a notice to every attached relay and counts
// those that took it. Never blocks: a full relay is skipped and says so in the log.
func (e *Engine) enqueueHumanNotice(n HumanNotice) int {
	r := &e.relays
	r.mu.Lock()
	defer r.mu.Unlock()
	took := 0
	for id, ch := range r.subs {
		select {
		case ch <- n:
			took++
		default:
			slog.Warn("a human relay is not keeping up; this notice skipped it, the mail is on the board",
				"relay", id, "msg", n.Serial)
		}
	}
	return took
}

// PendingForHuman is the person's open questions and requests plus unposted
// high-priority alerts, for a relay that has just attached.
func (e *Engine) PendingForHuman(ctx context.Context) ([]HumanNotice, error) {
	if err := e.AdmitLegacyHumanAuthority(core.HumanAuthoritySession); err != nil {
		return nil, err
	}
	var out []HumanNotice
	plans := map[uint64]contactLinkPlan{}
	_, err := e.query(ctx, func() core.Result {
		human := e.humanIdentityLocked()
		for _, m := range e.state.MailTo(human) {
			if !e.prepareHumanMailForRelay(m, human) {
				continue
			}
			out = append(out, e.noticeOf(m))
		}
		for _, c := range e.state.Contacts {
			if !e.outstandingHumanContact(c) || !e.prepareHumanHandover(c.Serial) {
				continue
			}
			n, plan := e.contactNotice(c)
			out = append(out, n)
			plans[n.Serial] = plan
		}
		e.postColdClaudeContact(len(out) != 0)
		return nil
	})
	for i := range out {
		if plan, ok := plans[out[i].Serial]; ok {
			enrichContactURL(&out[i], plan)
		}
	}
	slices.SortFunc(out, func(a, b HumanNotice) int { return cmp.Compare(a.Serial, b.Serial) })
	return out, err
}

// On the writer. Terminal/expired mail and posted informational alerts never
// enter catch-up; an unanswered local ask can move without changing mail state.
func (e *Engine) prepareHumanMailForRelay(m *core.Message, human string) bool {
	if m.To != human || m.Terminal() {
		return false
	}
	if !humanAskType(m.Type) && (!m.HighPriorityNotify() || e.deliveryForHuman(m).Posted) {
		return false
	}
	if pending, _ := nativeHumanPending(m, time.Now()); !pending {
		return false
	}
	return e.prepareHumanHandover(m.Serial)
}

func (e *Engine) prepareHumanHandover(serial uint64) bool {
	if e.HumanRelays() == 0 {
		return !e.localHumanPresentationPending(serial)
	}
	e.handoverHumanToRelay(serial)
	return true
}

// noticeOf renders one stored message as a notice. On the loop.
func (e *Engine) noticeOf(m *core.Message) HumanNotice {
	n := HumanNotice{
		Serial: m.Serial, Type: m.Type, From: m.From, FromName: e.agentName(m.From), Body: m.Body,
		Priority: m.RequestPriority,
		Deadline: m.Deadline,
		Choices:  m.Choices, Grant: m.Grant, Adopt: m.Adopt,
		Node: e.state.NodeID,
	}
	if a := e.state.Agents[m.From]; a != nil {
		view := *a
		if a.Agent != nil {
			info := *a.Agent
			info.Host = e.boardHostLabel(a.Agent, nil, hostdisplay.Current().Name)
			view.Agent = &info
		}
		n.Who = whoIs(&view)
	}
	if m.Merge != nil {
		effect := *m.Merge
		n.Merge = &effect
		n.Body = fmt.Sprintf("Approve merges %s into %s, moving its mailbox, claims, memberships and nonce mappings. "+
			"The source closes; the survivor keeps its identity and role; the fork's credential will open %s.\n\n%s",
			m.Merge.From, m.Merge.Into, m.Merge.Into, m.Body)
	}
	if m.Recovery != nil {
		effect := *m.Recovery
		n.Recovery = &effect
		n.Body = fmt.Sprintf("Approve recovers %s into %s, moving its future mail "+
			"and retaining its declarations as inactive history.\n\n%s",
			m.Recovery.From, m.Recovery.Into, m.Body)
	}
	if m.Adopt != "" {
		n.AdoptName = e.agentName(m.Adopt)
	}
	return n
}

// HumanNoticeFor returns one message addressed to the person, open or not,
// so an answer can be checked against what it answers.
func (e *Engine) HumanNoticeFor(ctx context.Context, serial uint64) (HumanNotice, bool, error) {
	if err := e.AdmitLegacyHumanAuthority(core.HumanAuthoritySession); err != nil {
		return HumanNotice{}, false, err
	}
	return e.humanNoticeForAdmitted(ctx, serial)
}

// The answer/comment path has already admitted its action-bound Answer proof.
// A projection here must not demand a second, differently bound Session proof.
func (e *Engine) humanNoticeForAdmitted(ctx context.Context, serial uint64) (HumanNotice, bool, error) {
	var (
		n     HumanNotice
		found bool
		open  bool
	)
	_, err := e.query(ctx, func() core.Result {
		m := e.state.Messages[serial]
		if m == nil || m.To == "" || m.To != e.humanIdentityLocked() {
			return nil
		}
		found, open, n = true, !m.Terminal(), e.noticeOf(m)
		return nil
	})
	if err != nil {
		return HumanNotice{}, false, err
	}
	if !found {
		return HumanNotice{}, false, ErrNotTheHumans
	}
	return n, open, nil
}

// ErrNotTheHumans is a serial that is not a message to the person.
var ErrNotTheHumans = errors.New("no message to the human has that serial")

// AnswerAsHuman records a relay's answer, synchronously, so the relay learns
// whether it landed.
func (e *Engine) AnswerAsHuman(ctx context.Context, serial uint64, disposition, body string) error {
	if err := e.AdmitLegacyHumanAuthority(core.HumanAuthorityAnswer); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_, token, err := e.HumanAgent(ctx)
	if err != nil {
		return fmt.Errorf("could not act as the human: %w", err)
	}
	if disposition == "comment" {
		if strings.TrimSpace(body) == "" {
			return errors.New("a reply without deciding needs text")
		}
		n, open, err := e.humanNoticeForAdmitted(ctx, serial)
		if err != nil {
			return err
		}
		if !open || n.Type != core.MsgRequest {
			return errors.New("reply without deciding needs an open request to the human")
		}
		// A normal human-authored message, with an explicit reference; no
		// response op, verdict, role grant or merge effect is fabricated.
		res, err := e.doHumanRelayAnswer(ctx, &core.Op{
			Kind: core.OpSendMessage, Token: token, To: n.From, MsgType: core.MsgNotify,
			Body: fmt.Sprintf("Reply to request #%d (no decision):\n\n%s", serial, body),
		})
		if err == nil {
			if ce, ok := res["error"].(*core.Error); ok && ce != nil {
				return ce
			}
		}
		return err
	}
	res, err := e.doHumanRelayAnswer(ctx, &core.Op{
		Kind: core.OpRespond, Token: token, MsgSerial: serial,
		Disposition: disposition, Body: body,
	})
	if err != nil {
		return err
	}
	if ce, ok := res["error"].(*core.Error); ok && ce != nil {
		return ce
	}
	return nil
}

// The HTTP human API has verified the device/session and any per-approval
// signature before reaching here. Keep the joined issuance on the query so
// the writer serializes this answer against host revocation. Only the trusted
// human operation inside that query executes as the human, not a host agent.
func (e *Engine) doHumanRelayAnswer(ctx context.Context, op *core.Op) (core.Result, error) {
	if _, joined := HostPrincipalFrom(ctx); !joined {
		return e.Do(ctx, op)
	}
	return e.query(ctx, func() core.Result {
		res, err := e.execWithReceipt(op, time.Now(), nil, nil, false, nil, harnessenv.SessionProcess{})
		if err != nil {
			return core.Result{"error": err}
		}
		e.sendAdvisories(op, res, time.Now())
		return res
	})
}
