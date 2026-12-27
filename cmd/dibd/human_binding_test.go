// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/engine"
	"github.com/agenxy/dibs/internal/ledger"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/paths"
	"github.com/agenxy/dibs/internal/procexec"
)

func TestBindHumanThroughStoppedDaemonCommand(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("fixture requires private directory enforcement")
	}
	home, dir := privateDaemonFixtureDir(t), privateDaemonFixtureDir(t)
	selected, other, ask := humanBindingJournal(t, dir)
	preview := runHumanBindingPreview(t, home, dir, selected)
	cut := preview["cut"].(string)
	before := fixtureBoardBytes(t, dir)

	release, err := paths.LockBoardDirectory(dir)
	if err != nil {
		t.Fatal(err)
	}
	out, refused := runHumanBindingDaemon(t, home, dir, "-bind-human", selected, "-human-binding-cut", cut)
	release()
	if refused == nil || !strings.Contains(out, "stop dibd and its supervisor") {
		t.Fatalf("binding did not refuse the serving lock: %v, %s", refused, out)
	}
	for _, control := range []struct{ id, cut string }{{selected, strings.Repeat("0", 64)}, {other, cut}} {
		out, err := runHumanBindingDaemon(t, home, dir, "-bind-human", control.id, "-human-binding-cut", control.cut)
		if err == nil || !strings.Contains(out, "binding refused") {
			t.Fatalf("unconfirmed binding accepted: %v, %s", err, out)
		}
	}
	if !maps.Equal(before, fixtureBoardBytes(t, dir)) {
		t.Fatal("a refused binding changed the board")
	}
	checkPreBindingReader(t, home, dir, "")
	out, err = runHumanBindingDaemon(t, home, dir, "-bind-human", selected, "-human-binding-cut", cut)
	if err != nil || !strings.Contains(out, `"ok":true`) {
		t.Fatalf("binding failed: %v, %s", err, out)
	}
	// The request is the old board cut. The stopped writer fences the opening, then binds.
	bindingSerial := ask + 2
	assertReplayedHumanBinding(t, dir, selected, ask)
	assertStoppedBindingOpening(t, dir, selected, bindingSerial)
	checkPreBindingReader(t, home, dir, core.FeatureSeatHold)
	compactProtectedFixture(t, dir)
	assertReplayedHumanBinding(t, dir, selected, ask)
	assertStoppedBindingOpening(t, dir, selected, bindingSerial)
	checkPreBindingReader(t, home, dir, core.FeatureBoardHumanBind)
}

func TestBindHumanRefusesConflictingOpenRequests(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("fixture requires private directory enforcement")
	}
	home, dir := privateDaemonFixtureDir(t), privateDaemonFixtureDir(t)
	selected, other, _ := humanBindingJournal(t, dir)
	replayHumanFixture(t, dir, false, func(s *core.State, log *ledger.Ledger) {
		appendHumanFixture(t, s, log, &core.Op{
			Kind: core.OpSendMessage, Token: "sender-fixture", To: other, MsgType: core.MsgRequest, Body: "open request",
		})
	})
	preview := runHumanBindingPreview(t, home, dir, selected)
	if preview["conflicting_row"] != other || preview["conflicting_open_asks"] != float64(1) {
		t.Fatalf("preview omitted the conflicting open mail: %v", preview)
	}
	before := fixtureBoardBytes(t, dir)
	out, err := runHumanBindingDaemon(t, home, dir, "-bind-human", selected, "-human-binding-cut", preview["cut"].(string))
	if err == nil || !strings.Contains(out, "resolve or withdraw") {
		t.Fatalf("binding did not refuse the open request: %v, %s", err, out)
	}
	if !maps.Equal(before, fixtureBoardBytes(t, dir)) {
		t.Fatal("conflicting request refusal changed the board")
	}
}

func humanBindingJournal(t *testing.T, dir string) (selected, other string, ask uint64) {
	t.Helper()
	return seedHumanBindingJournal(t, dir, "human:former-account-fixture", engine.LegacyServingHumanNonce())
}

func seedHumanBindingJournal(t *testing.T, dir, selectedNonce, otherNonce string) (selected, other string, ask uint64) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "node_id"), []byte("fixture-binding-board"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.LoadOrCreateKey(filepath.Join(dir, "key")); err != nil {
		t.Fatal(err)
	}
	replayHumanFixture(t, dir, false, func(s *core.State, log *ledger.Ledger) {
		register := func(name, nonce, token string) string {
			t.Helper()
			r := appendHumanFixture(t, s, log, &core.Op{
				Kind: core.OpRegister, Name: name, Nonce: nonce, NewToken: token, AgentKind: core.KindPersistent,
			})
			return r["agent_id"].(string)
		}
		selected = register("old-operator", selectedNonce, "old-operator-fixture")
		other = register("current-operator", otherNonce, "other-operator-fixture")
		register("sender", "sender-key", "sender-fixture")
		r := appendHumanFixture(t, s, log, &core.Op{
			Kind: core.OpSendMessage, Token: "sender-fixture", To: selected, MsgType: core.MsgRequest,
			Body: "an open request on the selected mailbox",
		})
		ask = r["msg_serial"].(uint64)
	})
	return selected, other, ask
}

