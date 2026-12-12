// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/boardconfig"
	"github.com/agenxy/dibs/internal/boardlink"
	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/supgang"
)

type hiveFixtureBoard struct {
	service linkService
	server  *httptest.Server
}

func newHiveFixtureBoard(t *testing.T, cfg boardconfig.LinkConfig) hiveFixtureBoard {
	t.Helper()
	eng, _ := testEngine(t)
	cfg.Addr = "127.0.0.1:4780"
	s, err := newLinkService(eng, cfg, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.servePeer(w, r)
	}))
	server.TLS = s.identity.ListenerTLS()
	server.StartTLS()
	t.Cleanup(server.Close)
	return hiveFixtureBoard{service: s, server: server}
}

func installHiveFixtureRosters(t *testing.T, a, b hiveFixtureBoard, hiveID, aNode, bNode string, allow bool) {
	t.Helper()
	connected := false
	local := true
	localA := supgang.Peer{
		NodeID: aNode, Status: "running", Connected: &local, Generation: 1, Sequence: 23,
		Services:  []supgang.Service{{Name: supgang.LinkServiceName, Port: 4780, KeyPin: a.service.identity.Pin}},
		ExpiresAt: time.Now().Add(time.Hour).Unix(),
	}
	localB := localA
	localB.NodeID, localB.Generation, localB.Sequence = bNode, 2, 31
	localB.Services = []supgang.Service{{Name: supgang.LinkServiceName, Port: 4780, KeyPin: b.service.identity.Pin}}
	aPeer, bPeer := localA, localB
	aPeer.Status, aPeer.Connected = "fresh", &connected
	bPeer.Status, bPeer.Connected = "fresh", &connected
	if !allow {
		aPeer.Status = "revoked"
	}
	a.service.hive.load = func(context.Context) (hiveRoster, error) {
		return hiveRoster{hiveID: hiveID, local: localA, peers: []supgang.Peer{bPeer}, observed: time.Now()}, nil
	}
	b.service.hive.load = func(context.Context) (hiveRoster, error) {
		return hiveRoster{hiveID: hiveID, local: localB, peers: []supgang.Peer{aPeer}, observed: time.Now()}, nil
	}
}

func hiveAdmin(t *testing.T, s linkService, input linkAdminInput) (int, core.Result) {
	t.Helper()
	raw, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	s.admin(rec, httptest.NewRequest(http.MethodPost, "/api/admin/links", strings.NewReader(string(raw))))
	var result core.Result
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatalf("admin %s returned invalid JSON: %v", input.Action, err)
	}
	return rec.Code, result
}

func TestHiveLinkManualConsentAndReceiptRecoveryThroughTLS(t *testing.T) {
	ctx := t.Context()
	a, b := newHiveFixtureBoard(t, boardconfig.LinkConfig{}), newHiveFixtureBoard(t, boardconfig.LinkConfig{})
	hiveID, aNode, bNode := strings.Repeat("f", 64), strings.Repeat("a", 64), strings.Repeat("b", 64)
	installHiveFixtureRosters(t, a, b, hiveID, aNode, bNode, true)
	bAddr, aAddr := b.server.Listener.Addr().String(), a.server.Listener.Addr().String()
	status, opened := hiveAdmin(t, a.service, linkAdminInput{Action: "propose", Node: bNode, Alias: "beta", Peer: bAddr})
	id, _ := opened["id"].(string)
	if status != http.StatusOK || opened["state"] != "pending" || id == "" {
		t.Fatalf("proposal should await B's decision, got %d %v", status, opened)
	}
	if _, err := a.service.identity.Request(ctx, bAddr, b.service.identity.Pin, id, http.MethodGet, boardlink.DirectoryPath, nil); err == nil {
		t.Fatal("pending proposal gave the peer directory authority")
	}
	acceptedInput := linkAdminInput{Action: "accept-hive", ID: id, Alias: "alpha", Peer: aAddr}
	recent := b.service.hive.load
	b.service.hive.load = func(ctx context.Context) (hiveRoster, error) {
		view, err := recent(ctx)
		// The certificates and route still work, and the records have not
		// expired. Only the age of the observation should refuse acceptance.
		view.observed = view.observed.Add(-time.Minute)
		return view, err
	}
	status, stale := hiveAdmin(t, b.service, acceptedInput)
	record, err := b.service.eng.HiveLink(ctx, id)
	if status != http.StatusBadRequest || stale["code"] != "E_LINK_CREDENTIAL" || err != nil || record.Ready {
		t.Fatalf("the daemon boundary accepted a stale observation: %d %v %v", status, stale, err)
	}
	b.service.hive.load = recent
	status, accepted := hiveAdmin(t, b.service, acceptedInput)
	if status != http.StatusOK || accepted["state"] != "active" {
		t.Fatalf("receiver acceptance returned %d: %v", status, accepted)
	}
	// A never saw the response from B's local command. It finds the receipt
	// with its existing pin even when there is no new roster available.
	offline := func(context.Context) (hiveRoster, error) { return hiveRoster{}, liveHiveHint() }
	a.service.hive.load, b.service.hive.load = offline, offline
	retryInput := linkAdminInput{Action: "retry-hive", ID: id}
	status, confirmed := hiveAdmin(t, a.service, retryInput)
	if status != http.StatusOK || confirmed["state"] != "active" {
		t.Fatalf("sender receipt recovery returned %d: %v", status, confirmed)
	}
	one, errA := a.service.eng.HiveLink(ctx, id)
	two, errB := b.service.eng.HiveLink(ctx, id)
	if errA != nil || errB != nil || one.Hive.ReceiptSerial == 0 || one.Hive.ReceiptSerial != two.Hive.ReceiptSerial ||
		two.Hive.AcceptedBy != core.HiveLinkLocalAdmin || two.Hive.PolicyDigest != "" || two.Hive.Evidence.PeerSequence != 23 {
		t.Fatalf("incorrect durable decisions: %+v %v / %+v %v", one.Hive, errA, two.Hive, errB)
	}
	if _, err := a.service.identity.Request(ctx, bAddr, b.service.identity.Pin, id, http.MethodGet, boardlink.DirectoryPath, nil); err != nil {
		t.Fatalf("accepted link cannot read exported directory: %v", err)
	}
	status, again := hiveAdmin(t, a.service, retryInput)
	audit, _ := again["hive"].(map[string]any)
	if status != http.StatusOK || audit["receipt_serial"] != float64(one.Hive.ReceiptSerial) {
		t.Fatalf("retry did not preserve acceptance receipt: %d %v", status, again)
	}
	installHiveFixtureRosters(t, a, b, hiveID, aNode, bNode, true)
	if status, result := hiveAdmin(t, b.service, linkAdminInput{Action: "revoke", Alias: "alpha"}); status != http.StatusOK {
		t.Fatalf("revoke returned %d: %v", status, result)
	}
	if _, err := a.service.postHiveOffer(ctx, one); err == nil {
		t.Fatal("replay revived the receiver's revoked link")
	}
}

