// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package boardbackup

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"filippo.io/age"
	"github.com/agenxy/dibs/internal/localtransport"
)

const maxRestoredBytes = 128 << 30

// Export asks the local owner socket for a cut and writes only ciphertext to
// its destination. A finished archive is published after decrypting and
// replaying those exact bytes with a fresh, in-memory verification key.
func Export(ctx context.Context, dir, dest string, enrollment Enrollment) (Receipt, error) {
	if err := localtransport.CheckDir(dir, false); err != nil {
		return Receipt{}, err
	}
	if err := CheckCustodyAbsent(dir); err != nil {
		return Receipt{}, err
	}
	if err := enrollment.CheckHub(); err != nil {
		return Receipt{}, err
	}
	recipient, err := enrollment.ageRecipient()
	if err != nil {
		return Receipt{}, err
	}
	key, err := readEnrolledSigner(dir, enrollment.Signer)
	if err != nil {
		return Receipt{}, err
	}
	defer clear(key)
	response, err := requestCapture(ctx, dir)
	if err != nil {
		return Receipt{}, err
	}
	defer func() { _ = response.Body.Close() }()
	return exportArchive(ctx, dir, dest, recipient, key, response.Body, func() error {
		if response.Trailer.Get(CompleteHeader) != "yes" {
			return errors.New("the daemon did not complete the backup cut")
		}
		return nil
	})
}

func requestCapture(ctx context.Context, dir string) (*http.Response, error) {
	client := http.Client{
		Transport:     localtransport.RoundTripper(dir, localtransport.Local, nil),
		CheckRedirect: localtransport.RefuseRedirect,
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://dibs.local"+CapturePath, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Dibs-Backup", "capture")
	response, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("open local backup cut: %w", err)
	}
	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
		_ = response.Body.Close()
		return nil, fmt.Errorf("local backup cut refused (HTTP %d): %s", response.StatusCode, strings.TrimSpace(string(body)))
	}
	return response, nil
}

func exportArchive(
	ctx context.Context, boardDir, dest string, recipient *age.HybridRecipient, key ed25519.PrivateKey,
	src io.Reader, complete func() error,
) (Receipt, error) {
	out, err := os.CreateTemp(filepath.Dir(dest), ".dibs-age-")
	if err != nil {
		return Receipt{}, err
	}
	defer func() { _ = out.Close(); _ = os.Remove(out.Name()) }()
	receipt, err := sealAndVerify(ctx, boardDir, out, recipient, src, complete)
	if err != nil {
		return Receipt{}, err
	}
	if err := receipt.sign(key); err != nil {
		return Receipt{}, err
	}
	if err := os.Link(out.Name(), dest); err != nil {
		return Receipt{}, err
	}
	if err := SyncDir(filepath.Dir(dest)); err != nil {
		return Receipt{}, err
	}
	return receipt, nil
}

func sealAndVerify(
	ctx context.Context, boardDir string, out *os.File, recipient *age.HybridRecipient,
	src io.Reader, complete func() error,
) (Receipt, error) {
	identity, err := age.GenerateHybridIdentity()
	if err != nil {
		return Receipt{}, err
	}
	digest := sha256.New()
	sealed, err := age.Encrypt(io.MultiWriter(out, digest), recipient, identity.Recipient())
	if err != nil {
		return Receipt{}, err
	}
	if _, err := io.Copy(sealed, contextReader{ctx, src}); err != nil {
		return Receipt{}, err
	}
	if err := errors.Join(complete(), sealed.Close()); err != nil {
		return Receipt{}, err
	}
	if err := out.Sync(); err != nil {
		return Receipt{}, err
	}
	count, err := out.Seek(0, io.SeekCurrent)
	if err != nil {
		return Receipt{}, err
	}
	// The output path can be on a mounted archive filesystem. Plaintext
	// verification files belong in the hub's own private board directory.
	stage, err := os.MkdirTemp(boardDir, StagePrefix)
	if err != nil {
		return Receipt{}, err
	}
	defer func() { _ = os.RemoveAll(stage) }()
	cut, err := decryptAndVerify(ctx, io.NewSectionReader(out, 0, count), identity, stage)
	if err != nil {
		return Receipt{}, fmt.Errorf("verify completed encrypted backup: %w", err)
	}
	return Receipt{SHA256: hex.EncodeToString(digest.Sum(nil)), Bytes: count, Cut: receiptCut(cut)}, nil
}

func decryptAndVerify(
	ctx context.Context, src io.Reader, identity *age.HybridIdentity, stage string,
) (Manifest, error) {
	unsealed, err := age.Decrypt(contextReader{ctx, src}, identity)
	if err != nil {
		return Manifest{}, err
	}
	cut, err := Unpack(ctx, unsealed, stage, maxRestoredBytes)
	if err != nil {
		return Manifest{}, err
	}
	state, box, err := Replay(stage, cut)
	if err != nil {
		return Manifest{}, err
	}
	if err := CheckBlobs(ctx, stage, box, state); err != nil {
		return Manifest{}, err
	}
	return cut, nil
}
