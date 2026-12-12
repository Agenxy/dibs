// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"

	"github.com/agenxy/dibs/internal/boardlink"
	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/engine"
)

func (s linkService) receiveLinkedMail(w http.ResponseWriter, r *http.Request, pin string) {
	var t core.LinkTransfer
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10)).Decode(&t); err != nil {
		publicError(w, http.StatusBadRequest, "E_LINK_ARGUMENT", "invalid linked mail envelope",
			"retry the current queue head from the sending board")
		return
	}
	res, err := s.eng.ReceiveLinkMail(r.Context(), r.Header.Get(boardlink.Header), pin, t,
		r.URL.RawQuery == boardlink.ContactRetryQuery)
	writeLinkPeerResult(w, res, err)
}

func (s linkService) driveLinks(ctx context.Context) {
	known := s.driveLinkBatch(ctx, nil)
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.eng.LinkWorkEvents():
			known = s.driveLinkBatch(ctx, known)
		case <-s.eng.LinkContactEvents():
			work, err := s.eng.TakeLinkContacts(ctx)
			if err == nil {
				runLinkBatch(ctx, work, func(item engine.LinkWork) {
					s.deliverLinkQueue(ctx, item.Link, item.Head, true)
				})
			}
		}
	}
}

func (s linkService) driveLinkBatch(ctx context.Context, known map[string]bool) map[string]bool {
	work, err := s.eng.PendingLinks(ctx)
	if err != nil {
		return known
	}
	current := make(map[string]bool, len(work))
	for _, item := range work {
		current[item.Link.ID] = true
	}
	runLinkBatch(ctx, work, func(item engine.LinkWork) {
		if !known[item.Link.ID] {
			_, _ = s.linkRequest(ctx, item.Link, http.MethodPost, boardlink.ReadyPath, nil)
		}
		s.refreshLinkDirectory(ctx, item.Link)
		s.deliverLinkQueue(ctx, item.Link, item.Head, false)
	})
	return current
}

func runLinkBatch(ctx context.Context, work []engine.LinkWork, run func(engine.LinkWork)) {
	const parallel = 8
	var workers sync.WaitGroup
	defer workers.Wait()
	limit := make(chan struct{}, parallel)
	for _, item := range work {
		select {
		case limit <- struct{}{}:
		case <-ctx.Done():
			return
		}
		workers.Go(func() {
			defer func() { <-limit }()
			run(item)
		})
	}
}

func (s linkService) deliverLinkQueue(
	ctx context.Context, link core.BoardLink, head *core.LinkTransfer, contactRetry bool,
) {
	route := boardlink.DeliverPath
	if contactRetry {
		route += "?" + boardlink.ContactRetryQuery
	}
	for head != nil && ctx.Err() == nil {
		data, _ := json.Marshal(head)
		wire, err := s.linkRequest(ctx, link, http.MethodPost, route, data)
		if err != nil {
			return // the durable head is retried only after another event
		}
		var response struct {
			Receipt core.LinkReceipt `json:"receipt"`
		}
		if json.Unmarshal(wire, &response) != nil ||
			s.eng.RecordLinkReceipt(ctx, link.ID, response.Receipt) != nil {
			return
		}
		head = s.currentLinkHead(ctx, link.ID)
	}
}

func (s linkService) currentLinkHead(ctx context.Context, id string) *core.LinkTransfer {
	rows, err := s.eng.PendingLinks(ctx)
	if err != nil {
		return nil
	}
	for _, row := range rows {
		if row.Link.ID == id {
			return row.Head
		}
	}
	return nil
}

func (s linkService) refreshLinkDirectory(ctx context.Context, link core.BoardLink) {
	body, err := s.linkRequest(ctx, link, http.MethodGet, boardlink.DirectoryPath, nil)
	if err != nil {
		return
	}
	var directory struct {
		Agents []struct {
			Agent string `json:"agent"`
			Name  string `json:"name"`
		} `json:"agents"`
	}
	if json.Unmarshal(body, &directory) != nil || len(directory.Agents) > 1024 {
		return
	}
	rows := make([]core.Result, 0, len(directory.Agents))
	for _, a := range directory.Agents {
		if len(a.Agent) == 0 || len(a.Agent) > 128 || len(a.Name) > 256 {
			continue
		}
		rows = append(rows, core.Result{"address": a.Agent + "@" + link.Alias, "name": a.Name})
	}
	s.eng.ObserveLinkDirectory(ctx, link.ID, link.PeerPin, rows)
}

func (s linkService) linkRequest(
	ctx context.Context, link core.BoardLink, method, route string, data []byte,
) ([]byte, error) {
	return s.identity.Request(ctx, link.Remote, link.PeerPin, link.ID, method, route, data)
}
