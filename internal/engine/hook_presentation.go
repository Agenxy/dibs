// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

type hookPresentation struct {
	text                   string
	mail                   []fyiPresentation
	notices, announcements []string
	pointerIdentities      []string
	outcomes               map[uint64]uint64
}

func (e *Engine) presentHook(
	out core.Result, event string, l *core.Agent, view hookPresentation, now time.Time,
) error {
	mail := presentedMailKeys(l.ID, view.mail)
	status := e.hookPendingStatus(event, l.ID, mail, view.announcements, view.notices)
	text := status.AppendTo(view.text)
	if text == "" {
		return nil
	}
	addDelivery(out, event, text)
	if !resultFitsFYIPresentation(out) {
		view = e.hookPointerView(l.ID, view)
		mail = presentedMailKeys(l.ID, view.mail)
		status = e.hookPendingStatus(event, l.ID, mail, view.announcements, view.notices)
		addDelivery(out, event, status.AppendTo(view.text))
	}
	return e.creditHookPresentation(l, event, view, now)
}

func (e *Engine) creditHookPresentation(l *core.Agent, event string, view hookPresentation, now time.Time) error {
	mail := presentedMailKeys(l.ID, view.mail)
	if err := e.recordFYIPresentation(l, view.mail, now); err != nil {
		return err
	}
	if err := e.consumeOutcomes(l.ID, view.outcomes, now); err != nil {
		return err
	}
	e.markWoken(mail, now)
	if view.pointerIdentities != nil {
		e.markPresentation(l, "", view.pointerIdentities)
	} else {
		e.markNoticePresentation(l, view.notices)
		e.markInformationalNoticesDelivered(event, l.ID, view.notices)
	}
	e.markPresentation(l, "mail:", mail)
	e.markPresentation(l, "announcement:", view.announcements)
	return nil
}

// A large hook result may return a file reference instead of model context.
// Replace it with fixed-size references to a bounded selection, and preserve
// explicit reads of everything whose body was omitted.
func (e *Engine) hookPointerView(agent string, full hookPresentation) hookPresentation {
	const limit = core.MaxMailboxPage
	var out hookPresentation
	var b strings.Builder
	b.WriteString("Dibs mailbox references:")
	for _, item := range full.mail[:min(limit, len(full.mail))] {
		out.mail = append(out.mail, fyiPresentation{serial: item.serial})
		fmt.Fprintf(&b, "\n  Mail #%d: read_mail(%d).", item.serial, item.serial)
	}
	for _, key := range full.announcements[:min(limit, len(full.announcements))] {
		_, serial, _ := strings.Cut(key, "\x00")
		out.announcements = append(out.announcements, key)
		fmt.Fprintf(&b, "\n  Announcement #%s: inbox.", serial)
	}
	for _, n := range e.unseenNotices(agent) {
		key := noticeKey(agent, n.Serial)
		if !slices.Contains(full.notices, key) {
			continue
		}
		out.notices = append(out.notices, key)
		out.pointerIdentities = append(out.pointerIdentities, restartNoticeKey(agent, n))
		if n.ReadParent {
			fmt.Fprintf(&b, "\n  Update #%d: read_mail(%d).", n.Serial, n.Msg)
		} else {
			fmt.Fprintf(&b, "\n  Update #%d: inbox.", n.Serial)
		}
		if len(out.notices) == limit {
			break
		}
	}
	out.text = b.String()
	return out
}
