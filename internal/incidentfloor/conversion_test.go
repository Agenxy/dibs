// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package incidentfloor

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/ledger"
	"github.com/agenxy/dibs/internal/machineid"
	"github.com/agenxy/dibs/internal/procexec"
)

func conversionFixture(t *testing.T, compact bool) (string, Store, Cut) {
	t.Helper()
	dir, store := fixture(t)
	writeTestFile(t, filepath.Join(dir, "node_id"), []byte("legacy-cut"))
	writeTestFile(t, filepath.Join(dir, "machine"), []byte(machineid.Fingerprint()+"\n"))
	key, err := ledger.LoadOrCreateKey(filepath.Join(dir, "key"))
	if err != nil {
		t.Fatal(err)
	}
	log, err := ledger.Open(filepath.Join(dir, "ledger.jsonl"), "legacy-cut", key)
	if err != nil {
		t.Fatal(err)
	}
	limits := core.DefaultLimits()
	state := core.NewState("legacy-cut", limits)
	op := &core.Op{Kind: core.OpRegister, Name: "operator", NewToken: "stopped-fixture-token"}
	at := time.Now().Add(-2 * time.Hour)
	if _, _, err := state.Apply(op, at); err != nil {
		t.Fatal(err)
	}
	if err := log.Append(state.Serial, at, op); err != nil {
		t.Fatal(err)
	}
	if compact {
		log.KeepHistory(time.Hour)
		if _, err := log.Replay(core.NewState("legacy-cut", limits)); err != nil {
			t.Fatal(err)
		}
	}
	if err := log.Close(); err != nil {
		t.Fatal(err)
	}
	cut, err := InspectCut(dir, limits)
	if err != nil || (cut.Snapshot != "none") != compact {
		t.Fatalf("stopped-source fixture invalid: %+v, %v", cut, err)
	}
	installConversionFixtureCustody(t, dir, cut)
	return dir, store, cut
}

func installConversionFixtureCustody(t *testing.T, dir string, cut Cut) {
	t.Helper()
	pub, keySeed, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pin := base64.StdEncoding.EncodeToString(pub)
	signed, err := SignEnrollment(Enrollment{Version: 1, Source: cut, BackupSigner: pin, BackupHub: machineid.Fingerprint()}, keySeed)
	if err != nil {
		t.Fatal(err)
	}
	if err := InstallConversionCustody(dir, cut, Custodian{Pin: pin, Enrollment: signed}); err != nil {
		t.Fatal(err)
	}
}

func TestConvertRejectsWrongStoppedSourceReceiptWithoutWriting(t *testing.T) {
	dir, store, cut := conversionFixture(t, true)
	path := filepath.Join(dir, "ledger.jsonl")
	before := readTestFile(t, path)
	for _, mutate := range []func(*Cut){
		func(c *Cut) { c.Board = "other-board" },
		func(c *Cut) { c.Serial++ },
		func(c *Cut) { c.Head = strings.Repeat("f", 64) },
		func(c *Cut) { c.Snapshot = "none" },
		func(c *Cut) { c.Snapshot = strings.Repeat("f", 64) },
	} {
		changed := cut
		mutate(&changed)
		err := Convert(dir, core.DefaultLimits(), Conversion{Cut: changed}, nil)
		if err == nil || !strings.Contains(err.Error(), "stopped-source cut") {
			t.Fatalf("wrong receipt was not refused: %v", err)
		}
		if !bytes.Equal(before, readTestFile(t, path)) {
			t.Fatal("a bad receipt changed the ledger")
		}
		if exists, err := store.Exists(); err != nil || exists {
			t.Fatalf("a bad receipt created authority: %v, %v", exists, err)
		}
	}
}

func TestConvertPreservesCompactedBoardAndBlocksRepeatingAdmission(t *testing.T) {
	dir, store, cut := conversionFixture(t, true)
	limits := core.DefaultLimits()
	if err := Convert(dir, limits, Conversion{Cut: cut}, nil); err != nil {
		t.Fatal(err)
	}
	state, _, err := readBoard(dir, limits)
	if err != nil || state.Serial != cut.Serial+1 || state.AgentByToken("stopped-fixture-token") == nil ||
		state.IncidentFloor == nil || state.IncidentFloor.Number != 0 {
		t.Fatalf("generation zero did not preserve the stopped board: %v", err)
	}
	if err := Prepare(dir, limits); err != nil {
		t.Fatal(err)
	}
	if err := RequireMode(dir, true); err == nil {
		t.Fatal("converted board could fall back to legacy mode")
	}
	if err := Convert(dir, limits, Conversion{Cut: cut}, nil); err == nil ||
		!strings.Contains(err.Error(), "already has outside incident authority") {
		t.Fatalf("repeat conversion did not refuse: %v", err)
	}
	if err := os.Remove(store.path); err != nil {
		t.Fatal(err)
	}
	if err := Convert(dir, limits, Conversion{Cut: cut}, nil); err == nil ||
		!strings.Contains(err.Error(), "already has an incident number") {
		t.Fatalf("numbered board without its outside record did not refuse: %v", err)
	}
}

