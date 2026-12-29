// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package mcp

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/engine"
	"github.com/agenxy/dibs/internal/harnessenv"
	"github.com/agenxy/dibs/internal/hookcustody"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/paths"
	"github.com/agenxy/dibs/internal/procinfo"
)

const (
	// NativeHookPollMethod handles the lifecycle event of a verified command hook.
	NativeHookPollMethod = "dibs/hooks/poll-native"
	// NativeHookOfferMethod reads the current offer proof for that same verified hook.
	NativeHookOfferMethod = "dibs/hooks/offer-native"
)

type nativeHookInput struct {
	Session string `json:"session_id"`
	Event   string `json:"event"`
	Offer   string `json:"offer_identity,omitempty"`
}

func nativeHookPeer(ctx context.Context, session string) (harnessenv.SessionProcess, string, bool) {
	if !localtransport.IsLocal(ctx) || !core.LooksLikeThreadID(session) {
		return harnessenv.SessionProcess{}, "", false
	}
	if _, joined := engine.HostPrincipalFrom(ctx); joined {
		return harnessenv.SessionProcess{}, "", false
	}
	if _, invited := engine.InvitationFrom(ctx); invited {
		return harnessenv.SessionProcess{}, "", false
	}
	address, ok := ctx.Value(http.LocalAddrContextKey).(*net.UnixAddr)
	if !ok {
		return harnessenv.SessionProcess{}, "", false
	}
	parent, ok := harnessenv.ClaudeProcessForHook(localtransport.PeerPID(ctx),
		procinfo.Stamp(localtransport.PeerStart(ctx)), session)
	return parent, filepath.Dir(address.Name), ok
}

func lockNativeHookCache(dir string) (func(), error) {
	if err := localtransport.CheckDirectoryBoundary(dir); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "harness-nonces.json.scope.lock")
	// Same lock all managed cache writers hold, but NEVER wait for one.
	// #nosec G304 -- exact lock inside the verified private board.
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := paths.LockExclusive(file, false); err != nil {
		_ = file.Close()
		return nil, err
	}
	return func() { _ = paths.UnlockAndClose(file) }, nil
}

func (s *Server) pollNativeHook(ctx context.Context, raw json.RawMessage, token string, lookup bool) (any, *rpcError) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var in nativeHookInput
	if json.Unmarshal(raw, &in) != nil || !in.valid(lookup) {
		return nil, nativeHookRefusal()
	}
	parent, dir, ok := nativeHookPeer(ctx, in.Session)
	if !ok {
		return nil, nativeHookRefusal()
	}
	unlock, err := lockNativeHookCache(dir)
	if err != nil {
		return nil, nativeHookRefusal()
	}
	defer unlock()
	saved, err := hookcustody.Read(dir, in.Session, s.eng.NodeID())
	if err != nil || subtle.ConstantTimeCompare([]byte(saved.Token), []byte(token)) != 1 {
		return nil, nativeHookRefusal()
	}
	if lookup {
		out, err := s.eng.NativeSocketPromptLookup(ctx, in.Session, s.eng.HostID(), engine.NativeHookCustody(saved))
		if err != nil {
			return nil, rpcErrFrom(err)
		}
		if !s.nativeHookStillCurrent(ctx, parent, dir, in, saved) {
			return nil, nativeHookRefusal()
		}
		return out, nil
	}
	plan, err := s.eng.PrepareNativeHook(
		ctx, in.Session, in.Event, s.eng.HostID(), engine.NativeHookCustody(saved), in.Offer,
	)
	if err != nil || plan == nil {
		return nil, nativeHookRefusal()
	}
	if !s.nativeHookStillCurrent(ctx, parent, dir, in, saved) {
		return nil, nativeHookRefusal()
	}
	out, err := s.eng.PresentNativeHook(ctx, plan)
	if err != nil {
		return nil, rpcErrFrom(err)
	}
	return out, nil
}

func (in nativeHookInput) valid(lookup bool) bool {
	if lookup || in.Offer != "" {
		return in.Event == "UserPromptSubmit" && len(in.Offer) <= 64
	}
	return in.Event == "Stop" || in.Event == "SessionStart" || in.Event == "UserPromptSubmit"
}

func (s *Server) nativeHookStillCurrent(
	ctx context.Context, parent harnessenv.SessionProcess, dir string, in nativeHookInput, saved hookcustody.Saved,
) bool {
	again, againDir, ok := nativeHookPeer(ctx, in.Session)
	current, err := hookcustody.Read(dir, in.Session, s.eng.NodeID())
	return ok && again == parent && dir == againDir && err == nil && current == saved && ctx.Err() == nil
}

func nativeHookRefusal() *rpcError {
	return &rpcError{
		Code: -32602, Message: "native hook identity is unconfirmed",
		Data: hint("leave the items unseen; retry only at the next native lifecycle boundary"),
	}
}
