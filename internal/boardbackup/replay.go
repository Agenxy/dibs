// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package boardbackup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path/filepath"

	"github.com/agenxy/dibs/internal/blobstore"
	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/ledger"
	"github.com/agenxy/dibs/internal/localtransport"
)

// Replay verifies the committed board cut without repairing or creating files.
func Replay(dir string, manifest Manifest) (*core.State, *ledger.Box, error) {
	return replayCut(dir, manifest, false)
}

// ReplayUpgradeCut verifies an exact same-host generation. A forward serial
// gap is accepted by daemon replay and can already be present on a serving
// board. The chain, final serial and head must still match the stopped writer.
func ReplayUpgradeCut(dir string, manifest Manifest) (*core.State, *ledger.Box, error) {
	return replayCut(dir, manifest, true)
}

func replayCut(dir string, manifest Manifest, allowForwardGap bool) (*core.State, *ledger.Box, error) {
	if manifest.Version != 1 || manifest.Node == "" {
		return nil, nil, errors.New("unsupported backup manifest")
	}
	node, err := localtransport.ReadPrivateFile(filepath.Join(dir, "node_id"))
	if err != nil || string(node) != manifest.Node {
		return nil, nil, errors.New("backup board identity does not match its manifest")
	}
	box, err := ledger.LoadKey(filepath.Join(dir, "key"))
	if err != nil {
		return nil, nil, err
	}
	l, err := ledger.OpenReadOnly(filepath.Join(dir, ledgerName), manifest.Node, box)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = l.Close() }()
	var damage error
	l.OnTornTail = func(_ int, at int64) { damage = fmt.Errorf("torn ledger tail at byte %d", at) }
	if !allowForwardGap {
		l.OnSerialGap = func(before, after uint64) { damage = fmt.Errorf("ledger serial gap %d to %d", before, after) }
	}
	state := core.NewState(manifest.Node, manifest.Limits)
	if _, err := l.Replay(state); err != nil {
		return nil, nil, err
	}
	if damage != nil {
		return nil, nil, damage
	}
	if state.Serial != manifest.Serial || l.HeadHash() != manifest.Head {
		return nil, nil, errors.New("replay did not reach the captured serial and head")
	}
	return state, box, nil
}

// CheckBlobs authenticates each retained blob and checks its plaintext content ID.
func CheckBlobs(ctx context.Context, dir string, box *ledger.Box, state *core.State) error {
	for id, blob := range state.Blobs {
		if err := checkBlob(ctx, dir, box, id, blob.Size); err != nil {
			return fmt.Errorf("verify backup blob %s: %w", id, err)
		}
	}
	return nil
}

func checkBlob(ctx context.Context, dir string, box *ledger.Box, id string, size int64) error {
	r, err := blobstore.OpenArchiveBlob(dir, box, id)
	if err != nil {
		return err
	}
	defer func() { _ = r.Close() }()
	digest := sha256.New()
	n, err := io.Copy(digest, contextReader{ctx, r})
	if err != nil {
		return err
	}
	if n != size || "sha256:"+hex.EncodeToString(digest.Sum(nil)) != id {
		return errors.New("blob size or content digest does not match the ledger")
	}
	return nil
}
