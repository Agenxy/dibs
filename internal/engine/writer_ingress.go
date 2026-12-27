// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import "github.com/agenxy/dibs/internal/core"

// All preflight refusals run before normalization, address resolution or lazy
// identity creation. They inspect the op, immutable inputs and writer-owned
// maps only; no verification or credential-file I/O belongs here.
func (e *Engine) admitWriterOpLocked(op *core.Op) error {
	if err := e.admitHumanAuthorityOpLocked(op); err != nil {
		return err
	}
	if op.Kind == core.OpBindBoardHuman {
		return humanBindingRequired()
	}
	if core.ReaderRequirement(op.Kind) {
		return &core.Error{
			Code: "E_NOT_PERMITTED", Msg: "reader requirements are written only by the daemon",
			Hint: "submit the intended feature operation; its writer records the requirement",
		}
	}
	if op.Kind == core.OpRefreshSessionProcess {
		return &core.Error{
			Code: "E_NOT_PERMITTED", Msg: "the daemon verifies its own session process evidence",
			Hint: "call through your own local harness bridge with your agent token",
		}
	}
	if op.Kind == core.OpStalledWorkNotified || op.Kind == core.OpStalledWorkObserved {
		return &core.Error{
			Code: "E_NOT_PERMITTED", Msg: "the daemon reports its own stalled-work observations",
			Hint: "use check_in to see the board's current work",
		}
	}
	return daemonContactIngressError(op.Kind)
}
