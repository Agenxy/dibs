// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/supgang"
)

func fakeLinkSupgang(response string) int {
	if !slices.Equal(os.Args[1:], []string{"--json", "peers"}) {
		fmt.Fprintln(os.Stderr, "expected supgang --json peers")
		return 3
	}
	fmt.Println(response)
	return 0
}

func TestLinkDiscoveryReadsOptionalSupgangThroughAdmin(t *testing.T) {
	before := supgang.Command
	t.Cleanup(func() { supgang.Command = before })
	supgang.Command = os.Args[0]
	future := time.Now().Add(time.Hour).Unix()
	pin := strings.Repeat("c", 64)
	fresh := supgang.Peer{
		NodeID: strings.Repeat("b", 64), Name: "Same name", Status: "fresh", ExpiresAt: future,
		Candidates: []supgang.Candidate{{Address: "192.0.2.10:44330"}, {Address: "[2001:db8::15]:44330"}},
		Services: []supgang.Service{
			{Name: supgang.ServiceName, Port: 4779, KeyPin: strings.Repeat("a", 64)},
			{Name: supgang.LinkServiceName, Port: 4780, KeyPin: pin},
		},
	}
	other := fresh
	other.NodeID = strings.Repeat("d", 64)
	other.Services = slices.Clone(fresh.Services)
	other.Services[1].KeyPin = "invalid"
	stale := fresh
	stale.NodeID, stale.ExpiresAt = strings.Repeat("e", 64), 1
	revoked := fresh
	revoked.NodeID, revoked.Status = strings.Repeat("f", 64), "revoked"
	duplicate := fresh
	duplicate.NodeID, duplicate.Services = strings.Repeat("1", 64), append(slices.Clone(fresh.Services), fresh.Services[1])

	service := linkService{}
	type roster struct {
		Schema string         `json:"schema"`
		Status string         `json:"status"`
		This   supgang.Peer   `json:"this_computer"`
		Peers  []supgang.Peer `json:"peers"`
	}
	live := true
	source := roster{
		Schema: "supgang.peers/v6", Status: "ok",
		This:  supgang.Peer{NodeID: strings.Repeat("a", 64), Status: "running", Connected: &live, ExpiresAt: future},
		Peers: []supgang.Peer{fresh, other, stale, revoked, duplicate},
	}
	discover := func() *httptest.ResponseRecorder {
		t.Helper()
		payload, err := json.Marshal(source)
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("DIBS_TEST_LINK_SUPGANG_RESPONSE", string(payload))
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/admin/links", strings.NewReader(`{"action":"discover"}`))
		service.admin(rec, req)
		return rec
	}
	for _, online := range []bool{true, false} {
		if !online {
			source.This.Status, source.This.Connected = "offline", nil
		}
		rec := discover()
		var result struct {
			Candidates   []linkCandidate `json:"candidates"`
			LiveRoster   bool            `json:"live_roster"`
			Reachability string          `json:"reachability"`
		}
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &result) != nil || len(result.Candidates) != 1 {
			t.Fatalf("discovery returned %d: %s", rec.Code, rec.Body.String())
		}
		row := result.Candidates[0]
		if result.LiveRoster != online || result.Reachability != "unverified" || row.NodeID != fresh.NodeID ||
			row.KeyPin != pin || !slices.Equal(row.AdvertisedEndpoints, []string{"192.0.2.10:4780", "[2001:db8::15]:4780"}) {
			t.Fatalf("invalid discovery projection: %+v, row %+v", result, row)
		}
	}

	source.Schema = "supgang.peers/v5"
	rec := discover()
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "dibs link create") {
		t.Fatalf("old Supgang lost the standalone hint: %d %s", rec.Code, rec.Body.String())
	}
	supgang.Command = filepath.Join(t.TempDir(), "absent-supgang")
	rec = discover()
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "dibs link accept") {
		t.Fatalf("absent Supgang lost the standalone hint: %d %s", rec.Code, rec.Body.String())
	}
}
