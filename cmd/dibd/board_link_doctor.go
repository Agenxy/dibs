// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"errors"
	"net"
	"sync"
	"time"

	"github.com/agenxy/dibs/internal/boardlink"
	"github.com/agenxy/dibs/internal/core"
)

func (s linkService) diagnoseLinks(ctx context.Context) (core.Result, error) {
	links, err := s.eng.PendingLinks(ctx)
	if err != nil {
		return nil, err
	}
	// The ledger bounds the number of links. One shared deadline bounds the
	// entire check even if all the forwards are down.
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	rows := make([]boardlink.Diagnostic, len(links))
	var probes sync.WaitGroup
	for index, work := range links {
		probes.Go(func() {
			link := work.Link
			err := s.identity.CheckPeer(ctx, link.Remote, link.PeerPin)
			rows[index] = boardlink.Diagnostic{Alias: link.Alias, Remote: link.Remote, State: linkReachability(err)}
		})
	}
	probes.Wait()
	return core.Result{"links": rows, "listener_enabled": s.cfg.Addr != ""}, nil
}

func linkReachability(err error) string {
	var network *net.OpError
	switch {
	case err == nil:
		return boardlink.PinnedTLS
	case errors.Is(err, boardlink.ErrPeerPinMismatch):
		return boardlink.WrongKey
	case errors.As(err, &network) && network.Op == "dial":
		return boardlink.DialFailed
	default:
		return boardlink.TLSFailed
	}
}
