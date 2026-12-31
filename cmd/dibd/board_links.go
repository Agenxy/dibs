// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/agenxy/dibs/internal/boardconfig"
	"github.com/agenxy/dibs/internal/boardlink"
	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/engine"
)

type linkService struct {
	eng      *engine.Engine
	cfg      boardconfig.LinkConfig
	identity boardlink.Identity
	hive     *hiveRosterCache
}

func newLinkService(eng *engine.Engine, cfg boardconfig.LinkConfig, dir string) (linkService, error) {
	service := linkService{
		eng: eng, cfg: cfg,
		hive: &hiveRosterCache{load: readHiveRoster, probes: make(chan struct{}, 4)},
	}
	if cfg.Addr == "" {
		return service, nil
	}
	identity, err := boardlink.OpenIdentity(dir, time.Now())
	if err != nil {
		return linkService{}, fmt.Errorf("open [link] identity: %w", err)
	}
	service.identity = identity
	return service, nil
}

func (s linkService) start(ctx context.Context, stop context.CancelFunc) (<-chan error, func(), error) {
	if s.cfg.Addr == "" {
		return nil, func() {}, nil
	}
	ln, err := net.Listen("tcp", s.cfg.Addr)
	if err != nil {
		return nil, nil, fmt.Errorf("bind [link] listener: %w", err)
	}
	srv := &http.Server{
		Handler: http.HandlerFunc(s.servePeer), TLSConfig: s.identity.ListenerTLS(),
		BaseContext:       func(net.Listener) context.Context { return ctx },
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 15 * time.Second,
		IdleTimeout: 30 * time.Second,
	}
	failed := make(chan error, 1)
	go func() {
		if err := srv.ServeTLS(ln, "", ""); err != nil && !errors.Is(err, http.ErrServerClosed) {
			failed <- fmt.Errorf("link listener stopped: %w", err)
			stop()
		}
	}()
	workerCtx, stopWorker := context.WithCancel(ctx)
	workerDone := make(chan struct{})
	go func() {
		defer close(workerDone)
		s.driveLinks(workerCtx)
	}()
	slog.Info("board-link TLS listener up", "addr", s.cfg.Addr, "key_pin", s.identity.Pin)
	return failed, func() {
		stopWorker()
		_ = srv.Close()
		_ = ln.Close()
		<-workerDone
	}, nil
}

func (s linkService) servePeer(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Origin") != "" {
		refuseLinkRoute(w)
		return
	}
	pin, err := boardlink.PeerPin(r.TLS)
	if err != nil || pin == s.identity.Pin {
		writeLinkPeerResult(w, nil, core.BoardLinkError())
		return
	}
	switch r.Method + " " + r.URL.Path {
	case "POST " + boardlink.EnrollPath:
		s.redeemLink(w, r, pin)
	case "POST " + boardlink.HiveOfferPath:
		s.receiveHiveOffer(w, r, pin)
	case "GET " + boardlink.HiveReceiptPath:
		res, err := s.eng.HiveLinkReceipt(r.Context(), r.Header.Get(boardlink.Header), pin)
		writeLinkPeerResult(w, res, err)
	case "POST " + boardlink.DeliverPath:
		s.receiveLinkedMail(w, r, pin)
	case "POST " + boardlink.ReadyPath:
		res, err := s.eng.LinkReady(r.Context(), r.Header.Get(boardlink.Header), pin)
		writeLinkPeerResult(w, res, err)
	case "GET " + boardlink.DirectoryPath:
		res, err := s.eng.LinkDirectory(r.Context(), r.Header.Get(boardlink.Header), pin)
		writeLinkPeerResult(w, res, err)
	default:
		refuseLinkRoute(w)
	}
}

func refuseLinkRoute(w http.ResponseWriter) {
	publicError(w, http.StatusForbidden, "E_LINK_SCOPE", "this route is outside board-link authority",
		"use the local Dibs connection for local and admin routes")
}

func (s linkService) redeemLink(w http.ResponseWriter, r *http.Request, pin string) {
	var input boardlink.Enrollment
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&input); err != nil {
		publicError(w, http.StatusBadRequest, "E_LINK_ARGUMENT", "invalid enrollment request",
			"run dibs link accept with the code printed by the issuing board")
		return
	}
	res, err := s.eng.WriteBoardLink(r.Context(), core.OpLinkRedeem, core.BoardLink{
		ID: input.ID, PeerPin: pin, InviteVerifier: boardlink.ProofVerifier(input.Proof),
	})
	if err == nil {
		// Local aliases and addresses belong to the admin surface.
		res = core.Result{"ok": true, "id": input.ID}
	}
	writeLinkPeerResult(w, res, err)
}

func writeLinkPeerResult(w http.ResponseWriter, res core.Result, err error) {
	var domain *core.Error
	if errors.As(err, &domain) {
		status := http.StatusBadRequest
		switch domain.Code {
		case "E_LINK_CREDENTIAL":
			status = http.StatusUnauthorized
		case "E_LINK_ORDER":
			status = http.StatusConflict
		case "E_MAILBOX_FULL":
			status = http.StatusTooManyRequests
		}
		publicError(w, status, domain.Code, domain.Msg, domain.Hint)
		return
	}
	writeAdminResult(w, res, err)
}

