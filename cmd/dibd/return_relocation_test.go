// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/agenxy/dibs/internal/hostidentity"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/machineid"
	"github.com/agenxy/dibs/internal/paths"
	"github.com/agenxy/dibs/internal/supgang"
)

func fakeRelocationSupgang(response string) int {
	if !slices.Equal(os.Args[1:], []string{"--json", "status"}) {
		fmt.Fprintln(os.Stderr, "expected supgang --json status")
		return 3
	}
	fmt.Println(response)
	return 0
}

func returningBoard(t *testing.T) (string, string, string) {
	return returningBoardIn(t, t.TempDir())
}

func returningBoardIn(t *testing.T, dir string) (string, string, string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	a, b := strings.Repeat("a", 64), strings.Repeat("b", 64)
	restore := machineid.SetForTest("synthetic-B")
	writeMachine(dir, machineid.Fingerprint())
	restore()
	t.Cleanup(machineid.SetForTest("synthetic-A"))
	if err := writeLines(filepath.Join(dir, departedFile), []string{a}); err != nil {
		t.Fatal(err)
	}
	supgang.RememberNodeID(dir, b)
	return dir, a, b
}

func localRelocationSupgang(t *testing.T, id string) {
	t.Helper()
	old := supgang.Command
	supgang.Command = os.Args[0]
	t.Cleanup(func() { supgang.Command = old })
	t.Setenv("DIBS_TEST_RELOCATION_SUPGANG_RESPONSE", fmt.Sprintf(
		`{"schema":"supgang.status/v4","status":"ok","node_id":%q,"name":"synthetic-local","service":"running"}`, id))
}

func TestReturningHostNeedsFreshLocalIdentityNotItsDepartedLabel(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("owner-private host binding is required")
	}
	dir, a, b := returningBoard(t)
	localRelocationSupgang(t, a)
	if _, err := checkRelocation(dir, true, boardNode); err != nil {
		t.Fatal(err)
	}
	if id, err := hostidentity.Bound(boardNode); err != nil || id != a {
		t.Fatalf("live proof did not install the destination authority: %q %v", id, err)
	}
	eng := engineNamed(t)
	identified, _ := identifyHost(eng, dir)
	if !identified || eng.HostID() != a {
		t.Fatalf("setup: own running Supgang did not identify A: identified=%v host=%q", identified, eng.HostID())
	}
	if err := checkHostIsNotDeparted(eng, dir); err != nil {
		t.Fatalf("freshly confirmed returning A was refused: %v", err)
	}
	if err := finishRelocation(dir, eng.HostID()); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(departedIDs(dir), a) || !slices.Contains(departedIDs(dir), b) {
		t.Fatalf("return must reclaim only local A and depart B: %v", departedIDs(dir))
	}
}

func TestRelocationDoesNotUseLiveProofWhenTheAuthorityIsUnreadable(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("owner-private host binding is required")
	}
	dir, a, _ := returningBoard(t)
	localRelocationSupgang(t, a)
	if err := hostidentity.Bind(boardNode, a, []string{dir}); err != nil {
		t.Fatal(err)
	}
	store := filepath.Join(paths.RunRegistryDir(), "machine-authority")
	files, err := filepath.Glob(filepath.Join(store, "*.json"))
	if err != nil || len(files) != 1 {
		t.Fatalf("fixture authority file is missing: %v", err)
	}
	if err := os.WriteFile(files[0], []byte("damaged fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := checkRelocation(dir, true, boardNode); err == nil || !strings.Contains(err.Error(), "move it aside") {
		t.Fatalf("damaged authority fell back to live Supgang: %v", err)
	}
	if pending, err := readPendingRelocation(dir); err != nil || pending != nil {
		t.Fatalf("unreadable authority changed the board: %v", err)
	}
}

