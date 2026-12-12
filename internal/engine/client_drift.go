// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

// ReportClientDrift sends a durable notice from the daemon to the
// operator. The local observer keeps its episode ID across a delivery retry.
func (e *Engine) ReportClientDrift(ctx context.Context, kind, episode, body string) error {
	_, err := e.query(ctx, func() core.Result {
		now := time.Now()
		reporter := e.state.Agents[e.dibsRowLocked()]
		if reporter == nil || reporter.Token == "" || reporter.Status != core.StatusActive {
			res, err := e.exec(dibsRegistration(), now)
			_, token, err := dibsRegistrationResult(res, err)
			if err != nil {
				return core.Result{"error": err}
			}
			reporter = e.state.AgentByToken(token)
		}
		result, err := e.exec(&core.Op{
			Kind: core.OpSendMessage, Token: reporter.Token, To: core.HumanActor,
			MsgType: core.MsgNotify, RequestPriority: "high", Body: body,
			OpID: "client-drift:" + kind + ":" + episode,
		}, now)
		if err != nil {
			return core.Result{"error": err}
		}
		return result
	})
	return err
}
