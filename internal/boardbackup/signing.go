// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package boardbackup

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/agenxy/dibs/internal/incidentfloor"
	"github.com/agenxy/dibs/internal/localtransport"
)

const (
	signingKeyFile = incidentfloor.BackupSigningKeyFile
	receiptDomain  = "Dibs verified backup receipt v1\n"
)

// Receipt describes the exact ciphertext and replay boundary attested by the
// hub. It excludes private manifest data (paths, limits and inventory names).
type Receipt struct {
	SHA256 string     `json:"sha256"`
	Bytes  int64      `json:"bytes"`
	Cut    ReceiptCut `json:"cut"`
	Sig    []byte     `json:"signature,omitempty"`
}

// ReceiptCut is the signed, operator-visible identity of a captured prefix.
type ReceiptCut struct {
	Node   string    `json:"node"`
	Serial uint64    `json:"serial"`
	Head   string    `json:"head"`
	At     time.Time `json:"at"`
}

func receiptCut(m Manifest) ReceiptCut {
	return ReceiptCut{Node: m.Node, Serial: m.Serial, Head: m.Head, At: m.At}
}

// InitSigningKey creates or prints this hub's receipt public key. The caller
// must convey the public key to the recovery computer by a trusted route.
func InitSigningKey(dir string) (string, error) {
	if err := localtransport.CheckDir(dir, false); err != nil {
		return "", err
	}
	key, err := readSigningKey(dir)
	if os.IsNotExist(err) {
		_, generated, genErr := ed25519.GenerateKey(rand.Reader)
		if genErr != nil {
			return "", genErr
		}
		defer clear(generated)
		if err := writeNewFile(filepath.Join(dir, signingKeyFile), generated.Seed()); err != nil {
			return "", err
		}
		if err := SyncDir(dir); err != nil {
			return "", err
		}
		key, err = readSigningKey(dir)
	}
	if err != nil {
		return "", err
	}
	defer clear(key)
	return base64.StdEncoding.EncodeToString(key.Public().(ed25519.PublicKey)), nil
}

func readSigningKey(dir string) (ed25519.PrivateKey, error) {
	seed, err := localtransport.ReadPrivateFile(filepath.Join(dir, signingKeyFile))
	if err != nil {
		return nil, err
	}
	defer clear(seed)
	if len(seed) != ed25519.SeedSize {
		return nil, errors.New("invalid hub backup signing key")
	}
	return ed25519.NewKeyFromSeed(seed), nil
}

func parseSigner(pin string) (ed25519.PublicKey, error) {
	data, err := base64.StdEncoding.DecodeString(pin)
	if err != nil || len(data) != ed25519.PublicKeySize {
		return nil, errors.New("backup enrollment requires the hub's public receipt signing key")
	}
	return ed25519.PublicKey(data), nil
}

func readEnrolledSigner(dir, pin string) (ed25519.PrivateKey, error) {
	pub, err := parseSigner(pin)
	if err != nil {
		return nil, err
	}
	key, err := readSigningKey(dir)
	if err != nil {
		return nil, err
	}
	if !key.Public().(ed25519.PublicKey).Equal(pub) {
		clear(key)
		return nil, errors.New("hub backup signing key does not match the recovery enrollment")
	}
	return key, nil
}

func (r Receipt) signingBytes() ([]byte, error) {
	r.Sig = nil
	data, err := json.Marshal(r)
	return append([]byte(receiptDomain), data...), err
}

func (r *Receipt) sign(key ed25519.PrivateKey) error {
	body, err := r.signingBytes()
	if err != nil {
		return err
	}
	r.Sig = ed25519.Sign(key, body)
	return nil
}

// VerifyReceipt checks the archived claim against the separately held pin.
func VerifyReceipt(r Receipt, pin string) error {
	key, err := parseSigner(pin)
	if err != nil {
		return err
	}
	body, err := r.signingBytes()
	if err != nil {
		return err
	}
	if !r.valid() || !ed25519.Verify(key, body, r.Sig) {
		return errors.New("backup receipt is invalid or not signed by the enrolled hub")
	}
	return nil
}

func (r Receipt) valid() bool {
	return validDigest(r.SHA256) && r.Bytes > 0 && r.Bytes <= maxCiphertextBytes &&
		len(r.Sig) == ed25519.SignatureSize && r.Cut.Node != "" && !r.Cut.At.IsZero()
}

// ReadReceipt reads the signed sidecar paired with an archive.
func ReadReceipt(path string) (Receipt, error) {
	var receipt Receipt
	err := readSmallJSON(path, 4096, &receipt)
	return receipt, err
}
