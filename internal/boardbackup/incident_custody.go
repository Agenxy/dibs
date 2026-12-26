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
	"math"
	"os"
	"path/filepath"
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
	Enrollment incidentfloor.Enrollment     `json:"enrollment"`
	Archives   []incidentfloor.Archive      `json:"received_archives"`
	Grants     []incidentfloor.RestoreGrant `json:"issued_grants"`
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
	dir, unlock, err := lockCustodian(dir)
	if err != nil {
		return CustodyStatus{}, err
	}
	defer unlock()
	if _, err := os.Lstat(filepath.Join(dir, custodyStateName)); !errors.Is(err, os.ErrNotExist) {
		return CustodyStatus{}, errors.New("custodian state already exists or cannot be inspected")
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
func EnrollIncidentBoard(dir string, enrollment incidentfloor.Enrollment) (incidentfloor.SignedEnrollment, error) {
	if err := enrollment.Validate(); err != nil {
		return incidentfloor.SignedEnrollment{}, err
	}
	var signed incidentfloor.SignedEnrollment
	err := withCustodian(dir, func(state *custodyState) error {
		board := state.Boards[enrollment.Source.Board]
		if board != nil && board.Enrollment != enrollment {
			return errors.New("this board already has custody enrollment; preserve its issuance history")
		}
		if board == nil {
			state.Boards[enrollment.Source.Board] = &custodyBoard{Enrollment: enrollment}
		}
		key := ed25519.NewKeyFromSeed(state.Seed)
		defer clear(key)
		var err error
		signed, err = incidentfloor.SignEnrollment(enrollment, key)
		return err
	})
	return signed, err
}

// RecordIncidentArchive records the exact verified receipt when the encrypted
// archive is received. A receipt alone does not prove the archive was received.
func RecordIncidentArchive(dir, path string, receipt Receipt) error {
	return withCustodian(dir, func(state *custodyState) error {
		board, err := state.board(receipt.Cut.Node)
		if err != nil {
			return err
		}
		if err := VerifyReceipt(receipt, board.Enrollment.BackupSigner); err != nil {
			return err
		}
		if err := verifyReceivedArchive(path, receipt); err != nil {
			return err
		}
		archive := ArchiveIdentity(receipt)
		if err := archive.Validate(); err != nil {
			return err
		}
		for _, known := range board.Archives {
			if known == archive {
				return nil
			}
			if known.Serial == archive.Serial && known.Head != archive.Head {
				return errors.New("the custodian has a conflicting ledger head at that serial; resolve the fork offline")
			}
		}
		board.Archives = append(board.Archives, archive)
		return nil
	})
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
	Selected incidentfloor.Archive `json:"selected"`
	Newest   incidentfloor.Archive `json:"newest_verified"`
	Older    bool                  `json:"explicit_older_cut_required"`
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
		if newest.Digest == "" || archive.Serial > newest.Serial ||
			(archive.Serial == newest.Serial && archive.At.After(newest.At)) {
			newest = archive
		}
	}
	if !known {
		return RestoreChoice{}, errors.New("record the received archive before authorizing restore")
	}
	return RestoreChoice{Selected: request.Archive, Newest: newest, Older: newest != request.Archive}, nil
}

// CustodyAuthorization carries the offline evidence required to issue a grant.
type CustodyAuthorization struct {
	Archive, Identity string
	Incident          string
	Receipt           Receipt
	Request           incidentfloor.RestoreRequest
	AcceptOlder       bool
	Fence, Previous   incidentfloor.FenceAttestation
	CredentialReview  string
}

// AuthorizeIncidentRestore independently re-extracts the archive in custody.
// Only a grant for those staged bytes may be reserved and signed.
func AuthorizeIncidentRestore(
	ctx context.Context, dir string, a CustodyAuthorization,
) (incidentfloor.SignedRestore, error) {
	if a.Incident != incidentfloor.OrdinaryLoss {
		return incidentfloor.SignedRestore{}, errors.New("ordinary recovery requires --incident ordinary-loss; " +
			"use incident recovery for suspected compromise")
	}
	var unsigned incidentfloor.RestoreGrant
	var key ed25519.PrivateKey
	defer func() { clear(key) }()
	err := withCustodian(dir, func(state *custodyState) error {
		board, err := state.board(a.Request.Archive.Board)
		if err != nil {
			return err
		}
		grant, reuse, err := board.reserve(a)
		if err != nil {
			return err
		}
		if err := verifyCustodyImage(ctx, dir, board.Enrollment, a); err != nil {
			return err
		}
		if !reuse {
			board.Grants = append(board.Grants, grant)
		}
		key = ed25519.NewKeyFromSeed(state.Seed)
		unsigned = grant
		return nil
	})
	if err != nil {
		return incidentfloor.SignedRestore{}, err
	}
	// The issuance state has been fsynced before any signature is made.
	return incidentfloor.SignRestore(unsigned, key)
}

