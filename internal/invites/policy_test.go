// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package invites

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/boardconfig"
	"github.com/agenxy/dibs/internal/core"
)

func TestInvitationIssuancePolicyDoesNotNarrowHumanOrGrantLocalStaffImplicitly(t *testing.T) {
	for _, tc := range []struct {
		who                      string
		human, coordinator, want bool
	}{
		{"any", false, false, true},
		{"coordinator", false, false, false},
		{"coordinator", false, true, true},
		{"human", false, true, false},
		{"human", true, false, true},
	} {
		s := &Service{URL: "https://board.example.com", Policy: boardconfig.InvitesConfig{Who: tc.who}}
		_, ttl, err := s.mintPolicy(Issuance{By: "issuer", Human: tc.human}, tc.coordinator, 0)
		if (err == nil) != tc.want {
			t.Fatalf("%+v: %v", tc, err)
		}
		if err == nil && ttl != 7*24*time.Hour {
			t.Fatalf("default ttl: %v", ttl)
		}
	}
	s := &Service{URL: "https://board.example.com", Policy: boardconfig.InvitesConfig{MaxTTLS: 3600}}
	_, ttl, err := s.mintPolicy(Issuance{By: "issuer"}, false, 0)
	if err != nil || ttl != time.Hour {
		t.Fatalf("lower policy default: %v %v", ttl, err)
	}
	if _, _, err := s.mintPolicy(Issuance{By: "issuer"}, false, 3601); err == nil {
		t.Fatal("agent exceeded policy ttl")
	}
	if _, _, err := s.mintPolicy(Issuance{Human: true}, false, 30*24*3600); err != nil {
		t.Fatal("human limited by agent policy:", err)
	}
}

// A LAN or tailnet hub has no public listener, and an agent asking it for an
// invite was told only how to open one to the internet (Agenxy/dibs#758). A
// machine the operator runs on the same network joins rather than being
// invited, so the refusal has to name that route too.
func TestInviteRefusalWithoutPublicListenerNamesTheJoinRoute(t *testing.T) {
	_, _, err := (&Service{}).mintPolicy(Issuance{By: "issuer"}, false, 0)
	var e *core.Error
	if !errors.As(err, &e) || e.Code != "E_INVITE_POLICY" {
		t.Fatalf("want E_INVITE_POLICY, got %v", err)
	}
	if !strings.Contains(e.Hint, "dibs mcp-config --board") {
		t.Fatalf("refusal hint does not name the join route: %q", e.Hint)
	}
}