type linkAdminInput struct {
	Action string `json:"action"`
	Alias  string `json:"alias"`
	Peer   string `json:"peer"`
	Code   string `json:"code"`
	Node   string `json:"node"`
	ID     string `json:"id"`
}

func (s linkService) admin(w http.ResponseWriter, r *http.Request) {
	var in linkAdminInput
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in); err != nil {
		publicError(w, http.StatusBadRequest, "E_LINK_ARGUMENT", "invalid link admin request", "run dibs link --help")
		return
	}
	res, err := s.adminLink(r.Context(), in)
	var domain *core.Error
	if errors.As(err, &domain) {
		publicError(w, http.StatusBadRequest, domain.Code, domain.Msg, domain.Hint)
		return
	}
	writeAdminResult(w, res, err)
}

func (s linkService) adminLink(ctx context.Context, in linkAdminInput) (core.Result, error) {
	switch in.Action {
	case "list":
		return s.eng.BoardLinks(ctx)
	case "discover":
		return s.discoverLinkPeers(ctx)
	case "doctor":
		return s.diagnoseLinks(ctx)
	case "revoke":
		return s.eng.WriteBoardLink(ctx, core.OpLinkRevoke, core.BoardLink{Alias: in.Alias})
	}
	if s.cfg.Addr == "" {
		return nil, &core.Error{
			Code: "E_LINK_DISABLED", Msg: "the board-link listener is disabled",
			Hint: "configure [link] addr with a loopback IP and port, then restart this board",
		}
	}
	switch in.Action {
	case "fingerprint":
		return core.Result{"key_pin": s.identity.Pin}, nil
	case "retry":
		s.eng.SignalLinkWork()
		return core.Result{"ok": true, "state": "scheduled"}, nil
	case "create":
		return s.invite(ctx, in)
	case "accept":
		return s.accept(ctx, in)
	case "propose":
		return s.proposeHiveLink(ctx, in)
	case "accept-hive":
		return s.acceptHiveLink(ctx, in)
	case "retry-hive":
		return s.retryHiveLink(ctx, in.ID)
	default:
		return nil, &core.Error{Code: "E_LINK_ARGUMENT", Msg: "unknown link action", Hint: "run dibs link --help"}
	}
}

func (s linkService) invite(ctx context.Context, in linkAdminInput) (core.Result, error) {
	if !boardlink.ValidAuthority(in.Peer) {
		return nil, &core.Error{
			Code: "E_LINK_ARGUMENT", Msg: "peer address must be host:port",
			Hint: "pass the peer-visible address of the other board with --peer",
		}
	}
	code := boardlink.NewInvitation(s.cfg.Authority(), s.identity.Pin)
	now, known := s.eng.AccessTime()
	if !known {
		return nil, core.BoardLinkError()
	}
	res, err := s.eng.WriteBoardLink(ctx, core.OpLinkInvite, core.BoardLink{
		ID: code.ID, Alias: in.Alias, Remote: in.Peer, Issuer: true,
		InviteVerifier: boardlink.ProofVerifier(code.Proof), InviteUntil: now.Add(15 * time.Minute).UTC(),
	})
	if err != nil {
		return nil, err
	}
	res["code"], res["pin"] = code.Code(), code.Pin
	return res, nil
}

func (s linkService) accept(ctx context.Context, in linkAdminInput) (core.Result, error) {
	code, err := boardlink.DecodeInvitation(in.Code)
	if err != nil {
		return nil, err
	}
	if code.Pin == s.identity.Pin {
		return nil, &core.Error{
			Code: "E_LINK_ARGUMENT", Msg: "this invitation belongs to the same board",
			Hint: "run dibs link accept on the other board",
		}
	}
	if err := s.identity.CheckPeer(ctx, code.Addr, code.Pin); err != nil {
		return nil, err
	}
	if in.Alias == "" {
		in.Alias = "board-" + code.ID[:8]
	}
	link := core.BoardLink{ID: code.ID, Alias: in.Alias, Remote: code.Addr, PeerPin: code.Pin}
	if _, err := s.eng.WriteBoardLink(ctx, core.OpLinkPrepare, link); err != nil {
		return nil, err
	}
	data, _ := json.Marshal(boardlink.Enrollment{ID: code.ID, Proof: code.Proof})
	response, err := s.identity.Request(ctx, code.Addr, code.Pin, code.ID, http.MethodPost, boardlink.EnrollPath, data)
	if err != nil {
		return nil, err
	}
	var receipt struct {
		OK bool   `json:"ok"`
		ID string `json:"id"`
	}
	if json.Unmarshal(response, &receipt) != nil || !receipt.OK || receipt.ID != code.ID {
		return nil, &core.Error{
			Code: "E_LINK_RECEIPT", Msg: "issuer did not confirm this link generation",
			Hint: "check the issuing board, then retry dibs link accept with the original invitation",
		}
	}
	return s.eng.WriteBoardLink(ctx, core.OpLinkConfirm, link)
}