func (b *custodyBoard) reserve(a CustodyAuthorization) (incidentfloor.RestoreGrant, bool, error) {
	choice, err := b.choice(a.Request)
	if err != nil {
		return incidentfloor.RestoreGrant{}, false, err
	}
	if choice.Older && !a.AcceptOlder {
		return incidentfloor.RestoreGrant{}, false, fmt.Errorf("selected serial %d; newest verified serial %d: "+
			"changes after the selected serial will be lost; explicitly accept the older cut",
			choice.Selected.Serial, choice.Newest.Serial)
	}
	n := len(b.Grants)
	if n > 0 && b.Grants[n-1].Request == a.Request {
		last := b.Grants[n-1]
		if last.Fence != a.Fence || last.CredentialReview != a.CredentialReview {
			return incidentfloor.RestoreGrant{}, false, errors.New("retry the exact reserved grant and its attestations")
		}
		return last, true, nil
	}
	if err := b.checkNextChallenge(a); err != nil {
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
		AcceptOlder: choice.Older, PriorNumber: prior, Fence: a.Fence, CredentialReview: a.CredentialReview,
		Floor: core.IncidentFloor{Number: prior + 1, Binding: hex.EncodeToString(binding[:])}, Issued: time.Now().UTC(),
	}
	if n > 0 {
		g.PreviousFence = &a.Previous
	}
	return g, false, g.Validate()
}

func (b *custodyBoard) checkNextChallenge(a CustodyAuthorization) error {
	if len(b.Grants) > 0 {
		if err := a.Previous.Validate(); err != nil {
			return errors.New("fence the earlier authorized destination before reserving another grant")
		}
	}
	for _, grant := range b.Grants {
		if grant.Request.Challenge == a.Request.Challenge {
			return errors.New("challenge was already used; have the replacement generate a fresh one")
		}
	}
	return nil
}

func verifyCustodyImage(ctx context.Context, dir string, e incidentfloor.Enrollment, a CustodyAuthorization) error {
	if err := VerifyReceipt(a.Receipt, e.BackupSigner); err != nil {
		return err
	}
	if ArchiveIdentity(a.Receipt) != a.Request.Archive {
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
	if strings.TrimSpace(string(machine)) != e.BackupHub {
		return errors.New("verified archive does not record the enrolled backup computer")
	}
	hash, err := RestoreImageDigest(stage)
	if err != nil {
		return err
	}
	return incidentfloor.CheckRestoredImage(stage, cut.Limits, a.Request, hash)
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

func lockCustodian(dir string) (string, func(), error) {
	if !filepath.IsAbs(dir) || machineid.Fingerprint() == "" {
		return "", nil, errors.New("select an absolute private custody directory on a machine with a stable identity")
	}
	dir = paths.Canonical(dir)
	if err := localtransport.CheckDirectoryBoundary(dir); err != nil {
		return "", nil, err
	}
	if err := rejectBoardCustodian(dir); err != nil {
		return "", nil, err
	}
	lock, err := localtransport.OpenPrivateLock(filepath.Join(dir, "custody.lock"))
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

func withCustodian(dir string, apply func(*custodyState) error) error {
	dir, unlock, err := lockCustodian(dir)
	if err != nil {
		return err
	}
	defer unlock()
	state, err := loadCustodian(dir)
	if err != nil {
		return err
	}
	defer clear(state.Seed)
	if !state.active(dir) {
		return errors.New("this is a cold copy; fence the old issuer and verify the latest checkpoint before taking over")
	}
	if err := apply(&state); err != nil {
		return err
	}
	return state.save(dir)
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
			if archive.Board != id || archive.Validate() != nil {
				return errors.New("custody history has an invalid archive entry")
			}
			known[archive] = true
		}
		if err := checkCustodyGrants(id, board.Grants, known); err != nil {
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
		if grant.PriorNumber != prior || archive.Board != id || !known[archive] || !known[grant.Newest] ||
			seen[challenge] || grant.Validate() != nil {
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

func (s *custodyState) status(dir string) (CustodyStatus, error) {
	raw, err := json.Marshal(s)
	if err != nil {
		return CustodyStatus{}, err
	}
	defer clear(raw)
	sum := sha256.Sum256(raw)
	key := ed25519.NewKeyFromSeed(s.Seed)
	defer clear(key)
	result := CustodyStatus{
		Pin:        base64.StdEncoding.EncodeToString(key.Public().(ed25519.PublicKey)),
		Checkpoint: hex.EncodeToString(sum[:]), Active: s.active(dir), Floors: make(map[string]uint64, len(s.Boards)),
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
