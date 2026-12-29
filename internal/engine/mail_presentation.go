// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import "github.com/agenxy/dibs/internal/core"

// Presentation records what entered a recipient's context. Transport
// acceptance remains separate and cannot mark a mailbox item seen.
func (e *Engine) markPresentation(row *core.Agent, kind string, keys []string) {
	if len(keys) == 0 {
		return
	}
	m := &e.restartWakes
	if m.presented == nil {
		m.presented = map[string]uint64{}
	}
	changed := false
	for _, item := range keys {
		key := kind + item
		created, ok := m.presented[key]
		if !ok || created != row.CreatedSerial {
			m.presented[key] = row.CreatedSerial
			changed = true
		}
	}
	if changed {
		e.saveRestartWakes()
	}
}

func (e *Engine) hasPresentation(agent, key string) bool {
	row := e.state.Agents[agent]
	created, ok := e.restartWakes.presented[key]
	return ok && row != nil && row.CreatedSerial == created
}

func presentedMailKeys(agent string, items []fyiPresentation) []string {
	keys := make([]string, 0, len(items))
	for _, item := range items {
		keys = append(keys, noticeKey(agent, item.serial))
	}
	return keys
}

// Use only the announcements included in the returned view.
func (e *Engine) presentAnnouncementView(row *core.Agent, result core.Result) {
	announcements, _ := result["announcements"].([]core.Result)
	if len(announcements) == 0 || !resultFitsFYIPresentation(result) {
		return
	}
	var keys []string
	for _, item := range announcements {
		serial, _ := item["serial"].(uint64)
		if serial != 0 {
			keys = append(keys, noticeKey(row.ID, serial))
		}
	}
	e.markPresentation(row, "announcement:", keys)
}
