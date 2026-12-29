// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

type subscriptionSeat struct {
	id      string
	created uint64
}

// BeginInboxSubscription authenticates and reserves the seat on one writer
// trip. The transport releases the reservation when that subscription ends.
// Board-only listeners use SubscribeInfo and hold no agent credential.
func (e *Engine) BeginInboxSubscription(ctx context.Context, token string) (string, uint64, func(), error) {
	if token == "" {
		id, since, err := e.SubscribeInfo(ctx, token)
		return id, since, func() {}, err
	}
	var seat subscriptionSeat // read and written only by the writer
	release := func() {
		_, _ = e.query(context.Background(), func() core.Result {
			if seat.id != "" {
				e.recoveryClock.closeSubscription(e.state, seat, time.Now())
				seat = subscriptionSeat{}
			}
			return nil
		})
	}
	id, since, err := e.subscribeInfo(ctx, token, &seat)
	if err != nil {
		// Cancellation can race the committed query's reply.
		release()
		return "", 0, nil, err
	}
	return id, since, release, nil
}

func (o *recoveryObservation) openSubscription(row *core.Agent) subscriptionSeat {
	seat := subscriptionSeat{id: row.ID, created: row.CreatedSerial}
	if o.subscriptions == nil {
		o.subscriptions = make(map[subscriptionSeat]int)
	}
	o.subscriptions[seat]++
	return seat
}

func (o *recoveryObservation) closeSubscription(st *core.State, seat subscriptionSeat, now time.Time) {
	if o.subscriptions[seat] > 1 {
		o.subscriptions[seat]--
	} else {
		delete(o.subscriptions, seat)
	}
	if row := st.Agents[seat.id]; row != nil && row.CreatedSerial == seat.created {
		o.noteContact(row, now)
	}
}
