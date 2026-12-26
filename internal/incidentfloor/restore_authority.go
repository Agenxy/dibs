// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package incidentfloor

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/ledger"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/machineid"
	"github.com/agenxy/dibs/internal/paths"
)

const (
	custodied        = "custodian-enrolled"
	restoreRequested = "restore-requested"
	restoreApplying  = "restore-applying"
)

// Custodian is the local pin and corresponding signed initial enrollment.
type Custodian struct {
	Pin        string           `json:"pin"`
	Enrollment SignedEnrollment `json:"enrollment"`
}

// Recovery retains the active challenge and exact grant/publication digests.
type Recovery struct {
	Request      RestoreRequest   `json:"request"`
	GrantDigest  string           `json:"grant_sha256,omitempty"`
	OutputDigest string           `json:"published_image_sha256,omitempty"`
	Successor    *SignedSuccessor `json:"successor,omitempty"`
}

// Verify authenticates the signed enrollment against the operator-supplied pin.
func (c Custodian) Verify() error {
	return c.Enrollment.Verify(c.Pin)
}

func validateCustodyRecord(rec Record) error {
	if rec.Custody == nil || rec.Custody.Enrollment.Enrollment.Source.Board != rec.Board {
		return errors.New("invalid outside custody or recovery record")
	}
	if err := rec.Custody.Verify(); err != nil {
		return err
	}
	if rec.Recovery == nil {
		return validateEnrollmentPhase(rec)
	}
	if err := validateRecoveryPhase(rec); err != nil {
		return err
	}
	return validateInstalledSuccessor(rec)
}

func validateEnrollmentPhase(rec Record) error {
	switch rec.Phase {
	case custodied, ready:
		if rec.Conversion == nil {
			return nil
		}
	case converting:
		if rec.Conversion != nil && rec.Custody.Enrollment.Enrollment.Source == rec.Conversion.Cut {
			return validateConversionRecord(rec)
		}
	}
	return errors.New("outside custody enrollment has an invalid phase")
}

func validateRecoveryPhase(rec Record) error {
	if rec.Conversion != nil {
		return errors.New("restore authority cannot also carry a pending conversion")
	}
	r := rec.Recovery
	if r == nil || r.Request.Archive.Board != rec.Board || r.Request.KeyID != rec.KeyID ||
		r.Request.Machine != rec.Machine {
		return errors.New("invalid outside restore challenge or installation")
	}
	if err := r.Request.Validate(); err != nil {
		return err
	}
	switch rec.Phase {
	case restoreRequested:
		if r.GrantDigest == "" && r.OutputDigest == "" && rec.Floor == r.Request.SourceFloor {
			return nil
		}
	case restoreApplying, ready:
		return validateReservedRecovery(rec, r)
	}
	return errors.New("invalid outside protected restore phase")
}

// CustodyEnrollmentStatus verifies the local authority and reports its custody
// enrollment without returning the pin, key, or private record.
func CustodyEnrollmentStatus(dir string) (string, error) {
	s, err := ForProfile(dir)
	if err != nil {
		return "", err
	}
	rec, err := s.Load()
	if err != nil {
		return "", err
	}
	if rec.Phase != ready {
		return "", errors.New("outside incident authority is not ready")
	}
	switch {
	case rec.Custody == nil:
		return "missing", nil
	case rec.Recovery != nil && rec.Recovery.Successor == nil:
		return "successor-pending", nil
	default:
		return "enrolled", nil
	}
}

func (s Store) custodyStore() Store {
	s.path += ".custody"
	return s
}

func validateReservedRecovery(rec Record, r *Recovery) error {
	if !hexDigest(r.GrantDigest, 64) || rec.Floor.Number <= r.Request.SourceFloor.Number {
		return errors.New("invalid reserved grant digest or floor")
	}
	if r.OutputDigest == "" && rec.Phase == restoreApplying {
		return nil
	}
	if !hexDigest(r.OutputDigest, 64) {
		return errors.New("invalid protected restore output digest")
	}
	return nil
}

