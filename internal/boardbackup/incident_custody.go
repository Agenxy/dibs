// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package boardbackup

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/incidentfloor"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/machineid"
	"github.com/agenxy/dibs/internal/paths"
)

const (
	custodyStateName  = "custodian-state.json"
	custodyLockName   = "custody.lock"
	custodyStateLimit = 16 << 20
)

type custodyState struct {
	Version  int                             `json:"version"`
	Machine  string                          `json:"machine"`
	Profile  string                          `json:"profile"`
	Seed     []byte                          `json:"signing_seed"`
	Boards   map[string]*custodyBoard        `json:"boards"`
	Takeover *incidentfloor.FenceAttestation `json:"takeover,omitempty"`
}

type custodyBoard struct {
	Enrollment   incidentfloor.Enrollment          `json:"enrollment"`
	Archives     []incidentfloor.Archive           `json:"received_archives"`
	Grants       []incidentfloor.RestoreGrant      `json:"issued_grants"`
	Successors   []incidentfloor.SignedSuccessor   `json:"successor_enrollments,omitempty"`
	Abandonments []incidentfloor.SignedAbandonment `json:"abandonments,omitempty"`
}

// CustodyStatus exposes the public pin and checkpoint without private state.
type CustodyStatus struct {
	Pin        string            `json:"public_pin"`
	Checkpoint string            `json:"checkpoint_sha256"`
	Active     bool              `json:"active_here"`
	Floors     map[string]uint64 `json:"reserved_floors"`
}

// InitIncidentCustodian creates a new, machine-bound offline issuer.
// The key and issuance state are one durable custody unit.
func InitIncidentCustodian(dir string) (CustodyStatus, error) {
	if err := checkCustodianLocation(dir); err != nil {
		return CustodyStatus{}, err
	}
	if err := localtransport.EnsurePrivateDirectoryLeaf(dir); err != nil {
		return CustodyStatus{}, fmt.Errorf("%w; then rerun dibs backup custody init --dir %s", err, custodyPathArg(dir))
	}
	if err := checkCustodianInitContents(dir); err != nil {
		return CustodyStatus{}, err
	}
	lockedDir, unlock, err := lockCustodian(dir)
	if err != nil {
		return CustodyStatus{}, fmt.Errorf("lock custodian directory: %w; run dibs backup custody status --dir %s "+
			"before retrying init", err, custodyPathArg(dir))
	}
	defer unlock()
	dir = lockedDir
	if err := checkCustodianInitContents(dir); err != nil {
		return CustodyStatus{}, err
	}
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return CustodyStatus{}, err
	}
	defer clear(key)
	state := custodyState{
		Version: 1, Machine: machineid.Fingerprint(), Profile: dir,
		Seed: key.Seed(), Boards: make(map[string]*custodyBoard),
	}
	defer clear(state.Seed)
	if err := state.save(dir); err != nil {
		return CustodyStatus{}, err
	}
	return state.status(dir)
}

func checkCustodianInitContents(dir string) error {
	entries, err := os.ReadDir(dir) // #nosec G304 -- validated private custodian directory.
	if err != nil {
		return fmt.Errorf("inspect custody directory: %w; check it with ls -ld %s", err, custodyPathArg(dir))
	}
	for _, entry := range entries {
		if entry.Name() == custodyStateName {
			return fmt.Errorf("custodian state already exists; run dibs backup custody status --dir %s", custodyPathArg(dir))
		}
		if entry.Name() != custodyLockName {
			return occupiedCustodianDirectory()
		}
		// An unfinished init can leave its empty lock. The lock opener verifies
		// ownership, permissions and ACL before it lets init resume.
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() || info.Size() != 0 {
			return occupiedCustodianDirectory()
		}
	}
	return nil
}

func occupiedCustodianDirectory() error {
	return errors.New("custodian directory contains files from another use; " +
		"choose a new dedicated directory with dibs backup custody init --dir NEW_DIRECTORY")
}

func custodyPathArg(path string) string {
	return "'" + strings.ReplaceAll(path, "'", "'\\''") + "'"
}

