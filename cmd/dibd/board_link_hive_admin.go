// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/agenxy/dibs/internal/boardlink"
	"github.com/agenxy/dibs/internal/core"
)

type hiveLinkReceipt struct {
	ID            string `json:"id"`
	ReceiptSerial uint64 `json:"receipt_serial"`
}

func (s linkService) proposeHiveLink(ctx context.Context, in linkAdminInput) (core.Result, error) {
	if !core.ValidHiveIdentity(in.Node) || !core.ValidBoardLinkAlias(in.Alias) || !boardlink.ValidAuthority(in.Peer) {
		return nil, &core.Error{
			Code: "E_LINK_ARGUMENT", Msg: "invalid hive node ID, local alias or route",
			Hint: "use dibs link discover, then dibs link propose <full-node-id> --as <alias> --via <host:port>",
		}
	}
	roster, err := s.hive.load(ctx)
	if err != nil {
		return nil, err
	}
	_, advert, _ := roster.signedPeer(in.Node)
	evidence, ok := roster.verifyPair(roster.local.NodeID, s.identity.Pin, in.Node, advert.KeyPin)
	if !ok || in.Node == roster.local.NodeID || s.identity.Pin == advert.KeyPin {
		return nil, hiveLinkAdvertError()
	}
	if err := s.identity.CheckPeer(ctx, in.Peer, advert.KeyPin); err != nil {
		return nil, hiveLinkRouteError(err)
	}
	var nonce [16]byte
	_, _ = rand.Read(nonce[:])
	now, known := s.eng.AccessTime()
	if !known {
		return nil, core.BoardLinkError()
	}
	offer := core.HiveLinkOffer{
		SourceNode: roster.local.NodeID, TargetNode: in.Node, SourcePin: s.identity.Pin, TargetPin: advert.KeyPin,
		Nonce: hex.EncodeToString(nonce[:]), ExpiresAt: now.Add(core.HiveLinkOfferLife).Unix(),
	}
	link := core.BoardLink{
		ID: offer.ID(), Alias: in.Alias, Remote: in.Peer, PeerPin: advert.KeyPin, Issuer: true,
		Hive: &core.HiveBoardLink{Offer: offer, Evidence: evidence},
	}
	if _, err := s.eng.WriteBoardLink(ctx, core.OpHiveLinkOffer, link); err != nil {
		return nil, err
	}
	return s.postHiveOffer(ctx, link)
}

func (s linkService) acceptHiveLink(ctx context.Context, in linkAdminInput) (core.Result, error) {
	link, err := s.eng.HiveLink(ctx, in.ID)
	if err != nil {
		return nil, err
	}
	if link.Issuer || !core.ValidBoardLinkAlias(in.Alias) || !boardlink.ValidAuthority(in.Peer) {
		return nil, &core.Error{
			Code: "E_LINK_ARGUMENT", Msg: "expected an incoming generation, local alias and route",
			Hint: "use dibs link list, then dibs link accept-hive <generation> --as <alias> --via <host:port>",
		}
	}
	if link.Ready && link.Alias == in.Alias && link.Remote == in.Peer {
		return link.AdminResult(), nil
	}
	roster, err := s.hive.load(ctx)
	if err != nil {
		return nil, err
	}
	link.Alias, link.Remote = in.Alias, in.Peer
	return s.admitHiveAcceptance(ctx, roster, link, core.HiveLinkLocalAdmin, "")
}

func (s linkService) admitHiveAcceptance(
	ctx context.Context, roster hiveRoster, link core.BoardLink, authority, policyDigest string,
) (core.Result, error) {
	offer := link.Hive.Offer
	evidence, ok := roster.verifyPair(offer.TargetNode, s.identity.Pin, offer.SourceNode, offer.SourcePin)
	if !ok || s.identity.Pin != offer.TargetPin || evidence.HiveID != link.Hive.Evidence.HiveID {
		return nil, hiveLinkAdvertError()
	}
	if err := s.identity.CheckPeer(ctx, link.Remote, link.PeerPin); err != nil {
		return nil, hiveLinkRouteError(err)
	}
	link.Hive = &core.HiveBoardLink{Offer: offer, Evidence: evidence, AcceptedBy: authority, PolicyDigest: policyDigest}
	res, err := s.eng.WriteBoardLink(ctx, core.OpHiveLinkAccept, link)
	if err == nil {
		s.eng.SignalLinkWork()
	}
	return res, err
}

