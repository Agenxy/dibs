// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"encoding/base64"
	"encoding/json"
	"sort"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

func (e *Engine) parseMailCursor(l *core.Agent, cursor string) (mailCursor, error) {
	c := mailCursor{Cut: e.state.Serial, Rank: -1, Agent: l.ID, Created: l.CreatedSerial}
	if cursor == "" {
		c.asksFirst = true
		return c, nil
	}
	if len(cursor) > 1024 {
		return c, badMailPage()
	}
	cursor, c.asksFirst = strings.CutPrefix(cursor, asksFirstCursorPrefix)
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil || json.Unmarshal(raw, &c) != nil {
		return c, badMailPage()
	}
	if c.Agent != l.ID || c.Created != l.CreatedSerial || c.Cut > e.state.Serial ||
		c.Rank < 0 || c.Rank > c.orderRank(maxMailRank) || c.Serial == 0 || c.Serial > c.Cut {
		return c, badMailPage()
	}
	return c, nil
}

func (e *Engine) mailboxItems(l *core.Agent, cursor mailCursor, now time.Time) []*core.Message {
	mail := e.state.Inbox(l.ID)
	included := map[uint64]bool{}
	for _, m := range mail {
		included[m.Serial] = true
	}
	for _, m := range e.state.MailTo(l.ID) {
		if e.mailBelongsTo(m, l) && m.Owed(now) && !included[m.Serial] {
			mail = append(mail, m)
		}
	}
	sort.Slice(mail, func(i, j int) bool {
		a := cursor.orderRank(mailboxRank(mail[i], cursor.Cut, now))
		b := cursor.orderRank(mailboxRank(mail[j], cursor.Cut, now))
		if a != b {
			return a < b
		}
		return mail[i].Serial < mail[j].Serial
	})
	return mail
}