// IncidentCustodyStatus reads the current public checkpoint without activating the issuer.
func IncidentCustodyStatus(dir string) (CustodyStatus, error) {
	state, err := loadCustodian(dir)
	if err != nil {
		return CustodyStatus{}, err
	}
	defer clear(state.Seed)
	return state.status(paths.Canonical(dir))
}

// TakeOverIncidentCustody assigns an independently verified copy of the latest
// state to a new issuer. The old issuer's physical/administrative fence is an
// operator prerequisite. A stale or unknown checkpoint cannot activate.
func TakeOverIncidentCustody(dir, checkpoint string, fence incidentfloor.FenceAttestation) (CustodyStatus, error) {
	if err := fence.Validate(); err != nil {
		return CustodyStatus{}, err
	}
	dir, unlock, err := lockCustodian(dir)
	if err != nil {
		return CustodyStatus{}, err
	}
	defer unlock()
	state, err := loadCustodian(dir)
	if err != nil {
		return CustodyStatus{}, err
	}
	defer clear(state.Seed)
	status, err := state.status(dir)
	if err != nil {
		return CustodyStatus{}, err
	}
	if status.Active || checkpoint == "" || checkpoint != status.Checkpoint {
		return CustodyStatus{}, errors.New("provide the independently verified latest checkpoint and fence the former issuer")
	}
	state.Machine, state.Profile, state.Takeover = machineid.Fingerprint(), dir, &fence
	if err := state.save(dir); err != nil {
		return CustodyStatus{}, err
	}
	return state.status(dir)
}

// EnrollIncidentBoard records the initial board cut and signs the enrollment.
func EnrollIncidentBoard(
	dir string, enrollment incidentfloor.Enrollment,
) (incidentfloor.SignedEnrollment, string, error) {
	if err := enrollment.Validate(); err != nil {
		return incidentfloor.SignedEnrollment{}, "", err
	}
	var signed incidentfloor.SignedEnrollment
	checkpoint, err := withCustodian(dir, func(state *custodyState) error {
		board := state.Boards[enrollment.Source.Board]
		if board != nil && board.Enrollment != enrollment {
			return errors.New("this board already has custody enrollment; preserve its issuance history")
		}
		if board == nil {
			state.Boards[enrollment.Source.Board] = &custodyBoard{Enrollment: enrollment}
		}
		return nil
	}, func(state *custodyState) error {
		key := ed25519.NewKeyFromSeed(state.Seed)
		defer clear(key)
		var err error
		signed, err = incidentfloor.SignEnrollment(enrollment, key)
		return err
	})
	return signed, checkpoint, err
}

// CustodyArchive names the received archive and its matching signed receipt.
type CustodyArchive struct {
	Path       string
	Receipt    Receipt
	Generation uint64
}

// ReadCustodyArchiveFolder finds pairs at every depth. An unreadable entry,
// symbolic link, or incomplete pair makes the selected location unverifiable.
func ReadCustodyArchiveFolder(folder string) ([]CustodyArchive, error) {
	info, err := os.Lstat(folder)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("select a real backup folder at %q", folder)
	}
	entries, err := custodyArchivePaths(folder)
	if err != nil {
		return nil, err
	}
	return loadCustodyArchivePairs(entries)
}

func custodyArchivePaths(folder string) ([]string, error) {
	var entries []string
	err := filepath.WalkDir(folder, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return fmt.Errorf("inspect backup location %q: %w", path, err)
		}
		if entry.Type()&fs.ModeSymlink != 0 {
			return fmt.Errorf("backup location contains a symbolic link at %q", path)
		}
		if entry.IsDir() {
			return nil
		}
		if strings.HasSuffix(path, ".age") || strings.HasSuffix(path, ".age.receipt.json") {
			if !entry.Type().IsRegular() {
				return fmt.Errorf("backup entry is not a regular file at %q", path)
			}
			entries = append(entries, path)
		}
		return nil
	})
	return entries, err
}

