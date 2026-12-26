// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/agenxy/dibs/internal/boardbackup"
	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/hostidentity"
	"github.com/agenxy/dibs/internal/incidentfloor"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/machineid"
	"github.com/agenxy/dibs/internal/paths"
)

const restoreUsage = "select an absolute -dir and use -enroll-incident-custody CERT -custodian-pin PIN, " +
	"-prepare-incident-restore COLD_COPY -custody-enrollment CERT -custodian-pin PIN, or " +
	"-restore-incident-floor GRANT -restore-source COLD_COPY"

func registerIncidentRestoreFlags(fs *flag.FlagSet, opts *daemonOpts) {
	opts.enrollIncCustody = fs.String("enroll-incident-custody", "",
		"pin signed custody enrollment for a stopped legacy board")
	opts.prepareIncRestore = fs.String("prepare-incident-restore", "",
		"print a destination request for a verified cold backup")
	opts.restoreIncFloor = fs.String("restore-incident-floor", "",
		"publish a replacement from an offline signed restore grant")
	opts.restoreSource = fs.String("restore-source", "", "absolute verified cold backup directory")
	opts.custodyEnrollment = fs.String("custody-enrollment", "", "signed custodian enrollment for the selected backup")
	opts.custodianPin = fs.String("custodian-pin", "", "independently verified custodian public pin")
}

func runOfflineDaemonCommand(fs *flag.FlagSet, opts *daemonOpts) (bool, error) {
	switch {
	case incidentRestoreRequested(fs):
		return true, incidentRestoreCommand(fs, opts)
	case incidentConversionRequested(fs):
		return true, incidentConversionCommand(fs, opts)
	case rekeyRequested(fs):
		return true, rekeyDataCommand(fs, opts)
	default:
		return false, nil
	}
}

func incidentRestoreRequested(fs *flag.FlagSet) bool {
	requested := false
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "enroll-incident-custody", "prepare-incident-restore", "restore-incident-floor",
			"restore-source", "custody-enrollment", "custodian-pin":
			requested = true
		}
	})
	return requested
}

func incidentRestoreCommand(fs *flag.FlagSet, opts *daemonOpts) error {
	seen := make(map[string]bool)
	fs.Visit(func(f *flag.Flag) { seen[f.Name] = true })
	if !seen["dir"] || !filepath.IsAbs(*opts.dir) || fs.NArg() != 0 {
		return errors.New(restoreUsage)
	}
	dir := filepath.Clean(*opts.dir)
	switch {
	case *opts.enrollIncCustody != "" && *opts.custodianPin != "" && len(seen) == 3:
		return enrollIncidentCustody(dir, *opts.enrollIncCustody, *opts.custodianPin)
	case *opts.prepareIncRestore != "" && *opts.custodyEnrollment != "" && *opts.custodianPin != "" && len(seen) == 4:
		return prepareIncidentRestore(dir, *opts.prepareIncRestore, *opts.custodyEnrollment, *opts.custodianPin)
	case *opts.restoreIncFloor != "" && *opts.restoreSource != "" && len(seen) == 3:
		return runIncidentRestore(dir, *opts.restoreSource, *opts.restoreIncFloor)
	default:
		return errors.New(restoreUsage)
	}
}

func enrollIncidentCustody(dir, file, pin string) error {
	custodian, err := readIncidentCustody(dir, file, pin)
	if err != nil {
		return err
	}
	unlock, limits, err := prepareConversionCut(dir)
	if err != nil {
		return err
	}
	defer unlock()
	// For a planned move the signed cut was measured on the still-stopped
	// old host. The copied image records that same source machine.
	cut := custodian.Enrollment.Enrollment.Source
	if err := incidentfloor.CheckCustodyCut(dir, limits, cut); err != nil {
		return err
	}
	return incidentfloor.InstallConversionCustody(dir, cut, custodian)
}

func readIncidentCustody(dir, file, pin string) (incidentfloor.Custodian, error) {
	raw, err := readOfflineArtifact(dir, file)
	if err != nil {
		return incidentfloor.Custodian{}, err
	}
	signed, err := incidentfloor.DecodeEnrollment(raw)
	if err != nil {
		return incidentfloor.Custodian{}, err
	}
	custodian := incidentfloor.Custodian{Enrollment: signed, Pin: pin}
	return custodian, custodian.Verify()
}