func TestLiveRelocationLeavesBoardUntouchedWhenAuthorityCannotBeWritten(t *testing.T) {
	dir, a, b := returningBoard(t)
	localRelocationSupgang(t, a)
	store := filepath.Join(paths.RunRegistryDir(), "machine-authority")
	if err := os.MkdirAll(filepath.Join(store, ".lock"), 0o700); err != nil {
		t.Fatal(err)
	}
	nodePath := filepath.Join(dir, "node_id")
	if err := os.WriteFile(nodePath, []byte(boardNode), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, apply, err := prepareBoardStartup(dir, true); err == nil || apply != nil {
		t.Fatalf("live proof was allowed despite a failed authority publication: %v", err)
	}
	if pending, err := readPendingRelocation(dir); err != nil || pending != nil {
		t.Fatalf("unrecordable authority wrote a relocation intent: %v", err)
	}
	if got := supgang.RememberedNodeID(dir); got != b {
		t.Fatalf("failed preflight removed or changed the source host ID: %q", got)
	}
}

func TestRepeatedRelocationCannotUseCopiedIdentityWhenSupgangIsUnavailable(t *testing.T) {
	dir, a, _ := returningBoard(t)
	// Even a copied remembered file naming the returning machine is not proof
	// that this computer's own running address plane confirmed it now.
	supgang.RememberNodeID(dir, a)
	old := supgang.Command
	supgang.Command = filepath.Join(t.TempDir(), "no-supgang")
	t.Cleanup(func() { supgang.Command = old })
	if _, err := checkRelocation(dir, true, boardNode); err == nil {
		t.Fatal("repeated relocation accepted copied identity without fresh local Supgang")
	}
}

func TestRepeatedRelocationNeedsRunningNotCachedSupgangStatus(t *testing.T) {
	for _, service := range []string{"stopped", "unavailable", ""} {
		t.Run(service, func(t *testing.T) {
			dir, a, _ := returningBoard(t)
			localRelocationSupgang(t, a)
			t.Setenv("DIBS_TEST_RELOCATION_SUPGANG_RESPONSE", fmt.Sprintf(
				`{"schema":"supgang.status/v4","status":"ok","node_id":%q,"service":%q}`, a, service))
			if _, err := checkRelocation(dir, true, boardNode); err == nil {
				t.Fatal("cached status without a running Supgang qualified a returning id")
			}
		})
	}
}

func TestUnreadableDeparturesCannotBecomeAnOptionalFirstMove(t *testing.T) {
	dir, _, _ := returningBoard(t)
	path := filepath.Join(dir, departedFile)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "missing-record"), path); err != nil {
		t.Fatal(err)
	}
	old := supgang.Command
	supgang.Command = filepath.Join(t.TempDir(), "no-supgang")
	t.Cleanup(func() { supgang.Command = old })
	if _, err := checkRelocation(dir, true, boardNode); err == nil {
		t.Fatal("unreadable departed ids were treated as an empty first-move set")
	}
	if pending, err := readPendingRelocation(dir); err != nil || pending != nil {
		t.Fatalf("unreadable source was changed before it was understood: %v", err)
	}
}

func TestPendingRelocationBlocksEveryOrdinaryStartupAndUnfence(t *testing.T) {
	dir, a, b := returningBoard(t)
	pending := pendingRelocation{
		Version: 1, FromMachine: readTrimmed(filepath.Join(dir, machineFile)),
		ToMachine: machineid.Fingerprint(), FromHosts: []string{b}, DepartedHosts: []string{a},
	}
	data, err := json.Marshal(pending)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeRelocationFile(dir, relocationPendingFile, data); err != nil {
		t.Fatal(err)
	}
	if err := paths.WriteBoardFence(dir, paths.BoardFence{
		BoardURL: "https://fixture.invalid", KeyPin: "fixture-public-pin", NodeID: boardNode, Serial: 7,
	}); err != nil {
		t.Fatal(err)
	}
	no := false
	opts := &daemonOpts{dir: &dir, check: &no, relocate: &no, appService: &no}
	for name, call := range map[string]func() error{
		"hub-or-standby": func() error { return prepareBoardDirectory(dir, false, false) },
		"replay-check":   func() error { return prepareBoardDirectory(dir, true, false) },
		"check-relocate": func() error { return prepareBoardDirectory(dir, true, true) },
		"under-lock":     func() error { return checkBoardServingMode(dir, false) },
		"unfence":        func() error { return unfenceBoard(opts) },
	} {
		t.Run(name, func(t *testing.T) {
			if err := call(); err == nil || !strings.Contains(err.Error(), "dibd -relocate -dir") {
				t.Fatalf("incomplete relocation did not refuse with its corrective command: %v", err)
			}
		})
	}
	if fence, err := paths.ReadBoardFence(dir); err != nil || fence == nil {
		t.Fatalf("refused unfence changed the original board fence: %v", err)
	}
}

func TestMalformedRelocationMarkerIsNeverGuessedAt(t *testing.T) {
	for name, data := range map[string]string{
		"partial": "{", "empty": "{}", "null": "null",
		"future":           `{"version":2,"from_hosts":["B"]}`,
		"missing-machines": `{"version":1,"from_hosts":["B"],"departed_hosts":["A"]}`,
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, relocationPendingFile), []byte(data), 0o600); err != nil {
				t.Fatal(err)
			}
			for _, relocate := range []bool{false, true} {
				if err := prepareBoardDirectory(dir, false, relocate); err == nil {
					t.Fatalf("malformed marker was accepted (relocate=%v)", relocate)
				}
			}
		})
	}
}

func TestRelocationWillNotClearMarkerIfIdentityChangesDuringStartup(t *testing.T) {
	dir, a, _ := returningBoard(t)
	localRelocationSupgang(t, a)
	if _, err := checkRelocation(dir, true, boardNode); err != nil {
		t.Fatal(err)
	}
	if err := finishRelocation(dir, strings.Repeat("c", 64)); err == nil {
		t.Fatal("identity changed after proof but relocation committed")
	}
	if pending, err := readPendingRelocation(dir); err != nil || pending == nil {
		t.Fatalf("failed identity verification discarded the recovery marker: %v", err)
	}
}
