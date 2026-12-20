// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package procinfo

import (
	"context"
	"time"
)

const nativeSnapshotBudget = time.Second

type snapshotBudgetKey struct{}

// WithSnapshotBudget makes sibling native inventories share one absolute
// deadline, including retries and daemon-owned work using WithoutCancel.
// It retains no rows or errors and does not cancel unrelated request work:
// unavailable observation must not prevent durable registration or a reply.
func WithSnapshotBudget(ctx context.Context) context.Context {
	if _, ok := ctx.Value(snapshotBudgetKey{}).(time.Time); ok {
		return ctx
	}
	deadline := time.Now().Add(nativeSnapshotBudget)
	if parent, ok := ctx.Deadline(); ok && parent.Before(deadline) {
		deadline = parent
	}
	return context.WithValue(ctx, snapshotBudgetKey{}, deadline)
}

// SnapshotBudgetContext bounds a caller's wait for native evidence by the same
// absolute request budget as Snapshot. Cancelling this child does not cancel
// daemon-owned completion or the unrelated request mutation.
func SnapshotBudgetContext(parent context.Context) (context.Context, context.CancelFunc) {
	deadline := time.Now().Add(nativeSnapshotBudget)
	if shared, ok := parent.Value(snapshotBudgetKey{}).(time.Time); ok && shared.Before(deadline) {
		deadline = shared
	}
	// An equal deadline otherwise creates a second timer that can finish
	// inventory before the caller's own deadline has cancelled it.
	if inherited, ok := parent.Deadline(); ok && !deadline.Before(inherited) {
		return context.WithCancel(parent)
	}
	return context.WithDeadline(parent, deadline)
}
