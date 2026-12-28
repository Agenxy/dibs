// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/notify"
)

// NotificationCleanup is an additive relay envelope. The notice's top-level
// serial stays zero, so old relay readers ignore rather than present it.
type NotificationCleanup struct {
	Node        string   `json:"node"`
	Serials     []uint64 `json:"serials"`
	BannersOnly bool     `json:"-"` // local handover only; never sent to a relay
}

type humanNotificationRemover interface {
	RemoveMessages(string, []uint64) notify.Cleanup
}

type humanBannerRemover interface {
	WithdrawBanners(string, []uint64) notify.Cleanup
}

func humanDecision(m *core.Message) bool {
	if m == nil || (m.Type != core.MsgQuestion && m.Type != core.MsgRequest) {
		return false
	}
	switch m.State {
	case core.MsgStateWithdrawn, core.MsgStateAnswered, core.MsgStateApproved,
		core.MsgStateDenied, core.MsgStateDeclined, core.MsgStateDone:
		return true
	}
	return false
}

func (e *Engine) startHumanCleanup(ctx context.Context) {
	jobs := make(chan NotificationCleanup, notify.CleanupBatch)
	e.humanDelivery.mu.Lock()
	e.humanDelivery.cleanup = jobs
	n := e.humanDelivery.notifier
	e.humanDelivery.mu.Unlock()
	remove := notify.RemoveMessages
	withdraw := notify.WithdrawBanners
	if n != nil {
		if cleaner, ok := n.(humanNotificationRemover); ok {
			remove = cleaner.RemoveMessages
		} else {
			remove = func(string, []uint64) notify.Cleanup {
				return notify.Cleanup{State: "unsupported", BestEffort: true, Error: "configured notifier has no cleanup route"}
			}
		}
		if cleaner, ok := n.(humanBannerRemover); ok {
			withdraw = cleaner.WithdrawBanners
		} else {
			withdraw = func(string, []uint64) notify.Cleanup {
				return notify.Cleanup{
					State: "unsupported", BestEffort: true,
					Error: "configured notifier has no banner-only cleanup route",
				}
			}
		}
	}
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case batch := <-jobs:
				clean := remove
				if batch.BannersOnly {
					clean = withdraw
				}
				result := clean(batch.Node, batch.Serials)
				for _, serial := range batch.Serials {
					e.recordDesktopDelivery(serial, "cleanup_"+result.State, result.Error)
				}
			}
		}
	}()
}

// On the writer. No cleanup result changes replayable state.
func (e *Engine) requestHumanCleanup(serials []uint64) {
	if len(serials) == 0 || len(serials) > notify.CleanupBatch {
		return
	}
	batch := NotificationCleanup{Node: e.state.NodeID, Serials: append([]uint64(nil), serials...)}
	e.enqueueHumanNotice(HumanNotice{Cleanup: &batch})
	e.queueHumanCleanup(batch)
}

// Handover removes only the old banner. A reply window already open remains
// answerable, and cleanup failure must not prevent the joined presentation.
func (e *Engine) requestHumanBannerCleanup(serial uint64) {
	e.queueHumanCleanup(NotificationCleanup{Node: e.state.NodeID, Serials: []uint64{serial}, BannersOnly: true})
}

func (e *Engine) queueHumanCleanup(batch NotificationCleanup) {
	e.humanDelivery.mu.Lock()
	jobs := e.humanDelivery.cleanup
	e.humanDelivery.mu.Unlock()
	select {
	case jobs <- batch:
	default:
		for _, serial := range batch.Serials {
			e.recordDesktopDelivery(serial, "cleanup_failed", "notification cleanup queue is full or unavailable")
		}
	}
}

func (e *Engine) noteHumanCleanup(evs []core.Event) {
	human := e.humanIdentityLocked()
	if human == "" {
		return
	}
	for _, ev := range evs {
		switch ev.Type {
		case "message.withdrawn", "message.answered", "message.approved",
			"message.denied", "message.declined", "message.done":
		default:
			continue
		}
		serial, _ := ev.Data["msg_serial"].(uint64)
		m := e.state.Messages[serial]
		if m != nil && m.To == human && humanDecision(m) {
			e.requestHumanCleanup([]uint64{serial})
		}
	}
}

func (e *Engine) cleanupLateHumanPost(serial uint64) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, err := e.query(ctx, func() core.Result {
		if c := e.state.Contacts[serial]; c != nil && !c.ResolvedAt.IsZero() {
			e.requestHumanCleanup([]uint64{serial})
			return nil
		}
		m := e.state.Messages[serial]
		if m != nil && m.To == e.humanIdentityLocked() && humanDecision(m) {
			e.requestHumanCleanup([]uint64{serial})
		} else {
			e.humanDelivery.mu.Lock()
			d := e.humanDelivery.bySerial[serial]
			e.humanDelivery.mu.Unlock()
			if d.Route == "relay" {
				e.requestHumanBannerCleanup(serial)
			}
		}
		return nil
	})
	if err != nil {
		e.recordDesktopDelivery(serial, "cleanup_failed", fmt.Sprintf("late posting check: %v", err))
	}
}

// On the writer: bounded to newest retained outcomes, and one batched job.
func (e *Engine) humanCleanupAt(now time.Time) []uint64 {
	human := e.humanIdentityLocked()
	var serials []uint64
	for _, m := range e.state.MailTo(human) {
		if human != "" && m.To == human && humanDecision(m) &&
			!m.RetainUntil.IsZero() && m.RetainUntil.After(now) {
			serials = append(serials, m.Serial)
		}
	}
	for serial, c := range e.state.Contacts {
		if !c.ResolvedAt.IsZero() && now.Sub(c.ResolvedAt) <= 7*24*time.Hour {
			serials = append(serials, serial)
		}
	}
	sort.Slice(serials, func(i, j int) bool { return serials[i] > serials[j] })
	if len(serials) > notify.CleanupBatch {
		serials = serials[:notify.CleanupBatch]
	}
	return serials
}

// HumanCleanupForRelay derives one capped reconnect batch from retained outcomes.
func (e *Engine) HumanCleanupForRelay(ctx context.Context) (*NotificationCleanup, error) {
	if err := e.AdmitLegacyHumanAuthority(core.HumanAuthoritySession); err != nil {
		return nil, err
	}
	var batch *NotificationCleanup
	_, err := e.query(ctx, func() core.Result {
		serials := e.humanCleanupAt(time.Now())
		if len(serials) != 0 {
			batch = &NotificationCleanup{Node: e.state.NodeID, Serials: serials}
		}
		return nil
	})
	return batch, err
}
