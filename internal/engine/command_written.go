// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

// Command acceptance is per original item, never a successful-delivery timer.
// Capture before execution; mail that arrives while it runs stays unoffered.
// Metadata-only acceptance records an FYI announcement, never full-body
// consumption or an outcome read. The command receipt itself stays derived.
func (e *Engine) freshCommandKeys(agent string, now time.Time) []string {
	var keys []string
	for _, key := range e.deliveryKeysAt(agent, now) {
		if !e.commandWritten[key] && !e.nativeUnknown[key] {
			keys = append(keys, key)
		}
	}
	return keys
}

func (e *Engine) recordCommandWritten(cmd wakePlan, started time.Time) {
	queued := cmd.queuedDelivery()
	if len(cmd.commandKeys) == 0 && !queued {
		return
	}
	_, _ = e.query(e.wakeContext, func() core.Result {
		l := e.state.Agents[cmd.agent]
		if l == nil || l.Retired() || l.CreatedSerial != cmd.createdSerial || !l.SessionIsCurrent(cmd.session) ||
			e.commandEpoch[cmd.agent] != cmd.commandEpoch ||
			(cmd.host != "" && e.remoteHostOf(l) != cmd.host) {
			return nil
		}
		if e.commandWritten == nil {
			e.commandWritten = map[string]bool{}
		}
		e.noteAntigravityAccepted(cmd)
		unread, err := e.markCommandKeysWritten(cmd.commandKeys, l, queued)
		if err != nil {
			return core.Result{"error": err}
		}
		e.rememberJoinedCodexBaseline(cmd.host, cmd.receivingCodexEpoch)
		e.rememberRestartWake(l, cmd.commandKeys, cmd.receivingCodexEpoch)
		if queued {
			e.noteQueuedMailOffer(cmd, started, unread)
		}
		return nil
	})
}

func (e *Engine) markCommandKeysWritten(keys []string, l *core.Agent, queued bool) ([]uint64, error) {
	var unread []uint64
	for _, key := range keys {
		e.commandWritten[key] = true
		kind, item, _ := strings.Cut(key, ":")
		who, raw, _ := strings.Cut(item, "\x00")
		if kind != "mail" || who != l.ID {
			continue
		}
		serial, _ := strconv.ParseUint(raw, 10, 64)
		m := e.state.Messages[serial]
		if queued && unreadContactAsk(m) && e.mailBelongsTo(m, l) {
			unread = append(unread, serial)
		}
		// A hook or read may already have presented the FYI while the command ran.
		if m == nil || m.Type != core.MsgNotify || m.Consumed || e.messagePresented(l.ID, m) {
			continue
		}
		if err := e.announceFYI(l, serial, time.Now()); err != nil {
			return nil, err
		}
	}
	return unread, nil
}

// An observed app incarnation is a new receiving endpoint. Forget only these
// outstanding delivery receipts, and fence an old in-flight command's success.
// Retrying the same incarnation keeps already recovered items deduplicated.
func (e *Engine) resetCommandIncarnation(agent, epoch string) {
	e.resetCommandIncarnationKeeping(agent, epoch, "")
}

func (e *Engine) resetCommandIncarnationKeeping(agent, epoch, keepCodexEpoch string) {
	if e.commandEpoch[agent] == epoch {
		return // a retry of this observation keeps already recovered items deduplicated
	}
	e.resetRestartWakes(agent, keepCodexEpoch)
	if e.commandEpoch == nil {
		e.commandEpoch = map[string]string{}
	}
	e.commandEpoch[agent] = epoch
	for key := range e.commandWritten {
		_, item, _ := strings.Cut(key, ":")
		if strings.HasPrefix(item, agent+"\x00") && !e.restartWakes.items[key].inCodexEpoch(keepCodexEpoch) {
			delete(e.commandWritten, key)
		}
	}
	for key := range e.nativeUnknown {
		_, item, _ := strings.Cut(key, ":")
		if strings.HasPrefix(item, agent+"\x00") {
			delete(e.nativeUnknown, key)
		}
	}
}

func (e *Engine) pruneCommandEpochs() {
	for agent := range e.commandEpoch {
		if row := e.state.Agents[agent]; row == nil || row.Retired() {
			delete(e.commandEpoch, agent)
		}
	}
}

func (e *Engine) pruneCommandWritten(live map[string]bool) {
	e.pruneCommandEpochs()
	e.wakers.mu.Lock()
	for agent, offer := range e.wakers.queuedMail {
		offer.serials = slices.DeleteFunc(offer.serials, func(serial uint64) bool {
			return !unreadContactAsk(e.state.Messages[serial]) || !live["mail:"+noticeKey(agent, serial)]
		})
		if len(offer.serials) == 0 {
			delete(e.wakers.queuedMail, agent)
		} else {
			e.wakers.queuedMail[agent] = offer
		}
	}
	e.wakers.mu.Unlock()
	for key := range e.commandWritten {
		if !live[key] {
			delete(e.commandWritten, key)
		}
	}
	for key := range e.nativeUnknown {
		if !live[key] {
			delete(e.nativeUnknown, key)
		}
	}
}
