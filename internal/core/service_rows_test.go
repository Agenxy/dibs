// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import "testing"

func TestServiceBoardExposesStaleGrantWithoutASendAndIsDetached(t *testing.T) {
	s, _ := serviceAdmissionFixture(t)
	board := s.Board()
	services, ok := board["services"].([]Result)
	if !ok || len(services) != 1 || services[0]["kind"] != KindService {
		t.Fatalf("service is not a distinct board row: %v", board["services"])
	}
	s.Agents["allowed"].CreatedSerial++ // a new incarnation is a derived-view input
	current := s.Board()["services"].([]Result)
	if len(current[0]["stale_recipients"].([]string)) != 1 {
		t.Fatal("board silently shows a stale recipient grant as usable")
	}
	if len(services[0]["stale_recipients"].([]string)) != 0 {
		t.Fatal("prior board changed behind its reader")
	}
	services[0]["recipients"].([]string)[0] = "tampered"
	if s.ServiceSenders["service-job"].Recipients[0] != "allowed" {
		t.Fatal("board exposed mutable authority")
	}
}