func prepareIncidentRestore(final, cold, file, pin string) error {
	if err := separateRestorePaths(final, cold); err != nil {
		return err
	}
	custodian, err := readIncidentCustody(cold, file, pin)
	if err != nil {
		return err
	}
	archive, err := boardbackup.VerifiedRestoredArchive(cold, custodian.Enrollment.Enrollment.BackupSigner)
	if err != nil {
		return err
	}
	if err := checkRestoreIsReplacement(cold); err != nil {
		return err
	}
	limits, err := conversionLimits(cold)
	if err != nil {
		return err
	}
	floor, key, err := incidentfloor.RestoreCut(cold, limits, archive)
	if err != nil {
		return err
	}
	digest, err := boardbackup.RestoreImageDigest(cold)
	if err != nil {
		return err
	}
	req, err := incidentfloor.PrepareRestore(final, custodian, incidentfloor.RestoreRequest{
		Version: 1, Archive: archive, Image: digest, KeyID: key, SourceFloor: floor,
	})
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(req)
}

func runIncidentRestore(final, cold, file string) error {
	if err := separateRestorePaths(final, cold); err != nil {
		return err
	}
	raw, err := readOfflineArtifact(cold, file)
	if err != nil {
		return err
	}
	signed, err := incidentfloor.DecodeSignedRestore(raw)
	if err != nil {
		return err
	}
	if err := restoreProtectedBoard(final, cold, signed, func(string) {}); err != nil {
		return err
	}
	fmt.Println("Protected restore committed. Start the replacement with -require-incident-floor.")
	fmt.Printf("Writes after the selected backup serial %d are lost. Keep the prior writer fenced.\n",
		signed.Grant.Request.Archive.Serial)
	return nil
}

func separateRestorePaths(final, cold string) error {
	if !filepath.IsAbs(final) || !filepath.IsAbs(cold) {
		return errors.New("select absolute paths for the verified cold copy and an independent new destination")
	}
	for _, pair := range [][2]string{{final, cold}, {cold, final}} {
		rel, err := filepath.Rel(paths.Canonical(pair[0]), paths.Canonical(pair[1]))
		if err != nil || (rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))) {
			return errors.New("the cold source and replacement must be separate directories")
		}
	}
	return nil
}

func restoreProtectedBoard(final, cold string, signed incidentfloor.SignedRestore, point func(string)) error {
	tx, err := incidentfloor.OpenRestore(final, signed)
	if err != nil {
		return err
	}
	limits, err := conversionLimits(cold)
	if err != nil {
		return err
	}
	g := signed.Grant
	if err := checkRestoreInput(cold, limits, g.Request); err != nil {
		return err
	}
	coldLock, err := paths.LockBoardDirectory(cold)
	if err != nil {
		return err
	}
	defer coldLock()
	// Revalidate the grant while holding both the cold board's writer lock
	// and the destination's outside authority lock.
	unlock, err := tx.Lock()
	if err != nil {
		return err
	}
	defer unlock()
	if err := checkRestoreInput(cold, limits, g.Request); err != nil {
		return err
	}
	return publishProtectedBoard(final, cold, limits, g, tx, point)
}

func checkRestoreIsReplacement(cold string) error {
	source, err := localtransport.ReadPrivateSingleFile(filepath.Join(cold, machineFile))
	if err != nil {
		return err
	}
	recorded, here := strings.TrimSpace(string(source)), machineid.Fingerprint()
	if here == "" || recorded == "" || recorded == here {
		return errors.New("ordinary protected restore requires a different, independently enrolled replacement computer")
	}
	return nil
}

func checkRestoreInput(cold string, limits core.Limits, request incidentfloor.RestoreRequest) error {
	if err := checkRestoreIsReplacement(cold); err != nil {
		return err
	}
	digest, err := boardbackup.RestoreImageDigest(cold)
	if err != nil {
		return err
	}
	return incidentfloor.CheckRestoredImage(cold, limits, request, digest)
}

