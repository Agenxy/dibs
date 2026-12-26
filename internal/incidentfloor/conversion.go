// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package incidentfloor

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/ledger"
	"github.com/agenxy/dibs/internal/machineid"
)

// Conversion binds a trusted stopped-source cut to an optional destination
// host whose authority the relocation code independently verifies.
type Conversion struct {
	Cut        Cut    `json:"cut"`
	TargetHost string `json:"target_host,omitempty"`
}

// Convert installs an initial floor on an existing stopped board. The caller
// holds the board writer lock. Move, when supplied, must finish or resume the
// verified offline relocation without listening.
func Convert(dir string, limits core.Limits, request Conversion, move func(Conversion) error) error {
	return convert(dir, limits, request, move, func(string) {})
}

func convert(
	dir string, limits core.Limits, request Conversion, move func(Conversion) error, point func(string),
) error {
	if err := request.Cut.validate(); err != nil {
		return err
	}
	if err := requireAbsent(dir, "backup-restore.json", "relocated-hub.json"); err != nil {
		return fmt.Errorf("backup-restored, rekeyed or fenced copies require signed custodian recovery: %w", err)
	}
	if (request.TargetHost != "") != (move != nil) {
		return errors.New("offline relocation needs verified destination host authority")
	}
	store, err := ForProfile(dir)
	if err != nil {
		return err
	}
	observed, err := observeCut(dir, limits, request.Cut.Serial)
	if err != nil {
		return err
	}
	rec, err := store.conversionRecord(dir, request, observed)
	if err != nil {
		return err
	}
	point("outside")
	if observed.floor == nil {
		if err := appendConversion(dir, limits, rec); err != nil {
			return err
		}
	}
	point("ledger")
	if move != nil {
		if err := move(request); err != nil {
			return err
		}
	}
	point("relocation")
	err = commitConversion(dir, limits, store, rec)
	if err == nil {
		point("committed")
	}
	return err
}

func commitConversion(dir string, limits core.Limits, store Store, rec Record) error {
	if err := requireAbsent(dir, "backup-restore.json", "relocation-pending.json", "relocated-hub.json"); err != nil {
		return fmt.Errorf("the converted board must stay stopped until placement is settled: %w", err)
	}
	final, err := observeCut(dir, limits, rec.Conversion.Cut.Serial)
	if err != nil {
		return err
	}
	committed, err := checkConversion(rec, final)
	if err != nil {
		return err
	}
	if !committed || (rec.Conversion.TargetHost != "" && final.Machine != rec.Machine) {
		return errors.New("protected conversion did not finish; leave the board stopped and retry with the same receipt")
	}
	rec.Phase, rec.Conversion = ready, nil
	return store.write(rec, true)
}

func (s Store) conversionRecord(dir string, request Conversion, observed observedCut) (Record, error) {
	exists, err := s.Exists()
	if err != nil {
		return Record{}, err
	}
	if exists {
		rec, err := s.Load()
		if err != nil {
			return Record{}, err
		}
		if rec.Phase != converting {
			return Record{}, errors.New("board already has outside incident authority; " +
				"to verify a completed conversion, run dibd -check -require-incident-floor -dir <stopped-dir>; " +
				"for recovery use the signed custodian procedure")
		}
		if *rec.Conversion != request {
			return Record{}, errors.New("pending conversion expects the original stopped-source receipt and destination host")
		}
		_, err = checkConversion(rec, observed)
		return rec, err
	}
	if observed.floor != nil {
		return Record{}, errors.New("board already has an incident number; use signed custodian recovery")
	}
	if err := requireAbsent(dir, "relocation-pending.json"); err != nil {
		return Record{}, fmt.Errorf("cannot enroll a partially relocated copy: %w", err)
	}
	if observed.Cut != request.Cut {
		return Record{}, errors.New("copied board does not match the independently recorded stopped-source cut")
	}
	here := machineid.Fingerprint()
	if here == "" {
		return Record{}, errors.New("configure a stable serving computer identity before protected conversion")
	}
	if err := checkConversionPlacement(request, here); err != nil {
		return Record{}, err
	}
	custodian, err := s.conversionCustody(request.Cut)
	if err != nil {
		return Record{}, err
	}
	return s.beginConversion(request, here, custodian)
}

