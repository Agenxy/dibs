// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"

	"github.com/agenxy/dibs/internal/core"
)

// BackupBoundary takes a cut between completed writes. Open must only capture
// file handles and metadata. The caller owns and closes any captured handles,
// including when the request is cancelled.
func (e *Engine) BackupBoundary(ctx context.Context, open func(string, uint64, core.Limits) error) error {
	result, err := e.query(ctx, func() core.Result {
		if err := ctx.Err(); err != nil {
			return core.Result{"error": err}
		}
		return core.Result{"error": open(e.state.NodeID, e.state.Serial, e.state.Limits)}
	})
	if err != nil {
		return err
	}
	captureErr, _ := result["error"].(error)
	return captureErr
}
