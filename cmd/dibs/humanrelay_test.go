// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/engine"
	"github.com/agenxy/dibs/internal/humanask"
	"github.com/agenxy/dibs/internal/humankey"
)

func TestRelayHandlerReportsPostingAndFailureWithoutAnswering(t *testing.T) {
	dir := cliIPCProfile(t)
	t.Setenv("DIBS_DIR", dir)
	var receipts []map[string]any
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/human/delivery", func(w http.ResponseWriter, r *http.Request) {
		var receipt map[string]any
		if err := json.NewDecoder(r.Body).Decode(&receipt); err != nil {
			t.Error(err)
		}
		receipts = append(receipts, receipt)
		_ = json.NewEncoder(w).Encode(map[string]bool{"ok": true})
	})
	srv := newLocalTestServer(t, dir, mux)
	defer srv.Close()
	r := newRelay(srv.URL, relayState{Key: "relay-fixture", Node: "board-fixture"}, &fakeSigner{},
		func(m humanask.Message) (humanask.Answer, error) {
			m.Receipt("posted")
			return humanask.Answer{}, errors.New("fixture prompt failed")
		})
	r.handle(engine.HumanNotice{Serial: 7, Type: "question", From: "sender"})
	if len(receipts) != 2 || receipts[0]["state"] != "posted" || receipts[1]["state"] != "failed" ||
		receipts[1]["error"] != "fixture prompt failed" {
		t.Fatalf("handler receipts: %v", receipts)
	}
}

func TestRelayPresenterRetainsPriority(t *testing.T) {
	r := newRelay("http://127.0.0.1:1", relayState{Node: "priority"}, &fakeSigner{},
		func(m humanask.Message) (humanask.Answer, error) {
			if m.Type != "notify" || m.Priority != "urgent" {
				t.Errorf("relay presenter lost alert priority: %+v", m)
			}
			return humanask.Answer{}, nil
		})
	r.handle(engine.HumanNotice{Serial: 7, Type: "notify", Priority: "urgent", From: "sender"})
}

func TestRelayPresenterRetainsRecordedDeadline(t *testing.T) {
	deadline := time.Now().Add(time.Hour)
	r := newRelay("http://127.0.0.1:1", relayState{Node: "deadline"}, &fakeSigner{},
		func(m humanask.Message) (humanask.Answer, error) {
			if !m.Deadline.Equal(deadline) {
				t.Errorf("relay lost request deadline: %v", m.Deadline)
			}
			return humanask.Answer{}, nil
		})
	r.handle(engine.HumanNotice{Serial: 7, Type: "request", From: "sender", Deadline: deadline})
}

// fakeSigner records what it was asked to sign and why, and needs no finger.
type fakeSigner struct {
	mu      sync.Mutex
	signed  []string
	reasons []string
}

func (f *fakeSigner) Create() (string, error) { return "pub", nil }

func (f *fakeSigner) Sign(msg []byte, reason string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.signed = append(f.signed, string(msg))
	f.reasons = append(f.reasons, reason)
	return "sig", nil
}

// fakeBoard answers the relay's challenge and records its answers.
type fakeBoard struct {
	node    string
	mu      sync.Mutex
	answers []map[string]any
}

func (b *fakeBoard) serve(t *testing.T) *localTestServer {
	t.Helper()
	dir := cliIPCProfile(t)
	t.Setenv("DIBS_DIR", dir)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/human/challenge", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"nonce": "n1", "node": b.node})
	})
	mux.HandleFunc("POST /api/human/answer", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		b.mu.Lock()
		b.answers = append(b.answers, body)
		b.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]bool{"ok": true})
	})
	return newLocalTestServer(t, dir, mux)
}

func answerWith(a humanask.Answer) func(humanask.Message) (humanask.Answer, error) {
	return func(humanask.Message) (humanask.Answer, error) { return a, nil }
}

// Approving a grant from this Mac costs a finger on THAT approval, with a
// reason naming the effect; an ordinary answer rides the session.
func TestTheRelaySignsApprovalsThatGrantSomething(t *testing.T) {
	board := &fakeBoard{node: "node-a"}
	srv := board.serve(t)
	defer srv.Close()
	key := &fakeSigner{}
	st := relayState{Key: "k1", Node: "node-a"}

	r := newRelay(srv.URL, st, key, answerWith(humanask.Answer{Disposition: "approve"}))
	r.handle(engine.HumanNotice{Serial: 7, Type: "request", From: "climber", Grant: "coordinator"})
	if len(key.signed) != 1 || key.signed[0] != string(humankey.AnswerMessage("node-a", 7, "approve", "n1")) {
		t.Fatalf("signed %q, want the approval of 7", key.signed)
	}
	if !strings.Contains(key.reasons[0], "make climber coordinator") {
		t.Errorf("the Touch ID sheet reads %q, which does not say what approving does", key.reasons[0])
	}
	if board.answers[0]["signature"] != "sig" || board.answers[0]["nonce"] != "n1" {
		t.Errorf("the approval went without its signature: %v", board.answers[0])
	}

	r = newRelay(srv.URL, st, key, answerWith(humanask.Answer{Disposition: "answer", Body: "yes"}))
	r.handle(engine.HumanNotice{Serial: 8, Type: "question", From: "asker"})
	if len(key.signed) != 1 {
		t.Errorf("an ordinary answer asked for a finger: %q", key.signed)
	}
	if len(board.answers) != 2 || board.answers[1]["body"] != "yes" {
		t.Errorf("the answer did not reach the board: %v", board.answers)
	}

	// Dismissed is not an answer, and nothing is sent.
	r = newRelay(srv.URL, st, key, answerWith(humanask.Answer{}))
	r.handle(engine.HumanNotice{Serial: 9, Type: "question", From: "asker"})
	if len(board.answers) != 2 {
		t.Errorf("a dismissed question sent an answer: %v", board.answers[len(board.answers)-1])
	}
}