func TestConvertRefusesRestoredOrRekeyedCopy(t *testing.T) {
	for _, phase := range []string{"verified", "rekeyed-data-only"} {
		t.Run(phase, func(t *testing.T) {
			dir, store, cut := conversionFixture(t, false)
			path := filepath.Join(dir, "backup-restore.json")
			writeTestFile(t, path, []byte(`{"state":"`+phase+`"}`))
			err := Convert(dir, core.DefaultLimits(), Conversion{Cut: cut}, nil)
			if err == nil || !strings.Contains(err.Error(), "signed custodian recovery") {
				t.Fatalf("restore was eligible for conversion: %v", err)
			}
			if exists, err := store.Exists(); err != nil || exists {
				t.Fatalf("refused restore received outside authority: %v, %v", exists, err)
			}
		})
	}
}

func TestConvertResumesAfterOfflineRelocationBeforeFloorCommit(t *testing.T) {
	dir, _, cut := conversionFixture(t, true)
	t.Setenv(machineid.EnvOverride, "incident-fixture-destination")
	t.Setenv("HOME", t.TempDir())
	installConversionFixtureCustody(t, dir, cut)
	request := Conversion{Cut: cut, TargetHost: "verified-host"}
	interrupted := errors.New("fixture exit after applying offline placement")
	first := func(Conversion) error {
		writeTestFile(t, filepath.Join(dir, "machine"), []byte(machineid.Fingerprint()+"\n"))
		return interrupted
	}
	limits := core.DefaultLimits()
	if err := Convert(dir, limits, request, first); !errors.Is(err, interrupted) {
		t.Fatalf("expected exit after the offline move: %v", err)
	}
	if err := Prepare(dir, limits); err == nil {
		t.Fatal("interrupted relocation allowed serving with a pending floor")
	}
	if err := Convert(dir, limits, request, func(Conversion) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err := Prepare(dir, limits); err != nil {
		t.Fatalf("the checked new placement could not serve after the exact retry: %v", err)
	}
}

func TestConvertResumesAfterProcessExitAtEachCommit(t *testing.T) {
	const exit = 84
	if phase := os.Getenv("DIBS_TEST_CONVERSION_EXIT"); phase != "" {
		path := os.Getenv("DIBS_TEST_CONVERSION_BOARD")
		raw, err := os.ReadFile(os.Getenv("DIBS_TEST_CONVERSION_RECEIPT"))
		if err != nil {
			t.Fatal(err)
		}
		cut, err := DecodeCut(raw)
		if err != nil {
			t.Fatal(err)
		}
		err = convert(path, core.DefaultLimits(), Conversion{Cut: cut}, nil, func(got string) {
			if phase == got {
				os.Exit(exit)
			}
		})
		t.Fatalf("conversion did not reach %s: %v", phase, err)
	}
	for _, phase := range []string{"outside", "ledger", "relocation", "committed"} {
		t.Run(phase, func(t *testing.T) {
			dir, store, cut := conversionFixture(t, true)
			runConversionCrash(t, dir, cut, phase, exit)
			first, err := store.Load()
			if err != nil {
				t.Fatal(err)
			}
			if err := RequireMode(dir, false); err == nil {
				t.Fatal("interrupted conversion allowed legacy startup")
			}
			if phase != "committed" {
				if err := Prepare(dir, core.DefaultLimits()); err == nil {
					t.Fatal("interrupted conversion allowed protected startup")
				}
				if err := Convert(dir, core.DefaultLimits(), Conversion{Cut: cut}, nil); err != nil {
					t.Fatal(err)
				}
			}
			if err := Prepare(dir, core.DefaultLimits()); err != nil {
				t.Fatal(err)
			}
			got, err := store.Load()
			if err != nil || got.Phase != ready || got.Floor != first.Floor {
				t.Fatalf("conversion retry changed its floor: %+v, %v", got, err)
			}
		})
	}
}

func runConversionCrash(t *testing.T, dir string, cut Cut, phase string, exit int) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	receipt := filepath.Join(t.TempDir(), "source.json")
	raw, err := json.Marshal(cut)
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, receipt, raw)
	child := procexec.Command(t.Context(), exe, "-test.run=^TestConvertResumesAfterProcessExitAtEachCommit$")
	child.Env = append(os.Environ(), "DIBS_TEST_CONVERSION_EXIT="+phase,
		"DIBS_TEST_CONVERSION_BOARD="+dir, "DIBS_TEST_CONVERSION_RECEIPT="+receipt)
	output, err := child.CombinedOutput()
	var failure *exec.ExitError
	if !errors.As(err, &failure) || failure.ExitCode() != exit {
		t.Fatalf("did not exit at %s: %v\n%s", phase, err, output)
	}
}
