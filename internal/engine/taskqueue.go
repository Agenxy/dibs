// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

func owedCall(m *core.Message) string {
	return fmt.Sprintf("when finished: respond(msg_serial:%d, disposition:\"done\", body:...); "+
		"report steps with disposition:\"progress\"", m.Serial)
}

func parkRequestCall(serial uint64) string {
	return fmt.Sprintf(`declare(text:"Request #%d", waiting:"<what it waits on>", refs:["request:%d"])`, serial, serial)
}

func (e *Engine) owedWorkView(agent string, now time.Time) []core.Result {
	obligations := e.owedWorkMessages(agent, now)
	worker := e.state.Agents[agent]
	var stalled map[uint64]int64
	if len(obligations) > 0 && worker != nil && wakeHarness(worker) == "codex" {
		stalled = e.stalledWorkAt(worker, obligations, now).requests
	}
	var out []core.Result
	for _, m := range obligations {
		r := core.Result{
			"msg_serial": m.Serial, "from": m.From, "from_name": e.agentName(m.From),
			"state": m.State, "completion": owedCall(m),
		}
		if m.AssignedTo(worker) {
			r["assigned_project"] = m.ProjectAssignment
		}
		switch m.State {
		case core.MsgStatePending, core.MsgStateDelivered, core.MsgStateAcked:
			delete(r, "completion")
			r["start"] = fmt.Sprintf("respond(msg_serial:%d, disposition:\"approve\") to accept", m.Serial)
			r["decline"] = fmt.Sprintf("respond(msg_serial:%d, disposition:\"decline\", body:...) to decline", m.Serial)
		case core.MsgStateQueued:
			r["start"] = fmt.Sprintf("when you choose to start: respond(msg_serial:%d, disposition:\"approve\")", m.Serial)
		case core.MsgStateApproved:
			r["park"] = parkRequestCall(m.Serial)
		}
		if age, ok := stalled[m.Serial]; ok {
			r["stalled"], r["unchanged_for_s"] = true, age
		}
		out = append(out, r)
	}
	return out
}

// The work view also shows incoming assignments before the recipient
// decides. Only accepted obligations participate in work slots and continuation.
func (e *Engine) owedWorkMessages(agent string, now time.Time) []*core.Message {
	if len(e.state.Projects) == 0 {
		return e.obligationsOf(agent, now)
	}
	worker, human := e.state.Agents[agent], e.humanRowLocked()
	var buckets [3][]*core.Message
	for _, m := range e.state.MailTo(agent) {
		if m.To != agent {
			continue
		}
		priority := 2
		if m.From == human && human != "" {
			priority = 0
		} else if m.AssignedTo(worker) {
			priority = 1
		}
		if m.Owed(now) || priority < 2 && m.PendingWork() {
			buckets[priority] = append(buckets[priority], m)
		}
	}
	if len(buckets[1]) == 0 {
		// Without an assignment, preserve the work view's accepted-only
		// contents and serial order even when a project exists.
		accepted := slices.DeleteFunc(buckets[0], func(m *core.Message) bool { return !m.Owed(now) })
		buckets[2] = append(buckets[2], accepted...)
		buckets[0] = nil
	}
	var out []*core.Message
	for _, group := range buckets {
		sort.Slice(group, func(i, j int) bool { return group[i].Serial > group[j].Serial })
		out = append(out, group...)
	}
	return out
}

// SetQueueOrderLock authenticates inside the writer loop and fixes the permission
// vocabulary before entering the existing tokenless permission mutation. No token
// bearing system op is accepted, and callers cannot supply the recorded actor.
func (e *Engine) SetQueueOrderLock(
	ctx context.Context, token, agent string, serial uint64, locked bool,
) (core.Result, error) {
	var mutationErr error
	res, err := e.query(ctx, func() core.Result {
		now := time.Now()
		actor, refused := e.authRead(ctx, token, now)
		if refused != nil {
			return refused
		}
		if !actor.IsCoordinator() {
			return core.Result{"error": &core.Error{
				Code: "E_NOT_PERMITTED", Msg: "queue policy needs a coordinator or admin",
				Hint: "ask the human or coordinator to change the scoped queue_order_lock permission",
			}}
		}
		kind := core.OpRevokePermission
		if locked {
			kind = core.OpGrantPermission
		}
		op := &core.Op{
			Kind: kind, To: agent, Mode: core.PermQueueOrderLock, MsgSerial: serial,
			PermissionActor: actor.ID, PermissionActorCreated: actor.CreatedSerial,
		}
		// This op is built here rather than arriving through exec, so the
		// name resolution exec does at ingress has to be done here too.
		addressed, refErr := e.resolveAgentRefs(op)
		if mutationErr = refErr; mutationErr != nil {
			return nil
		}
		if mutationErr = e.state.Admit(op); mutationErr != nil {
			return nil
		}
		r, applyErr := e.applyAndLedger(op, now)
		mutationErr = applyErr
		if r != nil && len(addressed) > 0 {
			r["addressed"] = e.addressedNote(op, addressed)
		}
		return r
	})
	if err != nil {
		return nil, err
	}
	return res, mutationErr
}

// SetQueueOrderLockByHuman is used only behind the existing HTTP admin gate.
func (e *Engine) SetQueueOrderLockByHuman(
	ctx context.Context, agent string, serial uint64, locked bool,
) (core.Result, error) {
	kind := core.OpRevokePermission
	if locked {
		kind = core.OpGrantPermission
	}
	return e.Do(ctx, &core.Op{Kind: kind, To: agent, Mode: core.PermQueueOrderLock, MsgSerial: serial})
}

