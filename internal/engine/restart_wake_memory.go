// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

type restartWakeFence struct {
	Created    uint64 `json:"created"`
	Session    string `json:"session"`
	CodexEpoch string `json:"codex_epoch,omitempty"`
}

func (f restartWakeFence) inCodexEpoch(epoch string) bool {
	return epoch != "" && f.CodexEpoch == epoch
}

type restartWakeReceipts struct {
	Node             string                      `json:"node"`
	Items            map[string]restartWakeFence `json:"items"`
	Presented        map[string]uint64           `json:"presented,omitempty"`
	AntigravityEpoch string                      `json:"antigravity_epoch,omitempty"`
	ChatGPTEpoch     string                      `json:"chatgpt_epoch,omitempty"`
	JoinedCodexEpoch map[string]string           `json:"joined_codex_epoch,omitempty"`
}

// This derived evidence lets startup and reconnect distinguish accepted
// delivery from work that still needs a wake. A socket write without
// new-turn evidence cannot retire a lost wake or its existing Stop fallback.
type restartWakeMemory struct {
	path             string
	items            map[string]restartWakeFence // accepted transport offers, writer-owned
	presented        map[string]uint64           // presentation by agent incarnation, writer-owned
	antigravityEpoch string                      // writer-owned
	chatGPTEpoch     string                      // writer-owned
	joinedCodexEpoch map[string]string
	saves            chan restartWakeReceipts // latest snapshot wins
}

const restartWakeFileLimit = 16 << 20

// SetRestartWakeFile loads the board's derived wake receipts before Run.
func (e *Engine) SetRestartWakeFile(path string) {
	e.restartWakes.path = path
	if path == "" {
		return
	}
	file, err := os.Open(path) // #nosec G304 -- board-owned data directory.
	if os.IsNotExist(err) {
		return
	}
	if err != nil {
		slog.Warn("cannot read restart wake receipts", "err", err)
		return
	}
	defer func() { _ = file.Close() }()
	raw, err := io.ReadAll(io.LimitReader(file, restartWakeFileLimit+1))
	var saved restartWakeReceipts
	if err != nil || len(raw) > restartWakeFileLimit ||
		json.Unmarshal(raw, &saved) != nil || saved.Node != e.state.NodeID {
		slog.Warn("ignoring unavailable restart wake receipts; an unconfirmed wake may repeat")
		return
	}
	e.restartWakes.items = saved.Items
	e.restartWakes.presented = saved.Presented
	e.restartWakes.antigravityEpoch = saved.AntigravityEpoch
	e.restartWakes.chatGPTEpoch = saved.ChatGPTEpoch
	e.restartWakes.joinedCodexEpoch = saved.JoinedCodexEpoch
}

func (m *restartWakeMemory) start() func() {
	if m.path == "" {
		return func() {}
	}
	m.saves = make(chan restartWakeReceipts, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for state := range m.saves {
			m.save(state)
		}
	}()
	return func() { close(m.saves); <-done }
}

func (m *restartWakeMemory) save(state restartWakeReceipts) {
	raw, err := json.Marshal(state)
	if err == nil && len(raw) <= restartWakeFileLimit {
		tmp := m.path + ".tmp"
		if err := os.WriteFile(tmp, raw, 0o600); err == nil { // #nosec G703 -- same directory as the board's receipt file.
			if err := os.Rename(tmp, m.path); err == nil { // #nosec G703 -- atomically replace the board-owned file.
				return
			}
		}
	}
	slog.Warn("cannot save restart wake receipts; an unconfirmed wake may repeat")
}

func (e *Engine) saveRestartWakes() {
	m := &e.restartWakes
	if m.saves == nil {
		return
	}
	select {
	case <-m.saves: // coalesce if disk is still writing an older snapshot
	default:
	}
	m.saves <- restartWakeReceipts{
		Node: e.state.NodeID, Items: maps.Clone(m.items), Presented: maps.Clone(m.presented),
		AntigravityEpoch: m.antigravityEpoch, ChatGPTEpoch: m.chatGPTEpoch, JoinedCodexEpoch: maps.Clone(m.joinedCodexEpoch),
	}
}