func appendHumanFixture(t *testing.T, s *core.State, log *ledger.Ledger, op *core.Op) core.Result {
	t.Helper()
	now := time.Now()
	r, _, err := s.Apply(op, now)
	if err != nil {
		t.Fatalf("record fixture: %v", err)
	}
	if err := log.Append(s.Serial, now, op); err != nil {
		t.Fatal(err)
	}
	return r
}

func replayHumanFixture(t *testing.T, dir string, readOnly bool, use func(*core.State, *ledger.Ledger)) {
	t.Helper()
	node, err := os.ReadFile(filepath.Join(dir, "node_id"))
	if err != nil {
		t.Fatal(err)
	}
	box, err := ledger.LoadKey(filepath.Join(dir, "key"))
	if err != nil {
		t.Fatal(err)
	}
	open := ledger.Open
	if readOnly {
		open = ledger.OpenReadOnly
	}
	log, err := open(filepath.Join(dir, "ledger.jsonl"), string(node), box)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = log.Close() }()
	st := core.NewState(string(node), core.DefaultLimits())
	if _, err := log.Replay(st); err != nil {
		t.Fatal(err)
	}
	use(st, log)
}

func assertStoppedBindingOpening(t *testing.T, dir, selected string, serial uint64) {
	t.Helper()
	replayHumanFixture(t, dir, true, func(s *core.State, _ *ledger.Ledger) {
		if !slices.Contains(s.RequiredFeatures, core.FeatureSeatHold) {
			t.Fatal("the stopped writer did not fence readers before binding")
		}
		hold := s.Agents[selected].SeatHold
		if hold == nil || hold.Method != "operator_binding" || hold.Generation != 1 || hold.Serial != serial {
			t.Fatalf("stopped operator binding did not record its seat opening at serial %d: %+v", serial, hold)
		}
	})
}

func assertReplayedHumanBinding(t *testing.T, dir, selected string, ask uint64) {
	t.Helper()
	replayHumanFixture(t, dir, true, func(s *core.State, _ *ledger.Ledger) {
		row, msg := s.BoundHuman(), s.Messages[ask]
		if row == nil || row.ID != selected {
			t.Fatalf("replay did not bind the original operator %q", selected)
		}
		if msg == nil {
			t.Fatalf("replay lost request %d", ask)
		}
		if msg.To != selected || msg.Terminal() {
			t.Fatalf("request %d replayed to %q in state %q, want open on %q", ask, msg.To, msg.State, selected)
		}
		assertFixtureBindingRows(t, s, selected)
		if s.AgentByToken("old-operator-fixture") != nil || s.Nonces[s.HumanBinding.Nonce] != selected {
			t.Fatal("replay did not replace the operator's credential")
		}
	})
}

func assertFixtureBindingRows(t *testing.T, s *core.State, selected string) {
	t.Helper()
	expected := map[string]bool{selected: true, "current-operator": true, "sender": true}
	for id := range expected {
		if s.Agents[id] == nil {
			t.Fatalf("replay lost existing row %q", id)
		}
	}
	for id := range s.Agents {
		// A serving daemon may create its own reporting mailbox at startup.
		if !expected[id] && id != s.Nonces[core.DibsNonce] {
			t.Fatalf("daemon created an unexpected row %q", id)
		}
	}
}

func runHumanBindingPreview(t *testing.T, home, dir, row string) core.Result {
	t.Helper()
	out, err := runHumanBindingDaemon(t, home, dir, "-preview-human-binding", row)
	if err != nil {
		t.Fatalf("preview failed: %v, %s", err, out)
	}
	var preview core.Result
	if err := json.NewDecoder(strings.NewReader(out)).Decode(&preview); err != nil {
		t.Fatalf("decode preview: %v", err)
	}
	return preview
}

func runHumanBindingDaemon(t *testing.T, home, dir string, args ...string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := humanBindingFixtureCommand(ctx, os.Args[0], home, dir, args...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func humanBindingFixtureCommand(ctx context.Context, image, home, dir string, args ...string) *exec.Cmd {
	cmd := procexec.Command(ctx, image, "-test.run=^TestProtectedStartupUsesDaemonEntryPoint$")
	args = append([]string{"dibd", "-dir", dir}, args...)
	cmd.Env = append(nativeProbeEnv(home, "", ""), "DIBS_TEST_INCIDENT_DAEMON=1",
		"DIBS_TEST_INCIDENT_ARGS="+strings.Join(args, "\n"), "GORACE=atexit_sleep_ms=0")
	return cmd
}

func checkPreBindingReader(t *testing.T, home, dir, refusal string) {
	t.Helper()
	reader := os.Getenv("DIBS_TEST_PRE_HUMAN_BINDING_READER")
	if reader != "" {
		checkPreviousBoardReader(t, reader, home, dir, refusal)
	}
}

func checkPreviousBoardReader(t *testing.T, reader, home, dir, refusal string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := procexec.Command(ctx, reader, "-dir", dir, "-check")
	cmd.Env = nativeProbeEnv(home, "", "")
	out, err := cmd.CombinedOutput()
	if refusal == "" && err != nil || refusal != "" && (err == nil || !strings.Contains(string(out), refusal)) {
		t.Fatal(fmt.Errorf("older reader with expected refusal %q: %w: %s", refusal, err, out))
	}
}
