// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package boardbackup

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"filippo.io/age"
	"github.com/agenxy/dibs/internal/machineid"
)

const (
	// EnrollmentFile contains only public backup settings.
	EnrollmentFile = "backup-recipient.json"
	// RecoveryIdentityFile belongs on the separate recovery computer.
	RecoveryIdentityFile = "backup-recovery.agekey"
)

// Enrollment binds a public recipient to the intended backup participants.
// The forced receiver will confirm its own identity during transfer.
type Enrollment struct {
	Version   int    `json:"version"`
	Hub       string `json:"hub"`
	Storage   string `json:"storage"`
	Custody   string `json:"custody"`
	Recipient string `json:"recipient"`
	Signer    string `json:"signer"`
}

// MakeRecoveryKey creates a private key and public enrollment on a third
// computer. Only the enrollment file belongs on the hub.
func MakeRecoveryKey(dir, hub, storage, signer string) error {
	enrollment := Enrollment{Version: 1, Hub: hub, Storage: storage, Custody: machineid.Fingerprint(), Signer: signer}
	if err := enrollment.checkHosts(); err != nil {
		return err
	}
	if _, err := parseSigner(signer); err != nil {
		return err
	}
	identity, err := age.GenerateHybridIdentity()
	if err != nil {
		return err
	}
	enrollment.Recipient = identity.Recipient().String()
	data, err := json.MarshalIndent(enrollment, "", "  ")
	if err != nil {
		return err
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		return err
	}
	err = writeNewFile(filepath.Join(dir, RecoveryIdentityFile), []byte(identity.String()+"\n"))
	if err == nil {
		err = writeNewFile(filepath.Join(dir, EnrollmentFile), append(data, '\n'))
	}
	if err == nil {
		err = SyncDir(dir)
	}
	if err != nil {
		_ = os.RemoveAll(dir)
	}
	return err
}

func (e Enrollment) checkHosts() error {
	for _, id := range []string{e.Hub, e.Storage, e.Custody} {
		decoded, err := hex.DecodeString(id)
		if err != nil || len(decoded) != 16 || id != strings.ToLower(id) {
			return errors.New("backup setup requires each participant's Dibs machine fingerprint")
		}
	}
	if e.Hub == e.Storage || e.Hub == e.Custody || e.Storage == e.Custody {
		return errors.New("keep backup key custody on a third computer, separate from the hub and archive destination")
	}
	return nil
}

// ReadEnrollment loads and validates the public settings without accepting a
// private age key as configuration.
func ReadEnrollment(path string) (Enrollment, error) {
	var e Enrollment
	if err := readSmallJSON(path, 16<<10, &e); err != nil {
		return e, err
	}
	if e.Version != 1 {
		return e, errors.New("unsupported backup recipient file")
	}
	if err := e.checkHosts(); err != nil {
		return e, err
	}
	if _, err := e.ageRecipient(); err != nil {
		return e, err
	}
	_, err := parseSigner(e.Signer)
	return e, err
}

func (e Enrollment) ageRecipient() (*age.HybridRecipient, error) {
	recipient, err := age.ParseHybridRecipient(e.Recipient)
	if err != nil {
		return nil, errors.New("backup setup accepts only a public age hybrid recipient")
	}
	return recipient, nil
}

// CheckHub refuses off-host export and known unsafe or misplaced custody.
func (e Enrollment) CheckHub() error {
	if err := e.checkHosts(); err != nil {
		return err
	}
	if e.Hub != machineid.Fingerprint() {
		return errors.New("backup recipient file was enrolled for a different hub")
	}
	return nil
}

func writeNewFile(path string, data []byte) error {
	// #nosec G304 G703 -- explicit output or fixed filename within private staging.
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		_ = os.Remove(path) // #nosec G703 -- removes only the file this call created with O_EXCL
	}
	return err
}

// SyncDir makes completed backup publication durable at the directory level.
func SyncDir(path string) error {
	dir, err := os.Open(path) // #nosec G304 G703 -- opened only to sync the explicit output or its directory
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}

func readSmallJSON(path string, max int64, dest any) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() > max {
		return fmt.Errorf("invalid or oversized backup record %s", filepath.Base(path))
	}
	data, err := os.ReadFile(path) // #nosec G304 -- fixed record in a private or operator-selected directory
	if err != nil {
		return err
	}
	if int64(len(data)) > max {
		return fmt.Errorf("oversized backup record %s", filepath.Base(path))
	}
	return json.Unmarshal(data, dest)
}
