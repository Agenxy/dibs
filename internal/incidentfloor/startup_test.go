// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package incidentfloor

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/ledger"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/machineid"
	"github.com/agenxy/dibs/internal/procexec"
)

func fixture(t *testing.T) (string, Store) {
	t.Helper()
	if !localtransport.Supported() {
		t.Skip("protected authority requires private Unix directory enforcement")
	}
	home := privateTestDir(t)
	t.Setenv("HOME", home)
	t.Setenv(machineid.EnvOverride, "incident-fixture-server")
	dir := filepath.Join(home, "board")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	s, err := ForProfile(dir)
	if err != nil {
		t.Fatal(err)
	}
	return dir, s
}

func privateTestDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestProtectedFloorPersistsAndMustBeExplicit(t *testing.T) {
	dir, store := fixture(t)
	limits := core.DefaultLimits()
	if err := RequireMode(dir, false); err != nil {
		t.Fatal(err)
	}
	if err := Prepare(dir, limits); err != nil {
		t.Fatal(err)
	}
	rec, err := store.Load()
	if err != nil || rec.Floor.Number != 0 || rec.Phase != ready {
		t.Fatalf("genesis did not commit its floor: %+v, %v", rec, err)
	}
	initial := readTestFile(t, store.path)
	for range 2 {
		if err := Prepare(dir, limits); err != nil {
			t.Fatal(err)
		}
		if after := readTestFile(t, store.path); !bytes.Equal(initial, after) {
			t.Fatal("ordinary protected restart rewrote or advanced the floor")
		}
	}
	if err := RequireMode(dir, false); err == nil {
		t.Fatal("protected profile could start in legacy mode")
	}
	if err := RequireMode(dir, true); err == nil {
		t.Fatal("protected board could start in legacy mode")
	}
}

func TestProtectedFloorRefusesSameServerRollbackAndRestore(t *testing.T) {
	dir, store := fixture(t)
	limits := core.DefaultLimits()
	if err := Prepare(dir, limits); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "ledger.jsonl")
	old := readTestFile(t, path)
	rec, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	advanceFixtureFloor(t, dir, store, rec)
	if err := Prepare(dir, limits); err != nil {
		t.Fatalf("expected the fully committed positive generation to start: %v", err)
	}
	restore := filepath.Join(dir, "backup-restore.json")
	writeTestFile(t, restore, []byte(`{"state":"verified"}`))
	refuse(t, dir, "restored or moved")
	if err := os.Remove(restore); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, path, old)
	refuse(t, dir, "does not match")
	if after := readTestFile(t, path); !bytes.Equal(old, after) {
		t.Fatal("rejected rollback changed the old ledger")
	}
	// A fresh account has the copied legacy-era data but no trusted outside
	// generation. Even the same machine fingerprint cannot initialize it.
	t.Setenv("HOME", privateTestDir(t))
	refuse(t, dir, "no outside incident record")
}

func TestProtectedFloorRefusesMissingPendingOrTamperedAuthority(t *testing.T) {
	dir, store := fixture(t)
	if err := Prepare(dir, core.DefaultLimits()); err != nil {
		t.Fatal(err)
	}
	rec, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	oldFloor := readTestFile(t, store.path)
	advanceFixtureFloor(t, dir, store, rec)
	advanced := readTestFile(t, store.path)
	writeTestFile(t, store.path, oldFloor)
	refuse(t, dir, "does not match")
	writeTestFile(t, store.path, advanced)
	rec, err = store.Load()
	if err != nil {
		t.Fatal(err)
	}
	rec.Phase = pending
	if err := store.write(rec, true); err != nil {
		t.Fatal(err)
	}
	refuse(t, dir, "not committed")
	rec.Phase = ready
	if err := store.write(rec, true); err != nil {
		t.Fatal(err)
	}
	raw := readTestFile(t, store.path)
	tampered := bytes.Replace(raw, []byte(`"number":1`), []byte(`"number":0`), 1)
	if bytes.Equal(tampered, raw) {
		t.Fatal("tamper control did not change the store")
	}
	writeTestFile(t, store.path, tampered)
	refuse(t, dir, "authentication failed")
	writeTestFile(t, store.path, raw)
	if err := os.Remove(store.path); err != nil {
		t.Fatal(err)
	}
	refuse(t, dir, "no outside incident record")
	if _, err := os.Lstat(store.path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("startup recreated a deleted floor")
	}
}