func loadCustodyArchivePairs(entries []string) ([]CustodyArchive, error) {
	present := make(map[string]bool, len(entries))
	for _, path := range entries {
		present[path] = true
	}
	var archives []CustodyArchive
	for _, path := range entries {
		if strings.HasSuffix(path, ".age.receipt.json") {
			if !present[strings.TrimSuffix(path, ".receipt.json")] {
				return nil, fmt.Errorf("bring the encrypted archive matching %q", path)
			}
			continue
		}
		receiptPath := path + ".receipt.json"
		if !present[receiptPath] {
			return nil, fmt.Errorf("bring the signed receipt matching %q", path)
		}
		receipt, err := ReadReceipt(receiptPath)
		if err != nil {
			return nil, fmt.Errorf("intake %q: %w", path, err)
		}
		archives = append(archives, CustodyArchive{Path: path, Receipt: receipt})
	}
	if len(archives) == 0 {
		return nil, errors.New("backup folder has no archive and signed receipt pairs")
	}
	return archives, nil
}

// CustodyIntake describes the verified files read in this batch, distinct
// from the full persisted intake history used by restore previews.
type CustodyIntake struct {
	Checkpoint string
	Count      int
	Newest     []CustodyArchive
}

// RecordIncidentArchives verifies the whole supplied batch before committing
// its intake checkpoint. A receipt alone does not prove its archive arrived.
func RecordIncidentArchives(dir string, archives []CustodyArchive) (CustodyIntake, error) {
	if len(archives) == 0 {
		return CustodyIntake{}, errors.New("supply at least one encrypted archive and signed receipt")
	}
	newest := make(map[string]CustodyArchive)
	checkpoint, err := withCustodian(dir, func(state *custodyState) error {
		for _, input := range archives {
			archive, err := state.recordArchive(input)
			if err != nil {
				return fmt.Errorf("intake %q: %w", input.Path, err)
			}
			board := input.Receipt.Cut.Node
			prior := newest[board]
			priorArchive := ArchiveIdentity(prior.Receipt)
			priorArchive.Generation = prior.Generation
			if isNewerArchive(archive, priorArchive) {
				input.Generation = archive.Generation
				newest[board] = input
			}
		}
		return nil
	}, nil)
	if err != nil {
		return CustodyIntake{}, err
	}
	result := CustodyIntake{Checkpoint: checkpoint, Count: len(archives)}
	for _, board := range slices.Sorted(maps.Keys(newest)) {
		result.Newest = append(result.Newest, newest[board])
	}
	return result, nil
}

func isNewerArchive(candidate, previous incidentfloor.Archive) bool {
	if previous.Digest == "" || candidate.Generation != previous.Generation {
		return previous.Digest == "" || candidate.Generation > previous.Generation
	}
	return candidate.Serial > previous.Serial ||
		(candidate.Serial == previous.Serial && candidate.At.After(previous.At))
}

func (s *custodyState) recordArchive(input CustodyArchive) (incidentfloor.Archive, error) {
	receipt := input.Receipt
	board, err := s.board(receipt.Cut.Node)
	if err != nil {
		return incidentfloor.Archive{}, err
	}
	generation, err := board.receiptGeneration(receipt)
	if err != nil {
		return incidentfloor.Archive{}, err
	}
	if err := verifyReceivedArchive(input.Path, receipt); err != nil {
		return incidentfloor.Archive{}, err
	}
	archive := ArchiveIdentity(receipt)
	archive.Generation = generation
	if err := archive.Validate(); err != nil {
		return incidentfloor.Archive{}, err
	}
	for _, known := range board.Archives {
		if known == archive {
			return archive, nil
		}
		if known.Generation == generation && known.Serial == archive.Serial && known.Head != archive.Head {
			return incidentfloor.Archive{}, errors.New(
				"conflicting ledger head at that generation and serial; resolve the fork offline")
		}
	}
	board.Archives = append(board.Archives, archive)
	return archive, nil
}

func verifyReceivedArchive(path string, receipt Receipt) error {
	file, err := os.Open(path) // #nosec G304 -- operator-selected ciphertext archive
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() != receipt.Bytes || receipt.Bytes == math.MaxInt64 {
		return errors.New("received ciphertext length does not match the signed receipt")
	}
	sum := sha256.New()
	n, err := io.Copy(sum, io.LimitReader(file, receipt.Bytes+1))
	if err != nil {
		return err
	}
	if n != receipt.Bytes || hex.EncodeToString(sum.Sum(nil)) != receipt.SHA256 {
		return errors.New("received ciphertext digest does not match the signed receipt")
	}
	return nil
}