func (e *Engine) rememberRestartWake(l *core.Agent, keys []string, codexEpoch string) {
	if len(keys) == 0 || e.restartWakes.saves == nil {
		return
	}
	m := &e.restartWakes
	if m.items == nil {
		m.items = map[string]restartWakeFence{}
	}
	fence := restartWakeFence{Created: l.CreatedSerial, Session: socketSessionKey(l), CodexEpoch: codexEpoch}
	var accepted []string
	notices := map[string]bool{}
	for _, key := range keys {
		if item, ok := strings.CutPrefix(key, "notice:"); ok {
			notices[item] = true
		} else {
			accepted = append(accepted, key)
		}
	}
	if len(notices) != 0 {
		for _, n := range e.takeNotices(l.ID) {
			if notices[noticeKey(l.ID, n.Serial)] {
				accepted = append(accepted, restartNoticeKey(l.ID, n))
			}
		}
	}
	changed := false
	for _, key := range accepted {
		if old, exists := m.items[key]; !exists || old != fence {
			m.items[key] = fence
			changed = true
		}
	}
	if changed {
		e.saveRestartWakes()
	}
}

// A sweep can assign one ledger position to several expiries. Derived
// notices can also reuse the current board serial. Include the actual
// notice identity so a different item cannot inherit the old receipt.
func restartNoticeKey(agent string, n notice) string {
	return fmt.Sprintf("notice:%s\x00%d\x00%s\x00%d\x00%d", agent, n.Serial, n.Kind, n.Msg, n.At.UnixNano())
}

func (e *Engine) rememberRestartPresentation(l *core.Agent, mail, notices, announcements []string) {
	e.markPresentation(l, "mail:", mail)
	e.markPresentation(l, "announcement:", announcements)
	if e.restartWakes.saves == nil {
		return
	}
	wanted := map[string]bool{}
	for _, item := range notices {
		wanted[item] = true
	}
	var keys []string
	for _, n := range e.takeNotices(l.ID) {
		key := noticeKey(l.ID, n.Serial)
		if contactWakeNotice(n) && wanted[key] {
			keys = append(keys, "notice:"+key)
		}
	}
	e.rememberRestartWake(l, keys, "")
}

func (e *Engine) pruneRestartWakes(live map[string]bool) {
	old := len(e.restartWakes.items) + len(e.restartWakes.presented)
	maps.DeleteFunc(e.restartWakes.items, func(key string, _ restartWakeFence) bool { return !live[key] })
	maps.DeleteFunc(e.restartWakes.presented, func(key string, _ uint64) bool { return !live[strings.TrimPrefix(key, "hint:")] })
	if len(e.restartWakes.items)+len(e.restartWakes.presented) != old {
		e.saveRestartWakes()
	}
}

func (e *Engine) resetRestartWakes(agent, keepCodexEpoch string) {
	old := len(e.restartWakes.items)
	maps.DeleteFunc(e.restartWakes.items, func(key string, fence restartWakeFence) bool {
		_, item, _ := strings.Cut(key, ":")
		return strings.HasPrefix(item, agent+"\x00") && !fence.inCodexEpoch(keepCodexEpoch)
	})
	if len(e.restartWakes.items) != old {
		e.saveRestartWakes()
	}
}

func (e *Engine) restartWakeOwed(l *core.Agent, now time.Time) bool {
	if l.Retired() || e.WakePolicy() == WakeNone {
		return false
	}
	session := socketSessionKey(l)
	unsent := func(key string) bool {
		got := e.restartWakes.items[key]
		return got.Created != l.CreatedSerial || got.Session != session
	}
	for _, m := range e.state.Inbox(l.ID) {
		if e.restartUnseenMail(l.ID, m) && unsent("mail:"+noticeKey(l.ID, m.Serial)) {
			return true
		}
	}
	for _, n := range e.takeNotices(l.ID) {
		if e.noticeDue(l.ID, n, now) && e.socketActionableNotice(n) && unsent(restartNoticeKey(l.ID, n)) {
			return true
		}
	}
	_, keys := e.dueAnnouncements(l.ID)
	for _, key := range keys {
		if unsent("announcement:" + key) {
			return true
		}
	}
	return false
}

func (e *Engine) restartUnseenMail(agent string, m *core.Message) bool {
	return m.UnconsumedEnvelope() && !e.messagePresented(agent, m) && !m.FYIPresented() && e.socketActionableMessage(m)
}