func publishProtectedBoard(
	final, cold string, limits core.Limits, grant incidentfloor.RestoreGrant,
	tx *incidentfloor.RestoreTransaction, point func(string),
) error {
	parent := filepath.Dir(final)
	if err := localtransport.CheckDirectoryBoundary(parent); err != nil {
		return err
	}
	// #nosec G703 -- inspect the operator-selected name under the checked private parent.
	if _, err := os.Lstat(final); err == nil {
		return verifyPublishedRestore(final, limits, tx)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if tx.Committed() {
		return errors.New("the previously committed destination is missing; a new custody grant is required")
	}
	if err := tx.Reserve(); err != nil {
		return err
	}
	point("reserved")
	stage, err := os.MkdirTemp(parent, ".dibs-protected-restore-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(stage) }() // #nosec G703 -- private directory generated above
	holdStage, err := paths.LockBoardDirectory(stage)
	if err != nil {
		return err
	}
	defer holdStage()
	if err := buildRestoredBoard(cold, stage, limits, grant, point); err != nil {
		return err
	}
	digest, err := boardbackup.RestoreImageDigest(stage)
	if err != nil {
		return err
	}
	if err := tx.SetOutput(digest); err != nil {
		return err
	}
	point("staged")
	if err := boardbackup.PublishProtectedRestore(stage, final); err != nil {
		return err
	}
	point("published")
	if err := tx.Commit(final, limits, digest); err != nil {
		return err
	}
	point("ready")
	return nil
}

func verifyPublishedRestore(final string, limits core.Limits, tx *incidentfloor.RestoreTransaction) error {
	unlock, err := boardbackup.LockStoppedBoard(final)
	if err != nil {
		return err
	}
	defer unlock()
	digest, err := boardbackup.RestoreImageDigest(final)
	if err != nil {
		return err
	}
	return tx.Commit(final, limits, digest)
}

func buildRestoredBoard(
	cold, stage string, limits core.Limits, grant incidentfloor.RestoreGrant, point func(string),
) error {
	digest, err := boardbackup.CopyRestoreImage(cold, stage)
	if err != nil {
		return err
	}
	if err := incidentfloor.CheckRestoredImage(stage, limits, grant.Request, digest); err != nil {
		return err
	}
	if err := incidentfloor.WriteRecoveredFloor(stage, limits, grant); err != nil {
		return err
	}
	point("ledger")
	request := grant.Request
	// A fresh replacement takes a host ID distinct from every host in the
	// captured board. Binding happens only after the exact grant is reserved.
	if request.Machine != machineid.Fingerprint() {
		return errors.New("the signed destination machine is no longer present")
	}
	if err := hostidentity.Bind(request.Archive.Board, request.Installation, []string{stage}); err != nil {
		return err
	}
	place, err := prepareRelocation(stage, true, request.Archive.Board)
	if err != nil {
		return err
	}
	if err := place(); err != nil {
		return err
	}
	// The stage already bears the protected ledger mark. It remains
	// unservable even after dropping the extraction marker at this path.
	if err := removeRelocationFile(stage, boardbackup.RestoreMarker); err != nil {
		return err
	}
	if err := finishRelocation(stage, request.Installation); err != nil {
		return err
	}
	point("placement")
	return nil
}

func readOfflineArtifact(dir, path string) ([]byte, error) {
	path = paths.Canonical(path)
	rel, err := filepath.Rel(paths.Canonical(dir), path)
	if err != nil || (rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))) {
		return nil, errors.New("carry the receipt or signed artifact separately from the cold board")
	}
	before, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() || before.Size() > 8<<10 {
		return nil, errors.New("offline artifact must be a regular JSON file of at most 8 KiB")
	}
	file, err := os.Open(path) // #nosec G304 G703 -- explicit operator-supplied transfer file
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	after, err := file.Stat()
	if err != nil || !os.SameFile(before, after) {
		return nil, errors.New("offline artifact changed while opening")
	}
	return io.ReadAll(io.LimitReader(file, (8<<10)+1))
}