// RestoreChoice compares the selected backup with the newest verified receipt.
type RestoreChoice struct {
	Selected         incidentfloor.Archive `json:"selected"`
	Newest           incidentfloor.Archive `json:"newest_verified"`
	Older            bool                  `json:"explicit_older_cut_required"`
	LatestGeneration uint64                `json:"latest_reserved_generation"`
	HasLatestBackup  bool                  `json:"latest_generation_has_recorded_backup"`
	Lineage          string                `json:"lineage_note,omitempty"`
}

// PreviewIncidentRestore reads the latest archive selection without reserving a grant.
func PreviewIncidentRestore(dir string, request incidentfloor.RestoreRequest) (RestoreChoice, error) {
	state, err := loadCustodian(dir)
	if err != nil {
		return RestoreChoice{}, err
	}
	defer clear(state.Seed)
	board, err := state.board(request.Archive.Board)
	if err != nil {
		return RestoreChoice{}, err
	}
	return board.choice(request)
}

func (b *custodyBoard) choice(request incidentfloor.RestoreRequest) (RestoreChoice, error) {
	if err := request.Validate(); err != nil {
		return RestoreChoice{}, err
	}
	var known bool
	var newest incidentfloor.Archive
	for _, archive := range b.Archives {
		known = known || archive == request.Archive
		if isNewerArchive(archive, newest) {
			newest = archive
		}
	}
	if !known {
		return RestoreChoice{}, errors.New("record the received archive before authorizing restore")
	}
	latest := b.highWater()
	return RestoreChoice{
		Selected: request.Archive, Newest: newest, LatestGeneration: latest,
		Older:           newest != request.Archive || request.Archive.Generation < latest,
		HasLatestBackup: newest.Generation == latest,
		Lineage:         b.olderLineageNote(request.Archive),
	}, nil
}

// CustodyAuthorization carries the offline evidence required to issue a grant.
type CustodyAuthorization struct {
	Archive, Identity string
	Incident          string
	Checkpoint        string
	Receipt           Receipt
	Request           incidentfloor.RestoreRequest
	AcceptOlder       bool
	AbandonGeneration uint64
	Fence, Previous   incidentfloor.FenceAttestation
	Retirement        *incidentfloor.Retirement
	CredentialReview  string
}

// AuthorizeIncidentRestore independently re-extracts the archive in custody.
// Only a grant for those staged bytes may be reserved and signed.
func AuthorizeIncidentRestore(
	ctx context.Context, dir string, a CustodyAuthorization,
) (incidentfloor.SignedRestore, string, error) {
	if a.Incident != incidentfloor.OrdinaryLoss {
		return incidentfloor.SignedRestore{}, "", errors.New("ordinary recovery requires --incident ordinary-loss; " +
			"use incident recovery for suspected compromise")
	}
	var unsigned incidentfloor.RestoreGrant
	var abandonedCheckpoint string
	var signed incidentfloor.SignedRestore
	checkpoint, err := withCustodian(dir, func(state *custodyState) error {
		return reserveCheckedGrant(ctx, dir, state, a, &unsigned, &abandonedCheckpoint)
	}, func(state *custodyState) error {
		// The issuance state has been fsynced before any signature is made.
		key := ed25519.NewKeyFromSeed(state.Seed)
		defer clear(key)
		var err error
		signed, err = incidentfloor.SignRestore(unsigned, key)
		return err
	})
	if checkpoint == "" {
		checkpoint = abandonedCheckpoint
	}
	return signed, checkpoint, err
}