// InspectProtectedEnrollmentCut measures a stopped generation-zero board
// whose original outside authority still matches. This receipt enrolls
// custody for genesis; it cannot authorize a legacy conversion.
func InspectProtectedEnrollmentCut(dir string, limits core.Limits) (Cut, error) {
	if err := rejectRestore(dir); err != nil {
		return Cut{}, err
	}
	s, err := ForProfile(dir)
	if err != nil {
		return Cut{}, err
	}
	rec, err := s.Load()
	if err != nil {
		return Cut{}, err
	}
	if rec.Phase != ready || rec.Floor.Number != 0 || rec.Recovery != nil {
		return Cut{}, errors.New("initial custody enrollment requires the original ready generation-zero board")
	}
	observed, err := observeCut(dir, limits, 0)
	if err != nil {
		return Cut{}, err
	}
	if observed.floor == nil || *observed.floor != rec.Floor || observed.KeyID != rec.KeyID ||
		observed.Board != rec.Board || observed.Machine != rec.Machine {
		return Cut{}, errors.New("stopped board does not match its original protected authority")
	}
	return observed.Cut, observed.validate()
}

// InstallCustody enrolls either a planned conversion or an already initialized
// protected genesis. Hold the stopped board's writer lock.
func InstallCustody(dir string, limits core.Limits, custody Custodian) error {
	if err := custody.Verify(); err != nil {
		return err
	}
	e := custody.Enrollment.Enrollment
	if machineid.Fingerprint() != e.BackupHub {
		return errors.New("signed custody enrollment names a different serving computer for backups")
	}
	s, err := ForProfile(dir)
	if err != nil {
		return err
	}
	exists, err := s.Exists()
	if err != nil {
		return err
	}
	if exists {
		return installProtectedCustody(s, limits, custody)
	}
	if err := CheckCustodyCut(dir, limits, e.Source); err != nil {
		return err
	}
	return InstallConversionCustody(dir, e.Source, custody)
}

func installProtectedCustody(s Store, limits core.Limits, custody Custodian) error {
	rec, err := s.Load()
	if err != nil {
		return err
	}
	if rec.Phase != ready || rec.Floor.Number != 0 || rec.Recovery != nil {
		return errors.New("initial custody enrollment requires the original ready generation-zero board")
	}
	if rec.Custody != nil {
		if rec.Custody.Pin != custody.Pin || rec.Custody.Enrollment.Enrollment != custody.Enrollment.Enrollment {
			return errors.New("custodian already pinned for this profile; use the owner recovery procedure")
		}
		return nil
	}
	cut, err := InspectProtectedEnrollmentCut(s.profile, limits)
	if err != nil {
		return err
	}
	if cut != custody.Enrollment.Enrollment.Source {
		return errors.New("signed custody enrollment does not match the stopped protected board")
	}
	rec.Custody = &custody
	return s.write(rec, true)
}

// InstallConversionCustody adds independently pinned custody while the board is
// still stopped and unnumbered. Hold the board writer lock.
func InstallConversionCustody(dir string, cut Cut, custody Custodian) error {
	if err := custody.Verify(); err != nil {
		return err
	}
	if custody.Enrollment.Enrollment.Source != cut {
		return errors.New("signed custody enrollment does not match the actual stopped-source cut")
	}
	if machineid.Fingerprint() != custody.Enrollment.Enrollment.BackupHub {
		return errors.New("signed custody enrollment names a different serving computer for backups")
	}
	store, err := ForProfile(dir)
	if err != nil {
		return err
	}
	s := store.custodyStore()
	exists, err := s.Exists()
	if err != nil {
		return err
	}
	if exists {
		rec, err := s.Load()
		if err != nil {
			return err
		}
		if rec.Custody.Pin != custody.Pin || rec.Custody.Enrollment.Enrollment != custody.Enrollment.Enrollment {
			return errors.New("custodian already pinned for this profile; use the owner recovery procedure")
		}
		return nil
	}
	if err := s.initializeStore(); err != nil {
		return err
	}
	return s.write(Record{
		Version: 1, Phase: custodied, Profile: s.profile, Machine: machineid.Fingerprint(),
		Board: cut.Board, Floor: core.IncidentFloor{Binding: cut.KeyID[:32]}, Custody: &custody,
	}, false)
}