func (s linkService) retryHiveLink(ctx context.Context, id string) (core.Result, error) {
	link, err := s.eng.HiveLink(ctx, id)
	if err != nil {
		return nil, err
	}
	if !link.Issuer {
		return nil, core.BoardLinkError()
	}
	if link.Ready {
		return link.AdminResult(), nil
	}
	receipt, err := s.callHivePeer(ctx, link, http.MethodGet, boardlink.HiveReceiptPath, nil)
	if err == nil && receipt.ReceiptSerial != 0 {
		return s.confirmHiveLink(ctx, link, receipt)
	}
	if now, known := s.eng.AccessTime(); known && now.Unix() < link.Hive.Offer.ExpiresAt {
		// This is an explicit retry. The same tuple and proof can only recover
		// the already admitted offer or reach a receiver that missed it.
		return s.postHiveOffer(ctx, link)
	}
	return nil, &core.Error{
		Code: "E_LINK_RECEIPT", Msg: "the offer expired before a receipt could be confirmed",
		Hint: "check dibs link list on the receiving board, then retry this generation or revoke it and propose a fresh one",
	}
}

func (s linkService) postHiveOffer(ctx context.Context, link core.BoardLink) (core.Result, error) {
	wire, _ := json.Marshal(link.Hive.Offer)
	receipt, err := s.callHivePeer(ctx, link, http.MethodPost, boardlink.HiveOfferPath, wire)
	if err != nil {
		return nil, &core.Error{
			Code: "E_LINK_PENDING", Msg: "local proposal recorded, peer result unknown: " + err.Error(),
			Hint: "check the receiver and retry the original generation with dibs link retry-hive " + link.ID,
		}
	}
	if receipt.ReceiptSerial == 0 {
		return core.Result{
			"id": link.ID, "state": "pending",
			"hint": "accept it on the receiving board with dibs link accept-hive, then run dibs link retry-hive " + link.ID,
		}, nil
	}
	return s.confirmHiveLink(ctx, link, receipt)
}

func (s linkService) callHivePeer(
	ctx context.Context, link core.BoardLink, method, route string, body []byte,
) (hiveLinkReceipt, error) {
	raw, err := s.identity.Request(ctx, link.Remote, link.PeerPin, link.ID, method, route, body)
	if err != nil {
		return hiveLinkReceipt{}, err
	}
	var receipt hiveLinkReceipt
	if json.Unmarshal(raw, &receipt) != nil || receipt.ID != link.ID {
		return hiveLinkReceipt{}, errors.New("peer did not return a receipt for this link generation")
	}
	return receipt, nil
}

func (s linkService) confirmHiveLink(
	ctx context.Context, link core.BoardLink, receipt hiveLinkReceipt,
) (core.Result, error) {
	hive := *link.Hive
	hive.ReceiptSerial, link.Hive = receipt.ReceiptSerial, &hive
	res, err := s.eng.WriteBoardLink(ctx, core.OpHiveLinkConfirm, link)
	if err == nil {
		s.eng.SignalLinkWork()
	}
	return res, err
}

func hiveLinkAdvertError() *core.Error {
	return &core.Error{
		Code: "E_LINK_ADVERT", Msg: "the boards do not have matching fresh dibs-link adverts in this hive",
		Hint: "compare dibs link fingerprint and dibs link discover on both boards and refresh the Supgang adverts",
	}
}

func hiveLinkRouteError(err error) *core.Error {
	return &core.Error{
		Code: "E_LINK_ROUTE", Msg: "could not reach the advertised link key over the selected route: " + err.Error(),
		Hint: "check dibs link fingerprint and --via on the selected route, including supgang forward and expose",
	}
}