func reserveCheckedGrant(
	ctx context.Context, dir string, state *custodyState, a CustodyAuthorization,
	out *incidentfloor.RestoreGrant, abandonedCheckpoint *string,
) error {
	if err := state.requireCheckpoint(a.Checkpoint); err != nil {
		return err
	}
	board, err := state.board(a.Request.Archive.Board)
	if err != nil {
		return err
	}
	key := ed25519.NewKeyFromSeed(state.Seed)
	defer clear(key)
	grant, reuse, err := board.reserve(a, key)
	if err != nil {
		return err
	}
	if err := grant.CheckTransferSize(); err != nil {
		return err
	}
	if err := verifyCustodyImage(ctx, dir, board, a); err != nil {
		return err
	}
	if !reuse {
		if err := persistAbandonment(state, board, grant, key, abandonedCheckpoint); err != nil {
			return err
		}
		board.Grants = append(board.Grants, grant)
	}
	*out = grant
	return nil
}

func (b *custodyBoard) reserve(
	a CustodyAuthorization, key ed25519.PrivateKey,
) (incidentfloor.RestoreGrant, bool, error) {
	choice, err := b.choice(a.Request)
	if err != nil {
		return incidentfloor.RestoreGrant{}, false, err
	}
	n := len(b.Grants)
	if n > 0 && b.Grants[n-1].Request == a.Request {
		grant, err := b.retryGrant(a)
		return grant, true, err
	}
	if choice.Older && !a.AcceptOlder {
		return incidentfloor.RestoreGrant{}, false, fmt.Errorf(
			"selected generation %d serial %d; newest recorded generation %d serial %d: "+
				"changes after the selected cut are lost; use --accept-older-cut to explicitly accept it",
			choice.Selected.Generation, choice.Selected.Serial, choice.Newest.Generation, choice.Newest.Serial)
	}
	if err := b.checkNextChallenge(a); err != nil {
		return incidentfloor.RestoreGrant{}, false, err
	}
	abandoned, err := b.nextGrantAbandonment(a, key)
	if err != nil {
		return incidentfloor.RestoreGrant{}, false, err
	}
	prior := b.highWater()
	if prior == math.MaxUint64 || a.Request.SourceFloor.Number > prior {
		return incidentfloor.RestoreGrant{}, false, errors.New("restore floor exceeds trusted custody history")
	}
	var binding [16]byte
	if _, err := rand.Read(binding[:]); err != nil {
		return incidentfloor.RestoreGrant{}, false, err
	}
	g := incidentfloor.RestoreGrant{
		Version: 1, Incident: a.Incident, Request: a.Request, Newest: choice.Newest,
		AcceptOlder: choice.Older, PriorNumber: prior, Fence: a.Fence, Retirement: a.Retirement,
		CredentialReview: a.CredentialReview,
		Floor:            core.IncidentFloor{Number: prior + 1, Binding: hex.EncodeToString(binding[:])},
		Issued:           time.Now().UTC(),
	}
	g.Abandoned = abandoned
	if n > 0 && abandoned == nil {
		g.PreviousFence = &a.Previous
	}
	return g, false, g.Validate()
}

func sameRetirement(a, b *incidentfloor.Retirement) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func (b *custodyBoard) checkNextChallenge(a CustodyAuthorization) error {
	if a.Request.SuccessorSigner == "" || b.hasSigner(a.Request.SuccessorSigner) {
		return errors.New("prepare a replacement request with a new generation-specific backup signer")
	}
	for _, grant := range b.Grants {
		if grant.Request.Challenge == a.Request.Challenge {
			if b.abandoned(grant.Floor.Number) != nil {
				return errors.New("this restore grant was abandoned; prepare a new destination request")
			}
			return errors.New("challenge was already used; have the replacement generate a fresh one")
		}
		if grant.Request.SuccessorSigner == a.Request.SuccessorSigner {
			return errors.New("prepare a replacement with a signer unused by any earlier grant")
		}
	}
	return nil
}