// conversionCustody loads the prepared pin and enrolled source cut before a
// conversion may create incident authority.
func (s Store) conversionCustody(cut Cut) (*Custodian, error) {
	rec, err := s.custodyStore().Load()
	if err != nil {
		return nil, fmt.Errorf("install the independently pinned signed custody enrollment before conversion: %w", err)
	}
	if rec.Phase != custodied || rec.Custody.Enrollment.Enrollment.Source != cut ||
		rec.Custody.Enrollment.Enrollment.BackupHub != rec.Machine {
		return nil, errors.New("custody enrollment does not authorize this stopped-source cut")
	}
	return rec.Custody, nil
}

// RestoreCut verifies the authenticated snapshot and ledger and returns the
// existing protection floor and key identity. A legacy backup is ineligible.
func RestoreCut(dir string, limits core.Limits, archive Archive) (core.IncidentFloor, string, error) {
	observed, err := observeCut(dir, limits, 0)
	if err != nil {
		return core.IncidentFloor{}, "", err
	}
	if observed.Board != archive.Board || observed.Serial != archive.Serial ||
		observed.Head != archive.Head || observed.floor == nil || observed.floor.Number != archive.Generation {
		return core.IncidentFloor{}, "", errors.New(
			"restored data does not replay to the selected protected archive and signer generation")
	}
	return *observed.floor, observed.KeyID, nil
}

// CheckRestoredImage verifies the exact copied data, replay floor and key.
func CheckRestoredImage(dir string, limits core.Limits, request RestoreRequest, digest string) error {
	if digest != request.Image {
		return errors.New("verified archive image does not match the complete destination staging image")
	}
	floor, key, err := RestoreCut(dir, limits, request.Archive)
	if err != nil {
		return err
	}
	if floor != request.SourceFloor || key != request.KeyID {
		return errors.New("staged key or incident generation does not match the verified archive")
	}
	return nil
}

// CheckRestoreStartup refuses an incomplete outside transaction before
// startup can create the destination or change its staged image. Ordinary
// legacy profiles without outside storage still follow their usual path.
func CheckRestoreStartup(dir string) error {
	s, err := ForProfile(dir)
	if errors.Is(err, errNoOutsideStore) || errors.Is(err, errStoreInsideBoard) {
		return nil
	}
	if err != nil {
		return err
	}
	exists, err := s.Exists()
	if err != nil || !exists {
		return err
	}
	rec, err := s.Load()
	if err != nil {
		return err
	}
	if rec.Phase == restoreRequested || rec.Phase == restoreApplying {
		return errors.New("outside incident generation is not committed; retry the exact signed restore grant")
	}
	return nil
}

// PrepareRestore seals a fresh destination-only challenge. It never touches
// the staged board or binds a host. The caller has verified the cold image.
func PrepareRestore(final string, custody Custodian, image RestoreRequest) (RestoreRequest, error) {
	if err := custody.Verify(); err != nil {
		return RestoreRequest{}, err
	}
	if custody.Enrollment.Enrollment.Source.Board != image.Archive.Board {
		return RestoreRequest{}, errors.New("signed custody enrollment names a different board")
	}
	if err := requireUnusedRestorePath(final); err != nil {
		return RestoreRequest{}, err
	}
	s, err := ForProfile(final)
	if err != nil {
		return RestoreRequest{}, err
	}
	if err := s.initializeStore(); err != nil {
		return RestoreRequest{}, err
	}
	unlock, err := s.lockRestore()
	if err != nil {
		return RestoreRequest{}, err
	}
	defer unlock()
	exists, err := s.Exists()
	if err != nil {
		return RestoreRequest{}, err
	}
	if exists {
		return s.reuseRestoreChallenge(custody, image)
	}
	var nonce [64]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return RestoreRequest{}, err
	}
	image.Installation = hex.EncodeToString(nonce[:16])
	image.Challenge = hex.EncodeToString(nonce[16:48])
	if image.Host == "" {
		image.Host = hex.EncodeToString(nonce[48:])
	}
	image.Machine = machineid.Fingerprint()
	image.SuccessorSigner, err = s.prepareSuccessorSeed()
	if err != nil {
		return RestoreRequest{}, err
	}
	if err := image.Validate(); err != nil {
		return RestoreRequest{}, err
	}
	rec := Record{
		Version: 1, Phase: restoreRequested, Profile: s.profile, Machine: image.Machine, Board: image.Archive.Board,
		Floor: image.SourceFloor, KeyID: image.KeyID, Custody: &custody, Recovery: &Recovery{Request: image},
	}
	return image, s.write(rec, false)
}