func checkConversionPlacement(request Conversion, here string) error {
	origin := request.Cut.Machine
	if request.TargetHost != "" && (origin == "" || origin == here) {
		return errors.New("offline relocation requires a different known stopped-source computer")
	}
	if request.TargetHost == "" && origin != "" && origin != here {
		return errors.New("copied board requires verified offline relocation; use the conversion command with -relocate")
	}
	return nil
}

func (s Store) beginConversion(request Conversion, here string, custodian *Custodian) (Record, error) {
	var binding [16]byte
	if _, err := rand.Read(binding[:]); err != nil {
		return Record{}, err
	}
	if err := s.initializeStore(); err != nil {
		return Record{}, err
	}
	rec := Record{
		Version: 1, Phase: converting, Profile: s.profile, Machine: here,
		Board: request.Cut.Board, KeyID: request.Cut.KeyID, Conversion: &request, Custody: custodian,
		Floor: core.IncidentFloor{Binding: hex.EncodeToString(binding[:])},
	}
	return rec, s.write(rec, false)
}

func checkConversion(rec Record, got observedCut) (bool, error) {
	want := rec.Conversion.Cut
	if got.floor == nil && got.Cut == want {
		return false, nil
	}
	allowedPlacement := got.Machine == want.Machine ||
		(rec.Conversion.TargetHost != "" && got.Machine == rec.Machine)
	if got.floor != nil && *got.floor == rec.Floor && got.Board == want.Board &&
		got.Snapshot == want.Snapshot && got.KeyID == want.KeyID && allowedPlacement &&
		got.Serial == want.Serial+1 && got.previous == want.Head && got.lastKind == core.OpRecordIncidentFloor {
		return true, nil
	}
	return false, errors.New("board is neither the verified source cut nor its exact protected conversion continuation")
}

// Copy the ledger on the same filesystem before appending. This keeps even a
// process exit during the append from leaving a torn record in the board.
func appendConversion(dir string, limits core.Limits, rec Record) error {
	file, err := os.CreateTemp(dir, ".incident-floor-")
	if err != nil {
		return err
	}
	stage := file.Name()
	// #nosec G703 -- only the private file generated by CreateTemp is removed.
	defer func() { _ = os.Remove(stage) }()
	if err := copyJournal(dir, file); err != nil {
		return err
	}
	if err := extendJournal(dir, stage, limits, rec); err != nil {
		return err
	}
	// #nosec G703 -- atomically replace the fixed ledger inside the locked, private destination directory.
	if err := os.Rename(stage, filepath.Join(dir, "ledger.jsonl")); err != nil {
		return err
	}
	return syncDirectory(dir)
}

func copyJournal(dir string, dest *os.File) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		_ = dest.Close()
		return err
	}
	defer func() { _ = root.Close() }()
	src, err := root.Open("ledger.jsonl")
	if err != nil {
		_ = dest.Close()
		return err
	}
	_, err = io.Copy(dest, src)
	return errors.Join(err, src.Close(), dest.Close())
}

func extendJournal(dir, target string, limits core.Limits, rec Record) error {
	box, err := ledger.LoadKey(filepath.Join(dir, "key"))
	if err != nil {
		return err
	}
	journal, err := ledger.Open(target, rec.Board, box)
	if err != nil {
		return err
	}
	state := core.NewState(rec.Board, limits)
	err = applyConversion(journal, state, rec)
	return errors.Join(err, journal.Close())
}

func applyConversion(journal *ledger.Ledger, state *core.State, rec Record) error {
	if _, err := journal.Replay(state); err != nil {
		return err
	}
	want := rec.Conversion.Cut
	if state.Serial != want.Serial || journal.HeadHash() != want.Head || state.IncidentFloor != nil {
		return errors.New("staged ledger no longer matches the admitted source cut")
	}
	return writeFloor(journal, state, rec.Floor)
}