func verifyCustodyImage(ctx context.Context, dir string, b *custodyBoard, a CustodyAuthorization) error {
	generation := a.Request.Archive.Generation
	signer, machineID, err := b.backupAuthority(generation)
	if err != nil {
		return err
	}
	if err := VerifyReceipt(a.Receipt, signer); err != nil {
		return err
	}
	archive := ArchiveIdentity(a.Receipt)
	archive.Generation = generation
	if archive != a.Request.Archive {
		return errors.New("selected receipt is not the requested archive")
	}
	work, err := os.MkdirTemp(dir, ".custody-verify-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(work) }() // #nosec G703 -- private directory created above
	stage := filepath.Join(work, "verified-image")
	cut, err := Restore(ctx, a.Archive, a.Identity, a.Receipt, stage)
	if err != nil {
		return err
	}
	machine, err := localtransport.ReadPrivateSingleFile(filepath.Join(stage, "machine"))
	if err != nil {
		return err
	}
	archivedMachine := strings.TrimSpace(string(machine))
	if archivedMachine != machineID {
		return errors.New("verified archive does not record the enrolled backup computer")
	}
	if a.Request.Mode == incidentfloor.SameComputerRebuild && a.Request.FormerMachine != archivedMachine {
		return errors.New("verified archive does not record the same computer named in the rebuild request")
	}
	hash, err := RestoreImageDigest(stage)
	if err != nil {
		return err
	}
	if err := incidentfloor.CheckRestoredImage(stage, cut.Limits, a.Request, hash); err != nil {
		return err
	}
	if enrolled := b.successor(generation); enrolled != nil &&
		a.Request.SourceFloor != enrolled.Enrollment.Ready.Receipt.Floor {
		return errors.New("archive protection floor does not match the enrolled backup signer")
	}
	return nil
}

func (b *custodyBoard) highWater() uint64 {
	if len(b.Grants) == 0 {
		return 0
	}
	return b.Grants[len(b.Grants)-1].Floor.Number
}

func (s *custodyState) board(id string) (*custodyBoard, error) {
	b := s.Boards[id]
	if b == nil {
		return nil, errors.New("enroll this board on the active custodian before accepting backups")
	}
	return b, nil
}

func checkCustodianLocation(dir string) error {
	if !filepath.IsAbs(dir) || machineid.Fingerprint() == "" {
		return errors.New("select an absolute private custody directory on a machine with a stable identity")
	}
	return nil
}

func lockCustodian(dir string) (string, func(), error) {
	if err := checkCustodianLocation(dir); err != nil {
		return "", nil, err
	}
	dir = paths.Canonical(dir)
	if err := localtransport.CheckDirectoryBoundary(dir); err != nil {
		return "", nil, err
	}
	if err := rejectBoardCustodian(dir); err != nil {
		return "", nil, err
	}
	lock, err := localtransport.OpenPrivateLock(filepath.Join(dir, custodyLockName))
	if err != nil {
		return "", nil, err
	}
	if err := paths.LockExclusive(lock, false); err != nil {
		_ = lock.Close()
		return "", nil, err
	}
	return dir, func() { _ = paths.UnlockAndClose(lock) }, nil
}

func rejectBoardCustodian(dir string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	for _, name := range []string{"node_id", "ledger.jsonl", "key", "local.secret", RestoreMarker} {
		if _, err := root.Lstat(name); !errors.Is(err, os.ErrNotExist) {
			return errors.New("keep the offline issuer in a dedicated private directory outside the board")
		}
	}
	return nil
}

func withCustodian(dir string, apply, afterCommit func(*custodyState) error) (string, error) {
	dir, unlock, err := lockCustodian(dir)
	if err != nil {
		return "", err
	}
	defer unlock()
	state, err := loadCustodian(dir)
	if err != nil {
		return "", err
	}
	defer clear(state.Seed)
	if !state.active(dir) {
		return "", errors.New("this is a cold copy; fence the old issuer and verify the latest checkpoint before taking over")
	}
	if err := apply(&state); err != nil {
		return "", err
	}
	if err := state.save(dir); err != nil {
		return "", err
	}
	checkpoint, err := state.checkpoint()
	if err != nil {
		return "", err
	}
	if afterCommit != nil {
		return checkpoint, afterCommit(&state)
	}
	return checkpoint, nil
}

func loadCustodian(dir string) (custodyState, error) {
	var s custodyState
	if err := localtransport.CheckDirectoryBoundary(dir); err != nil {
		return s, err
	}
	path := filepath.Join(dir, custodyStateName)
	if err := localtransport.PrivateFile(path, false); err != nil {
		return s, err
	}
	if err := readSmallJSON(path, custodyStateLimit, &s); err != nil {
		clear(s.Seed)
		return custodyState{}, err
	}
	if s.Version != 1 || len(s.Seed) != ed25519.SeedSize || s.Boards == nil || !filepath.IsAbs(s.Profile) ||
		strings.TrimSpace(s.Machine) == "" {
		clear(s.Seed)
		return custodyState{}, errors.New("invalid offline custody state")
	}
	if err := s.checkHistory(); err != nil {
		clear(s.Seed)
		return custodyState{}, err
	}
	return s, nil
}

func (s *custodyState) checkHistory() error {
	for id, board := range s.Boards {
		if board == nil || board.Enrollment.Source.Board != id || board.Enrollment.Validate() != nil {
			return errors.New("custody history has an invalid board enrollment")
		}
		known := make(map[incidentfloor.Archive]bool, len(board.Archives))
		for _, archive := range board.Archives {
			if archive.Board != id || archive.Validate() != nil ||
				archive.Generation != 0 && board.successor(archive.Generation) == nil {
				return errors.New("custody history has an invalid archive entry")
			}
			known[archive] = true
		}
		if err := checkCustodyGrants(id, board.Grants, known); err != nil {
			return err
		}
		if err := board.checkAbandonmentHistory(s.Seed); err != nil {
			return err
		}
		if err := board.checkSuccessorHistory(s.Seed); err != nil {
			return err
		}
	}
	return nil
}

func checkCustodyGrants(
	id string, grants []incidentfloor.RestoreGrant, known map[incidentfloor.Archive]bool,
) error {
	var prior uint64
	seen := make(map[string]bool, len(grants))
	for _, grant := range grants {
		archive, challenge := grant.Request.Archive, grant.Request.Challenge
		if grant.PriorNumber != prior || grant.Floor.Number != prior+1 || archive.Board != id ||
			!known[archive] || !known[grant.Newest] || seen[challenge] || grant.Validate() != nil {
			return errors.New("custody history has a missing or inconsistent issuance; do not promote the spare")
		}
		prior = grant.Floor.Number
		seen[challenge] = true
	}
	return nil
}

func (s *custodyState) active(dir string) bool {
	return s.Machine == machineid.Fingerprint() && s.Profile == dir
}

func (s *custodyState) requireCheckpoint(checkpoint string) error {
	current, err := s.checkpoint()
	if err != nil {
		return err
	}
	if checkpoint != current {
		return errors.New("supply --checkpoint matching the independently retained current custody checkpoint; " +
			"reconcile any mismatch")
	}
	return nil
}

func (s *custodyState) checkpoint() (string, error) {
	raw, err := json.Marshal(s)
	if err != nil {
		return "", err
	}
	defer clear(raw)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

func (s *custodyState) status(dir string) (CustodyStatus, error) {
	checkpoint, err := s.checkpoint()
	if err != nil {
		return CustodyStatus{}, err
	}
	key := ed25519.NewKeyFromSeed(s.Seed)
	defer clear(key)
	result := CustodyStatus{
		Pin:        base64.StdEncoding.EncodeToString(key.Public().(ed25519.PublicKey)),
		Checkpoint: checkpoint, Active: s.active(dir), Floors: make(map[string]uint64, len(s.Boards)),
	}
	for id, board := range s.Boards {
		result.Floors[id] = board.highWater()
	}
	return result, nil
}

func (s *custodyState) save(dir string) error {
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	defer clear(data)
	if len(data) > custodyStateLimit {
		return errors.New("custody inventory is full; preserve the latest state and stop issuing")
	}
	tmp, err := os.CreateTemp(dir, ".custody-checkpoint-")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }() // #nosec G703 -- generated private file
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Sync()
	}
	if err = errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	// #nosec G703 -- fixed name inside the checked custodian directory
	if err := os.Rename(tmp.Name(), filepath.Join(dir, custodyStateName)); err != nil {
		return err
	}
	return SyncDir(dir)
}
