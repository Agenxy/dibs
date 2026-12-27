// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

// SeatStatus reads the durable seat record without marking the caller active
// or acknowledging any deliveries.
func (e *Engine) SeatStatus(ctx context.Context, token, ref string) (core.Result, error) {
	return e.query(ctx, func() core.Result {
		if _, result := e.authObserve(token, time.Now()); result != nil {
			return result
		}
		id, result := e.mailboxSelector(ref)
		if result != nil {
			return result
		}
		if seat := e.state.Agents[id]; seat != nil {
			return seat.SeatStatus()
		}
		return core.Result{"error": &core.Error{
			Code: "E_NO_AGENT", Msg: "no seat matches that reference",
			Hint: "call check_in for the board's agent IDs, then call seat_status with the stable agent ID",
		}}
	})
}
