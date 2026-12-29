// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package mcp

import (
	"context"
	"strings"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/engine"
)

// InboxWatchConnectionMetaKey is an opaque per-bridge correlation for the
// recovery hint. Each inbox stream still authenticates with its own token.
const InboxWatchConnectionMetaKey = "com.dibs/inbox_watch_connection"

func inboxWatchConnection(meta map[string]any) string {
	selfWake, _ := meta[SelfWakeMetaKey].(bool)
	id, _ := meta[InboxWatchConnectionMetaKey].(string)
	if !selfWake || len(id) != 26 || strings.IndexFunc(id, func(c rune) bool {
		return (c < 'A' || c > 'Z') && (c < '2' || c > '7')
	}) >= 0 {
		return ""
	}
	return id
}

// The client owns the watch and handles release before forwarding tools/call.
// Receiving this option here must never fall through to mailbox recovery.
func (s *Server) recoverAgent(ctx context.Context, a *toolArgs) (core.Result, error) {
	if a.ReleaseSourceWatch {
		return nil, &core.Error{
			Code: "E_INBOX_WATCH_RELEASE", Msg: "the daemon cannot release a stdio bridge's inbox watch",
			Hint: "use recover_agent(release_source_watch:true) from the replacement on the bridge " +
				"holding both watches, or update that bridge if it does not support release",
		}
	}
	return s.eng.RecoverAgent(ctx, a.Token, a.AgentRef, engine.MergeOptions{DryRun: a.DryRun, Fence: a.Fence})
}