// A different board behind the same address is not the one this key
// enrolled with, and the relay will not sign for it.
func TestTheRelayWillNotSignForAnotherBoard(t *testing.T) {
	board := &fakeBoard{node: "impostor"}
	srv := board.serve(t)
	defer srv.Close()
	key := &fakeSigner{}
	r := newRelay(srv.URL, relayState{Key: "k1", Node: "node-a"}, key,
		answerWith(humanask.Answer{Disposition: "approve"}))
	r.handle(engine.HumanNotice{Serial: 7, Type: "request", From: "climber", Grant: "coordinator"})
	if len(key.signed) != 0 {
		t.Errorf("the relay signed for a board it did not enrol with: %q", key.signed)
	}
	if len(board.answers) != 0 {
		t.Errorf("an answer went to the impostor: %v", board.answers)
	}
}

func TestRelayNeverResendsAnOrdinaryAnswerToAnotherNode(t *testing.T) {
	r := newRelay("https://relay-fixture.invalid", relayState{Key: "fixture-key", Node: "original"}, nil, nil)
	r.session, r.retry = "fixture-session", time.Millisecond
	var posts, checks int
	r.client = &http.Client{Transport: guestRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Path {
		case "/api/human/answer":
			posts++
			return nil, io.ErrUnexpectedEOF
		case "/api/human/challenge":
			checks++
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(`{"node":"different","nonce":"fixture"}`)),
			}, nil
		default:
			t.Fatalf("unexpected request path %s", req.URL.Path)
			return nil, nil
		}
	})}
	notice := engine.HumanNotice{Serial: 8, Deadline: time.Now().Add(time.Second)}
	if r.sendAnswer(notice, humanask.Answer{Disposition: "answer"}) || posts != 1 || checks != 1 {
		t.Fatalf("relay did not stop at the different node: answer posts=%d, node checks=%d", posts, checks)
	}
}

func TestRelayAnswerDoesNotSendAfterDeadlineOrShutdown(t *testing.T) {
	r := newRelay("https://relay-fixture.invalid", relayState{Key: "fixture-key", Node: "original"}, nil, nil)
	r.client = &http.Client{Transport: guestRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		t.Errorf("relay tried %s after its deadline or shutdown", req.URL.Path)
		return nil, io.ErrUnexpectedEOF
	})}
	answer := humanask.Answer{Disposition: "answer"}
	if r.sendAnswer(engine.HumanNotice{Serial: 9, Deadline: time.Now().Add(-time.Second)}, answer) {
		t.Fatal("expired answer was reported settled")
	}
	ctx, cancel := context.WithCancel(t.Context())
	r.ctx = ctx
	cancel()
	if r.sendAnswer(engine.HumanNotice{Serial: 10, Deadline: time.Now().Add(time.Second)}, answer) {
		t.Fatal("answer after relay shutdown was reported settled")
	}
}

func TestTheRelaySignsMergeApprovalWithItsActualDirection(t *testing.T) {
	board := &fakeBoard{node: "node-a"}
	srv := board.serve(t)
	defer srv.Close()
	key := &fakeSigner{}
	var shown humanask.Message
	ask := func(m humanask.Message) (humanask.Answer, error) {
		shown = m
		return humanask.Answer{Disposition: "approve"}, nil
	}
	r := newRelay(srv.URL, relayState{Key: "k1", Node: "node-a"}, key, ask)
	r.handle(engine.HumanNotice{
		Serial: 17, Type: "request", From: "requester",
		Merge: &core.MergeRequest{From: "fork", Into: "survivor", Fence: "opaque"},
	})
	if shown.Merge == nil || shown.Merge.From != "fork" || shown.Merge.Into != "survivor" {
		t.Fatal("relay dropped the typed effect before presenting it")
	}
	if len(key.signed) != 1 || key.signed[0] != string(humankey.AnswerMessage("node-a", 17, "approve", "n1")) {
		t.Fatal("merge approval lacked a fresh bound signature")
	}
	if !strings.Contains(key.reasons[0], "merge fork into survivor") {
		t.Fatal("signature prompt omitted actual effect")
	}
	if len(board.answers) != 1 || board.answers[0]["signature"] != "sig" {
		t.Fatal("signed answer did not reach board")
	}
}