func TestProtectedFloorBindsTheCurrentDataKeyAndServer(t *testing.T) {
	dir, _ := fixture(t)
	if err := Prepare(dir, core.DefaultLimits()); err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(dir, "key")
	current := readTestFile(t, key)
	writeTestFile(t, key, bytes.Repeat([]byte{0xa9}, 32))
	refuse(t, dir, "does not match")
	writeTestFile(t, key, current)
	t.Setenv(machineid.EnvOverride, "different-fixture-server")
	refuse(t, dir, "different or unverified installation")
}

func TestProtectedFloorRejectsUnverifiedLegacyConversion(t *testing.T) {
	dir, store := fixture(t)
	writeTestFile(t, filepath.Join(dir, "node_id"), []byte("legacy-fixture-board"))
	writeTestFile(t, filepath.Join(dir, "ledger.jsonl"), nil)
	for range 2 {
		if err := RequireMode(dir, false); err != nil {
			t.Fatal(err)
		}
	}
	refuse(t, dir, "no outside incident record")
	if exists, err := store.Exists(); err != nil || exists {
		t.Fatalf("legacy board created incident authority: %v, %v", exists, err)
	}
}

func TestProtectedGenesisRecoversAcrossProcessExit(t *testing.T) {
	const exit = 83
	if phase := os.Getenv("DIBS_TEST_INCIDENT_EXIT"); phase != "" {
		err := prepare(os.Getenv("DIBS_TEST_INCIDENT_BOARD"), core.DefaultLimits(), func(got string) {
			if got == phase {
				os.Exit(exit)
			}
		})
		t.Fatalf("child did not reach %s: %v", phase, err)
	}
	for _, phase := range []string{"outside", "node", "key", "ledger", "committed"} {
		t.Run(phase, func(t *testing.T) {
			dir, store := fixture(t)
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			child := procexec.Command(t.Context(), exe, "-test.run=^TestProtectedGenesisRecoversAcrossProcessExit$")
			child.Env = append(os.Environ(), "DIBS_TEST_INCIDENT_EXIT="+phase, "DIBS_TEST_INCIDENT_BOARD="+dir)
			output, err := child.CombinedOutput()
			var failure *exec.ExitError
			if !errors.As(err, &failure) || failure.ExitCode() != exit {
				t.Fatalf("did not exit at %s: %v\n%s", phase, err, output)
			}
			initial, err := store.Load()
			if err != nil {
				t.Fatal(err)
			}
			if err := RequireMode(dir, false); err == nil {
				t.Fatal("interrupted protected creation could fall back to legacy")
			}
			if err := Prepare(dir, core.DefaultLimits()); err != nil {
				t.Fatal(err)
			}
			final, err := store.Load()
			if err != nil || final.Floor != initial.Floor || final.Phase != ready {
				t.Fatalf("restart failed to preserve the transaction: %+v, %v", final, err)
			}
		})
	}
}

func advanceFixtureFloor(t *testing.T, dir string, store Store, record Record) {
	t.Helper()
	key, err := ledger.LoadKey(filepath.Join(dir, "key"))
	if err != nil {
		t.Fatal(err)
	}
	l, err := ledger.Open(filepath.Join(dir, "ledger.jsonl"), record.Board, key)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	state := core.NewState(record.Board, core.DefaultLimits())
	if _, err := l.Replay(state); err != nil {
		t.Fatal(err)
	}
	record.Floor = core.IncidentFloor{Number: 1, Binding: strings.Repeat("b", 32)}
	op := &core.Op{Kind: core.OpRecordIncidentFloor, IncidentFloor: record.Floor, IncidentOffline: true}
	if err := state.Admit(op); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if _, _, err := state.Apply(op, now); err != nil {
		t.Fatal(err)
	}
	if err := l.Append(state.Serial, now, op); err != nil {
		t.Fatal(err)
	}
	if err := store.write(record, true); err != nil {
		t.Fatal(err)
	}
}

func refuse(t *testing.T, dir, reason string) {
	t.Helper()
	if err := Prepare(dir, core.DefaultLimits()); err == nil || !strings.Contains(err.Error(), reason) {
		t.Fatalf("want refusal %q, got %v", reason, err)
	}
}

func readTestFile(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func writeTestFile(t *testing.T, path string, raw []byte) {
	t.Helper()
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}