func requireUnusedRestorePath(final string) error {
	if !filepath.IsAbs(final) {
		return errors.New("select an absolute unused destination board path")
	}
	if err := localtransport.CheckDirectoryBoundary(filepath.Dir(final)); err != nil {
		return err
	}
	if _, err := os.Lstat(final); !errors.Is(err, fs.ErrNotExist) {
		return errors.New("the destination already exists or cannot be inspected; leave it cold and select a fresh path")
	}
	return nil
}

func (s Store) reuseRestoreChallenge(custody Custodian, image RestoreRequest) (RestoreRequest, error) {
	rec, err := s.Load()
	if err != nil {
		return RestoreRequest{}, err
	}
	if rec.Phase != restoreRequested || rec.Custody.Pin != custody.Pin ||
		rec.Custody.Enrollment.Enrollment != custody.Enrollment.Enrollment {
		return RestoreRequest{}, errors.New("destination already has incident authority; " +
			"keep it and inspect the pending recovery")
	}
	r := rec.Recovery.Request
	image.Installation, image.Challenge, image.Machine = r.Installation, r.Challenge, r.Machine
	image.SuccessorSigner = r.SuccessorSigner
	if image.Host == "" && !r.ReuseHost {
		image.Host = r.Host
	}
	if r != image {
		return RestoreRequest{}, errors.New("retry with the same verified cold image")
	}
	return r, nil
}

// OpenRestore confirms a grant against the private installation and its
// current local floor before any destination mutation. Lock repeats it.
func OpenRestore(dir string, signed SignedRestore) (*RestoreTransaction, error) {
	s, err := ForProfile(dir)
	if err != nil {
		return nil, err
	}
	rec, err := s.Load()
	if err != nil {
		return nil, fmt.Errorf("prepare a fresh private restore challenge on this installation: %w", err)
	}
	if rec.Recovery == nil {
		return nil, errors.New("no restore challenge for this destination")
	}
	if err := signed.Verify(rec.Custody.Pin); err != nil {
		return nil, err
	}
	g := signed.Grant
	if g.Request != rec.Recovery.Request {
		return nil, errors.New("signed grant does not match this installation's active restore request")
	}
	if rec.Phase == restoreRequested && g.Floor.Number <= rec.Floor.Number {
		return nil, errors.New("restore grant does not advance the local incident floor")
	}
	if rec.Phase != restoreRequested && (rec.Floor != g.Floor || rec.Recovery.GrantDigest != signed.Digest()) {
		return nil, errors.New("only the exact locally recorded restore grant may be retried")
	}
	return &RestoreTransaction{store: s, record: rec, signed: signed}, nil
}

// RestoreTransaction manages one verified grant through durable publication.
type RestoreTransaction struct {
	store  Store
	record Record
	signed SignedRestore
}

// Lock excludes other completions and repeats grant admission.
func (t *RestoreTransaction) Lock() (func(), error) {
	unlock, err := t.store.lockRestore()
	if err != nil {
		return nil, err
	}
	txn, err := OpenRestore(t.store.profile, t.signed)
	if err != nil {
		unlock()
		return nil, err
	}
	t.record = txn.record
	return unlock, nil
}

