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
	"slices"
	"strings"

	"github.com/agenxy/dibs/internal/boardbackup"
	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/hostidentity"
	"github.com/agenxy/dibs/internal/incidentfloor"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/machineid"
	"github.com/agenxy/dibs/internal/paths"
)

const restoreUsage = "select an absolute -dir and use -incident-enrollment-cut, " +
	"-enroll-incident-custody CERT -custodian-pin PIN, " +
	"-prepare-incident-restore COLD_COPY -custody-enrollment CERT -custodian-pin PIN, or " +
	"-restore-incident-floor GRANT -restore-source COLD_COPY, -incident-successor-ready, or -enroll-successor-custody CERT"

func registerIncidentRestoreFlags(fs *flag.FlagSet, opts *daemonOpts) {
	opts.incidentEnrollmentCut = fs.Bool("incident-enrollment-cut", false,
		"print a stopped protected generation-zero cut for initial backup custody")
	opts.enrollIncCustody = fs.String("enroll-incident-custody", "",
		"pin signed custody enrollment for a stopped legacy board")
	opts.prepareIncRestore = fs.String("prepare-incident-restore", "",
		"print a destination request for a verified cold backup")
	opts.sameComputerRebuild = fs.Bool("same-computer-rebuild", false,
		"prepare an explicit restore after trusted disk loss or reinstall on the same computer")
	opts.restoreIncFloor = fs.String("restore-incident-floor", "",
		"publish a replacement from an offline signed restore grant")
	opts.restoreSource = fs.String("restore-source", "", "absolute verified cold backup directory")
	opts.custodyEnrollment = fs.String("custody-enrollment", "", "signed custodian enrollment for the selected backup")
	opts.custodianPin = fs.String("custodian-pin", "", "independently verified custodian public pin")
	opts.successorReady = fs.Bool("incident-successor-ready", false,
		"print a stopped replacement's signed ready receipt")
	opts.enrollSuccessor = fs.String("enroll-successor-custody", "",
		"install the signed successor signer certificate")
	opts.backupSignerCert = fs.String("backup-signer-enrollment", "",
		"successor signer certificate for the selected archive")
}

func runOfflineDaemonCommand(fs *flag.FlagSet, opts *daemonOpts) (bool, error) {
	switch {
	case humanBindingRequested(fs):
		return true, humanBindingCommand(fs, opts, os.Stdout)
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
		case "incident-enrollment-cut", "enroll-incident-custody", "prepare-incident-restore",
			"same-computer-rebuild", "restore-incident-floor",
			"restore-source", "custody-enrollment", "custodian-pin",
			"incident-successor-ready", "enroll-successor-custody", "backup-signer-enrollment":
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
	case restoreFlags(seen, "incident-enrollment-cut") && *opts.incidentEnrollmentCut:
		return printProtectedEnrollmentCut(dir)
	case restoreFlags(seen, "enroll-incident-custody", "custodian-pin"):
		return enrollIncidentCustody(dir, *opts.enrollIncCustody, *opts.custodianPin)
	case restoreFlags(seen, "incident-successor-ready") && *opts.successorReady:
		return successorCustodyCommand(dir, "")
	case restoreFlags(seen, "enroll-successor-custody") && *opts.enrollSuccessor != "":
		return successorCustodyCommand(dir, *opts.enrollSuccessor)
	case restorePreparationFlags(seen, *opts.sameComputerRebuild):
		return prepareIncidentRestore(dir, *opts.prepareIncRestore, *opts.custodyEnrollment,
			*opts.custodianPin, *opts.backupSignerCert, *opts.sameComputerRebuild)
	case restoreFlags(seen, "restore-incident-floor", "restore-source"):
		return runIncidentRestore(dir, *opts.restoreSource, *opts.restoreIncFloor)
	default:
		return errors.New(restoreUsage)
	}
}

func restorePreparationFlags(seen map[string]bool, rebuild bool) bool {
	keys := []string{"prepare-incident-restore", "custody-enrollment", "custodian-pin"}
	if rebuild {
		keys = append(keys, "same-computer-rebuild")
	}
	if seen["backup-signer-enrollment"] {
		keys = append(keys, "backup-signer-enrollment")
	}
	return restoreFlags(seen, keys...)
}