func (e *Engine) taskQueueView(agent string) []core.Result {
	var out []core.Result
	owner := e.state.Agents[agent]
	now := time.Now()
	for i, m := range e.state.TaskQueue(agent) {
		r := core.Result{
			"msg_serial": m.Serial, "from": m.From, "from_name": e.agentName(m.From),
			"position": i + 1, "priority": m.EffectivePriority(),
			"sender_priority": m.RequestPriority, "deadline": m.Deadline,
			"overdue": queueOverdue(m, now) > 0, "overdue_s": queueOverdue(m, now).Seconds(),
			"locked": m.QueueOrderLocked || (owner != nil && owner.HasPermission(core.PermQueueOrderLock)),
		}
		if m.QueueBy != "" {
			r["by"] = m.QueueBy
			r["by_name"] = e.agentName(m.QueueBy)
		}
		out = append(out, r)
	}
	return out
}

func (e *Engine) prepareQueueDebt(op *core.Op) error {
	if op.Kind == core.OpRespond && (op.Disposition == "queue" || op.Disposition == "approve") {
		m := e.state.Messages[op.MsgSerial]
		op.QueueDebt = m != nil && m.Type == core.MsgRequest && m.Grant == "" && m.Adopt == "" &&
			m.ProjectLeave == "" && !m.RetiresIdentity() && m.From != m.To
		if op.QueueDebt {
			op.MailboxUnreadOnly = true
			return e.state.Admit(op)
		}
	}
	if op.Kind == core.OpSendMessage {
		op.QueueDebt = true
	} // capacity decision is ledgered; finishSend does not mark pending mail owed
	return nil
}

// rebuildQueueNotices reconstructs ordering news from replayed state, not the
// bounded event ring. It stays nonblocking and never starts the recipient.
func (e *Engine) rebuildQueueNotices() {
	if e.state == nil {
		return
	}
	var changed []*core.Message
	for _, m := range e.state.Messages {
		asker := e.state.Agents[m.From]
		if m.State == core.MsgStateQueued && asker != nil && !asker.Retired() &&
			m.QueueChangedSerial > m.RespondedAt && m.QueueChangedSerial > m.OutcomeReadAt &&
			m.QueueChangedSerial > asker.AckedSerial {
			changed = append(changed, m)
		}
	}
	sort.Slice(changed, func(i, j int) bool { return changed[i].QueueChangedSerial < changed[j].QueueChangedSerial })
	for _, m := range changed {
		e.noteEvent(core.Event{
			Type: "message.queue_changed", Agent: m.QueueBy, To: m.From,
			Serial: m.QueueChangedSerial, TS: m.QueueChangedAt,
			Data: map[string]any{"msg_serial": m.Serial},
		})
	}
}

// queueMessageView projects live rank and inherited locks without changing
// replayable message fields (adoption can merge queues with equal stored ranks).
func (e *Engine) queueMessageView(m *core.Message) *core.Message {
	if m.ClaudeRelaySession != "" && e.visibleClaudeRelaySession(m) == "" {
		view := *m
		view.ClaudeRelaySession = ""
		return &view
	}
	if m.State != core.MsgStateQueued {
		return m
	}
	view := *m
	view.QueueRank = e.state.QueuePosition(m)
	if owner := e.state.Agents[m.To]; owner != nil && owner.HasPermission(core.PermQueueOrderLock) {
		view.QueueOrderLocked = true
	}
	return &view
}

func queueOverdue(m *core.Message, now time.Time) time.Duration {
	if m.Deadline.IsZero() || !now.After(m.Deadline) {
		return 0
	}
	return now.Sub(m.Deadline)
}

func (e *Engine) addQueueCheckpoint(res core.Result, actor *core.Agent, op *core.Op, now time.Time) {
	if res == nil || actor == nil || op.Kind != core.OpRespond {
		return
	}
	switch op.Disposition {
	case "queue", "approve", "done", "decline":
		queue := e.taskQueueView(actor.ID)
		if len(queue) > respondListCap {
			res["more_task_queue"] = len(queue) - respondListCap
			queue = queue[:respondListCap]
		}
		res["task_queue"] = queue
		owes := e.owedSerials(actor.ID, now)
		if len(owes) > respondListCap {
			res["owes_count"] = len(owes)
			owes = owes[:respondListCap]
		}
		res["owes"] = owes
		next, more := nextOwedWork(e.owedWorkView(actor.ID, now), e.humanRowLocked())
		res["owed_work"] = next
		if more > 0 {
			res["more_owed_work"] = more
			res["owed_work_hint"] = "check_in or inbox lists every owed item with its call"
		}
	}
}

// respondListCap bounds the queue and owes lists a respond result carries:
// gpt-agenxy-dev-1's approve replies listed 47 owed serials and the whole
// overdue queue on every call (2026-10-21 survey). The head is the reminder;
// check_in and inbox carry the rest.
const respondListCap = 8

// nextOwedWork keeps one entry in a respond result. If the member has an
// assignment, preserve charter priority. Otherwise prefer the next queued
// item's literal start call and then the first owed item. Every respond used to
// echo the whole list (28 and 34 entries in the 2026-10-18 fleet survey, from
// k7-dev and gpt-agenxy-dev-1), which buried the acknowledgement it came with.
// The full list is still on check_in and inbox, and owes still names every
// serial.
func nextOwedWork(owed []core.Result, human string) ([]core.Result, int) {
	if len(owed) <= 1 {
		return owed, 0
	}
	head := owed[0]
	if head["assigned_project"] != nil || human != "" && head["from"] == human &&
		slices.ContainsFunc(owed, func(row core.Result) bool { return row["assigned_project"] != nil }) {
		return owed[:1], len(owed) - 1
	}
	for _, r := range owed {
		if r["state"] == core.MsgStateQueued {
			head = r
			break
		}
	}
	return []core.Result{head}, len(owed) - 1
}
