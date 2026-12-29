// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package mcp

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"path/filepath"
	"strconv"

	"github.com/agenxy/dibs/internal/engine"
	"github.com/agenxy/dibs/internal/harnessenv"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/procinfo"
)

// Private managed-bridge control and additive native delivery metadata.
const (
	// NativeMailboxMethod is private bridge control, absent from tools/list.
	NativeMailboxMethod  = "dibs/credentials/confirm-native-mailbox"
	NativeMailboxMetaKey = "com.dibs/native_mailbox"
	NativeMailboxHeader  = "X-Dibs-Native-Mailbox"
)

// The physical session is verified independently of the bridge's native
// principal check. Process ancestry does NOT establish non-ChildID: the trusted
// managed bridge does that before invoking the private confirmation method.
func nativeMailboxContext(ctx context.Context, session string) context.Context {
	if !localtransport.IsLocal(ctx) || session == "" {
		return ctx
	}
	if _, joined := engine.HostPrincipalFrom(ctx); joined {
		return ctx
	}
	if _, invited := engine.InvitationFrom(ctx); invited {
		return ctx
	}
	pid, started := localtransport.PeerPID(ctx), procinfo.Stamp(localtransport.PeerStart(ctx))
	if _, ok := harnessenv.ClaudeProcessForBridge(pid, started, session); !ok {
		return ctx
	}
	// This is the exact board selected by the owner-authenticated Unix
	// connection, not a path supplied by the caller. Its current native lane
	// must name this peer incarnation, not merely another descendant of the
	// same harness process.
	address, ok := ctx.Value(http.LocalAddrContextKey).(*net.UnixAddr)
	if !ok {
		return ctx
	}
	lanePath := filepath.Join(filepath.Dir(address.Name), "bridge-principals", "lane-"+session)
	raw, err := localtransport.ReadPrivateSingleFile(lanePath)
	var lane struct {
		PID   int    `json:"pid"`
		Start string `json:"start"`
	}
	if err != nil || json.Unmarshal(raw, &lane) != nil || lane.PID != pid || lane.Start != started {
		return ctx
	}
	return engine.WithNativeSocketBridge(ctx, engine.NativeSocketBridge{
		Session: session, Process: strconv.Itoa(pid) + ":" + started,
	})
}

func selfWakePeerContext(ctx context.Context) context.Context {
	pid := localtransport.PeerPID(ctx)
	if pid <= 1 || !localtransport.IsLocal(ctx) {
		return ctx
	}
	return engine.WithSelfWakePeer(ctx, strconv.Itoa(pid)+":"+procinfo.Stamp(localtransport.PeerStart(ctx)))
}

func (s *Server) confirmNativeMailbox(ctx context.Context, raw json.RawMessage) (any, *rpcError) {
	var p struct {
		Token   string `json:"token"`
		Logical string `json:"logical_session"`
	}
	if json.Unmarshal(raw, &p) != nil || len(p.Token) > 1024 || len(p.Logical) > 1024 {
		return nil, &rpcError{
			Code: -32602, Message: "invalid native mailbox confirmation",
			Data: hint("retry the private confirmation from the same verified native bridge"),
		}
	}
	res, err := s.eng.ConfirmNativeMailbox(ctx, p.Token, p.Logical)
	if err != nil {
		return nil, rpcErrFrom(err)
	}
	return res, nil
}
