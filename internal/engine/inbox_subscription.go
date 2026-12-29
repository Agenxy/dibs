// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

type subscriptionSeat struct {
	id         string
	created    uint64
	connection string
}

// BeginInboxSubscription authenticates and reserves the seat on one writer
// trip. The transport releases the reservation when that subscription ends.
// Board-only listeners use SubscribeInfo and hold no agent credential.
func (e *Engine) BeginInboxSubscription(ctx context.Context, token, connection string) (string, uint64, func(), error) {
	if token == "" {
		id, since, err := e.SubscribeInfo(ctx, token)
		return id, since, func() {}, err
	}
	seat := subscriptionSeat{connection: connection} // read and written only by the writer after submission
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

func (o *recoveryObservation) openSubscription(row *core.Agent, connection string) subscriptionSeat {
	seat := subscriptionSeat{id: row.ID, created: row.CreatedSerial, connection: connection}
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

// Connection observations explain how to close a hold. An unlabelled older
// bridge still blocks recovery, and a claimed label can never clear a hold.
func (o *recoveryObservation) subscriptionRefusal(source, survivor *core.Agent) *core.Error {
	who := o.subscriptionHolder(source, survivor)
	if who == "" {
		return nil
	}
	hint := "ask the source session's operator to close the client holding its inbox subscription, " +
		"then wait a full idle window before previewing again"
	switch who {
	case "the replacement's own connection":
		hint = "ask the replacement to call recover_agent(agent:<exact source ID>, release_source_watch:true) " +
			"through its own bridge, then wait a full idle window before previewing again"
	case "another connection":
		hint = "ask the operator of the other connection to close the source's inbox subscription, " +
			"then wait a full idle window before previewing again"
	}
	return &core.Error{
		Code: "E_AGENT_LIVE", Msg: "the source still holds an authenticated inbox subscription on " + who,
		Hint: hint,
	}
}

func (o *recoveryObservation) subscriptionHolder(source, survivor *core.Agent) string {
	survivorConnections := make(map[string]bool)
	for seat := range o.subscriptions {
		if seat.id == survivor.ID && seat.created == survivor.CreatedSerial && seat.connection != "" {
			survivorConnections[seat.connection] = true
		}
	}
	var who string
	for seat := range o.subscriptions {
		if seat.id != source.ID || seat.created != source.CreatedSerial {
			continue
		}
		if seat.connection == "" || len(survivorConnections) == 0 {
			return "an unknown connection"
		}
		if !survivorConnections[seat.connection] {
			who = "another connection"
		} else if who == "" {
			who = "the replacement's own connection"
		}
	}
	return who
}