func TestHiveLinkPolicyUsesReceiversLiveHiveAndRoute(t *testing.T) {
	for _, name := range []string{"policy accepts", "wrong hive remains pending", "wrong route remains pending", "revoked peer rejected"} {
		t.Run(name, func(t *testing.T) {
			a := newHiveFixtureBoard(t, boardconfig.LinkConfig{})
			hiveID, aNode, bNode := strings.Repeat("f", 64), strings.Repeat("a", 64), strings.Repeat("b", 64)
			cfg := boardconfig.LinkConfig{
				AcceptFromHive: hiveID,
				AcceptPeers: map[string]boardconfig.LinkPeerRule{
					aNode: {Alias: "alpha", Via: a.server.Listener.Addr().String()},
				},
			}
			if name == "wrong hive remains pending" {
				cfg.AcceptFromHive = strings.Repeat("e", 64)
			}
			if name == "wrong route remains pending" {
				plain := httptest.NewServer(http.NotFoundHandler())
				t.Cleanup(plain.Close)
				cfg.AcceptPeers[aNode] = boardconfig.LinkPeerRule{Alias: "alpha", Via: plain.Listener.Addr().String()}
			}
			b := newHiveFixtureBoard(t, cfg)
			installHiveFixtureRosters(t, a, b, hiveID, aNode, bNode, name != "revoked peer rejected")
			input := linkAdminInput{Action: "propose", Node: bNode, Alias: "beta", Peer: b.server.Listener.Addr().String()}
			status, opened := hiveAdmin(t, a.service, input)
			if name == "revoked peer rejected" {
				if status == http.StatusOK {
					t.Fatalf("revoked source received a result: %v", opened)
				}
				if links, err := b.service.eng.BoardLinks(t.Context()); err != nil || len(links["links"].([]core.Result)) != 0 {
					t.Fatalf("revoked source created B's record: %v %v", links, err)
				}
				return
			}
			id, _ := opened["id"].(string)
			want := "active"
			if strings.HasSuffix(name, "remains pending") {
				want = "pending"
			}
			if status != http.StatusOK || opened["state"] != want || id == "" {
				t.Fatalf("wanted %s, got %d %v", want, status, opened)
			}
			record, err := b.service.eng.HiveLink(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			if want == "active" && (!record.Ready || record.Hive.AcceptedBy != core.HiveLinkPolicy ||
				len(record.Hive.PolicyDigest) != 64 || record.Hive.Evidence.HiveID != hiveID) {
				t.Fatalf("receiver lost its policy evidence: %+v", record.Hive)
			}
			if want == "pending" && (record.Ready || record.Hive.PolicyDigest != "") {
				t.Fatalf("policy activated with insufficient evidence: %+v", record.Hive)
			}
		})
	}
}

func TestStandaloneLinkEnrollmentNeverConsultsSupgang(t *testing.T) {
	a := newHiveFixtureBoard(t, boardconfig.LinkConfig{})
	b := newHiveFixtureBoard(t, boardconfig.LinkConfig{})
	var calls atomic.Int32
	unavailable := func(context.Context) (hiveRoster, error) {
		calls.Add(1)
		return hiveRoster{}, liveHiveHint()
	}
	a.service.hive.load, b.service.hive.load = unavailable, unavailable
	a.service.cfg.Advertise = a.server.Listener.Addr().String()
	result, err := a.service.invite(t.Context(), linkAdminInput{
		Alias: "beta", Peer: b.server.Listener.Addr().String(),
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	accepted, err := b.service.accept(t.Context(), linkAdminInput{Code: result["code"].(string), Alias: "alpha"})
	if err != nil || accepted["state"] != "active" || calls.Load() != 0 {
		t.Fatalf("standalone accept returned %v with %v after %d Supgang reads", accepted, err, calls.Load())
	}
}