func restoreFlags(seen map[string]bool, names ...string) bool {
	if len(seen) != len(names)+1 {
		return false
	}
	for _, name := range names {
		if !seen[name] {
			return false
		}
	}
	return true
}

func printProtectedEnrollmentCut(dir string) error {
	unlock, limits, err := prepareConversionCut(dir)
	if err != nil {
		return err
	}
	defer unlock()
	cut, err := incidentfloor.InspectProtectedEnrollmentCut(dir, limits)
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(cut)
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
	return incidentfloor.InstallCustody(dir, limits, custodian)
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

func prepareIncidentRestore(final, cold, file, pin, signerFile string, rebuild bool) error {
	if err := separateRestorePaths(final, cold); err != nil {
		return err
	}
	custodian, err := readIncidentCustody(cold, file, pin)
	if err != nil {
		return err
	}
	archive, sourceMachine, err := selectRestoreArchive(cold, signerFile, custodian, rebuild)
	if err != nil {
		return err
	}
	if rebuild {
		if err := checkNoRebuildWriter(final, archive.Board); err != nil {
			return err
		}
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
	host, err := hostidentity.Bound(archive.Board)
	if err != nil {
		return err
	}
	if host != "" {
		if err := checkRestoreHost(cold, archive.Board, host, rebuild); err != nil {
			return err
		}
	}
	image := incidentfloor.RestoreRequest{
		Version: 1, Archive: archive, Image: digest, KeyID: key, SourceFloor: floor,
		Host: host, ReuseHost: host != "",
	}
	if rebuild {
		image.Mode, image.FormerMachine = incidentfloor.SameComputerRebuild, sourceMachine
	}
	req, err := incidentfloor.PrepareRestore(final, custodian, image)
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
	return restoreWithHostAuthority(final, cold, limits, g, tx, point)
}

func restoreWithHostAuthority(
	final, cold string, limits core.Limits, grant incidentfloor.RestoreGrant,
	tx *incidentfloor.RestoreTransaction, point func(string),
) error {
	request := grant.Request
	if err := checkRestoreHost(cold, request.Archive.Board, request.Host,
		request.Mode == incidentfloor.SameComputerRebuild && request.ReuseHost); err != nil {
		return err
	}
	if request.Mode == incidentfloor.SameComputerRebuild {
		if err := checkNoRebuildWriter(final, request.Archive.Board); err != nil {
			return err
		}
	}
	binding, unlock, err := hostidentity.LockBinding(request.Archive.Board, []string{cold, final})
	if err != nil {
		return err
	}
	defer unlock()
	id, err := binding.Current()
	if err != nil {
		return err
	}
	var expected string
	if request.ReuseHost || tx.Reserved() && id != "" {
		expected = request.Host
	}
	if id != expected {
		return errors.New("destination host binding changed after enrollment; keep the signed restore cold")
	}
	return publishProtectedBoard(final, cold, limits, grant, tx, binding, point)
}

func checkRestoreHost(cold, board, host string, sameComputer bool) error {
	prior, err := relocationDepartedHosts(cold)
	if err != nil {
		return err
	}
	hosts, err := departureHostIDs(cold, board, prior)
	if err != nil {
		return err
	}
	if slices.Contains(hosts, host) && !sameComputer {
		return errors.New("destination host authority names the former writer; verify its original local binding")
	}
	return nil
}

func checkRestoreComputer(cold string, rebuild bool) (string, error) {
	source, err := localtransport.ReadPrivateSingleFile(filepath.Join(cold, machineFile))
	if err != nil {
		return "", err
	}
	recorded, here := strings.TrimSpace(string(source)), machineid.Fingerprint()
	if here == "" || !isRelocationFingerprint(recorded) {
		return "", errors.New("restore requires known source and replacement computer identities")
	}
	if rebuild && recorded != here {
		return "", errors.New("same-computer rebuild requires the original machine fingerprint; " +
			"if a reinstall changed it, use ordinary replacement and name the retired installation in the fence reason")
	}
	if !rebuild && recorded == here {
		return "", errors.New("ordinary replacement requires a different computer; " +
			"for verified disk loss or reinstall on the original computer, prepare with -same-computer-rebuild")
	}
	return recorded, nil
}

func checkRestoreInput(cold string, limits core.Limits, request incidentfloor.RestoreRequest) error {
	rebuild := request.Mode == incidentfloor.SameComputerRebuild
	source, err := checkRestoreComputer(cold, rebuild)
	if err != nil {
		return err
	}
	if rebuild && source != request.FormerMachine {
		return errors.New("cold restore does not record the signed former computer")
	}
	digest, err := boardbackup.RestoreImageDigest(cold)
	if err != nil {
		return err
	}
	return incidentfloor.CheckRestoredImage(cold, limits, request, digest)
}

func publishProtectedBoard(
	final, cold string, limits core.Limits, grant incidentfloor.RestoreGrant,
	tx *incidentfloor.RestoreTransaction, binding *hostidentity.Binding, point func(string),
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
	if err := buildRestoredBoard(cold, stage, limits, grant, binding, point); err != nil {
		return err
	}
	digest, err := recordRestoreOutput(stage, tx)
	if err != nil {
		return err
	}
	point("staged")
	if grant.Request.Mode == incidentfloor.SameComputerRebuild {
		if err := checkNoRebuildWriter(final, grant.Request.Archive.Board); err != nil {
			return err
		}
	}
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

func recordRestoreOutput(stage string, tx *incidentfloor.RestoreTransaction) (string, error) {
	if err := tx.InstallSuccessorSeed(stage); err != nil {
		return "", err
	}
	digest, err := boardbackup.RestoreImageDigest(stage)
	if err != nil {
		return "", err
	}
	return digest, tx.SetOutput(digest)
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
	cold, stage string, limits core.Limits, grant incidentfloor.RestoreGrant,
	binding *hostidentity.Binding, point func(string),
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
	// The exact signed destination host is bound after grant reservation
	// while holding the machine-authority lock.
	if request.Machine != machineid.Fingerprint() {
		return errors.New("the signed destination machine is no longer present")
	}
	if err := binding.Bind(request.Host); err != nil {
		return err
	}
	if err := placeRestoredBoard(stage, request); err != nil {
		return err
	}
	// The stage already bears the protected ledger mark. It remains
	// unservable even after dropping the extraction marker at this path.
	if err := removeRelocationFile(stage, boardbackup.RestoreMarker); err != nil {
		return err
	}
	if err := finishRelocation(stage, request.Host); err != nil {
		return err
	}
	point("placement")
	return nil
}

func placeRestoredBoard(stage string, request incidentfloor.RestoreRequest) error {
	if request.Mode == incidentfloor.SameComputerRebuild {
		intent, err := relocationIntent(stage, request.Archive.Board, request.FormerMachine, request.Machine, nil)
		if err != nil {
			return err
		}
		intent.TargetHost = request.Host
		_, err = applyRelocation(stage, request.Archive.Board, "host_id", intent)
		return err
	}
	place, err := prepareRelocation(stage, true, request.Archive.Board)
	if err != nil {
		return err
	}
	return place()
}

func checkNoRebuildWriter(final, board string) error {
	live, err := paths.LiveDaemons()
	if err != nil {
		return fmt.Errorf("cannot verify the local writer state for same-computer rebuild: %w", err)
	}
	final = paths.Canonical(final)
	for _, daemon := range live {
		id := hostidentity.ProfileBoard(daemon.Dir)
		if daemon.Unknown || id == "" || id == board || paths.Canonical(daemon.Dir) == final {
			return errors.New("a local writer may still serve this board; fence its service and supervisor before a rebuild")
		}
	}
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
	if !before.Mode().IsRegular() || before.Size() > incidentfloor.TransferLimit {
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
	return io.ReadAll(io.LimitReader(file, incidentfloor.TransferLimit+1))
}