func (s Store) lockRestore() (func(), error) {
	if err := s.checkBoundary(); err != nil {
		return nil, err
	}
	file, err := localtransport.OpenPrivateLock(s.path + ".lock")
	if err != nil {
		return nil, err
	}
	if err := paths.LockExclusive(file, false); err != nil {
		_ = file.Close()
		return nil, err
	}
	return func() { _ = paths.UnlockAndClose(file) }, nil
}

// Reserved reports whether a prior attempt acquired this exact grant.
func (t *RestoreTransaction) Reserved() bool { return t.record.Phase != restoreRequested }

// Committed reports whether this exact grant already published a board.
func (t *RestoreTransaction) Committed() bool { return t.record.Phase == ready }

// Reserve is called under the outside and source locks after the complete
// input image is checked again. A partial operation remains cold.
func (t *RestoreTransaction) Reserve() error {
	if t.record.Phase != restoreRequested {
		return nil
	}
	t.record.Phase, t.record.Floor = restoreApplying, t.signed.Grant.Floor
	t.record.Recovery.GrantDigest = t.signed.Digest()
	return t.store.write(t.record, true)
}

// SetOutput records the exact replacement before it can appear at the final
// path. A restart can verify a published result or rebuild it from the source.
func (t *RestoreTransaction) SetOutput(digest string) error {
	if t.record.Phase != restoreApplying || !hexDigest(digest, 64) {
		return errors.New("reserve the signed restore grant before publishing the verified replacement")
	}
	if expected := t.record.Recovery.OutputDigest; expected != "" && expected != digest {
		return errors.New("retry did not reproduce the previously verified replacement")
	}
	t.record.Recovery.OutputDigest = digest
	return t.store.write(t.record, true)
}

// Commit checks the renamed image and its actual ledger under the new
// writer lock. The used challenge remains bound to this exact grant.
func (t *RestoreTransaction) Commit(dir string, limits core.Limits, digest string) error {
	if t.record.Phase == restoreRequested || t.record.Recovery.OutputDigest == "" ||
		t.record.Recovery.OutputDigest != digest {
		return errors.New("published replacement does not match the verified recovery image")
	}
	if err := rejectRestore(dir); err != nil {
		return err
	}
	result, err := observeCut(dir, limits, t.signed.Grant.Request.Archive.Serial)
	if err != nil {
		return err
	}
	g := t.signed.Grant
	if result.Board != g.Request.Archive.Board || result.KeyID != g.Request.KeyID ||
		result.Serial != g.Request.Archive.Serial+1 || result.previous != g.Request.Archive.Head ||
		result.lastKind != core.OpRecordIncidentFloor || result.floor == nil || *result.floor != g.Floor ||
		result.Machine != g.Request.Machine {
		return errors.New("published replacement is not the signed successor of the selected backup cut")
	}
	if err := t.finishSuccessorSeed(dir); err != nil {
		return err
	}
	t.record.Phase = ready
	return t.store.write(t.record, true)
}

// WriteRecoveredFloor appends to a private disposable stage only. The caller
// already checked the copied bytes and holds the stage writer lock.
func WriteRecoveredFloor(dir string, limits core.Limits, grant RestoreGrant) error {
	floor, id, err := RestoreCut(dir, limits, grant.Request.Archive)
	if err != nil {
		return err
	}
	if floor != grant.Request.SourceFloor || id != grant.Request.KeyID {
		return errors.New("working stage no longer matches the signed restore input")
	}
	key, err := ledger.LoadKey(filepath.Join(dir, "key"))
	if err != nil {
		return err
	}
	journal, err := ledger.Open(filepath.Join(dir, "ledger.jsonl"), grant.Request.Archive.Board, key)
	if err != nil {
		return err
	}
	state := core.NewState(grant.Request.Archive.Board, limits)
	_, err = journal.Replay(state)
	if err == nil {
		op := &core.Op{Kind: core.OpRecordIncidentFloor, IncidentFloor: grant.Floor, IncidentOffline: true}
		err = applyFloor(journal, state, op, grant.Issued)
	}
	return errors.Join(err, journal.Close())
}
