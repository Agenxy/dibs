// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package boardbackup

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/blobstore"
	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/ledger"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/paths"
)

const rekeyDataState = "rekeyed-data-only"

// RekeyReceipt records the verified cut and both chain heads. The directory is
// deliberately marked unservable until all remaining authority is replaced.
type RekeyReceipt struct {
	Cut        ReceiptCut  `json:"cut"`
	SourceHead string      `json:"source_head"`
	Limits     core.Limits `json:"limits"`
	Blobs      int         `json:"blobs"`
}

// RekeyBoardData creates an unservable, verified copy of a stopped clean
// board's encrypted data. It copies no control files other than the node ID.
func RekeyBoardData(ctx context.Context, source, target string, limits core.Limits) (RekeyReceipt, error) {
	return rekeyBoardData(ctx, source, target, limits, func(string) {})
}

func rekeyBoardData(
	ctx context.Context, source, target string, limits core.Limits, checkpoint func(string),
) (RekeyReceipt, error) {
	if err := checkRekeyPaths(source, target); err != nil {
		return RekeyReceipt{}, err
	}
	unlock, err := LockStoppedBoard(source)
	if err != nil {
		return RekeyReceipt{}, err
	}
	defer unlock()
	if err := CheckUpgradeInventory(source); err != nil {
		return RekeyReceipt{}, err
	}
	parent := filepath.Dir(target)
	stage, err := os.MkdirTemp(parent, ".dibs-restore-rekey-")
	if err != nil {
		return RekeyReceipt{}, err
	}
	// #nosec G703 -- stage is the directory created by MkdirTemp under the checked private output parent.
	defer func() { _ = os.RemoveAll(stage) }()
	if err := writeNewFile(filepath.Join(stage, RestoreMarker), []byte(`{"state":"rekeying-data"}`)); err != nil {
		return RekeyReceipt{}, err
	}
	if err := SyncDir(stage); err != nil {
		return RekeyReceipt{}, err
	}
	receipt, err := rekeyFiles(ctx, source, stage, limits, checkpoint)
	if err != nil {
		return RekeyReceipt{}, err
	}
	if err := finishRekeyStage(stage, receipt); err != nil {
		return RekeyReceipt{}, err
	}
	checkpoint("verified")
	if err := ctx.Err(); err != nil {
		return RekeyReceipt{}, err
	}
	if err := publishRestore(stage, target); err != nil {
		return RekeyReceipt{}, fmt.Errorf("publish re-encrypted data into a new directory: %w", err)
	}
	checkpoint("published")
	if err := SyncDir(parent); err != nil {
		return receipt, fmt.Errorf("verified cold copy published at %s; sync of its parent directory failed: %w",
			target, err)
	}
	return receipt, nil
}

func checkRekeyPaths(source, target string) error {
	// Check private boundaries before resolving any trusted ancestor aliases.
	if err := localtransport.CheckDirectoryBoundary(source); err != nil {
		return err
	}
	parent := filepath.Dir(target)
	if err := localtransport.CheckDirectoryBoundary(parent); err != nil {
		return err
	}
	sourceInfo, err := os.Stat(source) // #nosec G703 -- explicit source after private boundary validation
	if err != nil {
		return err
	}
	parent, err = filepath.EvalSymlinks(parent)
	if err != nil {
		return err
	}
	// Compare directory identities, including aliases on a case-insensitive
	// filesystem. Creating even the staging directory must leave source alone.
	for dir := parent; ; dir = filepath.Dir(dir) {
		info, err := os.Stat(dir) // #nosec G703 -- walking the ancestors of the checked private output parent
		if err != nil {
			return err
		}
		if os.SameFile(sourceInfo, info) {
			return errors.New("choose a new output outside the stopped source directory")
		}
		if dir == filepath.Dir(dir) {
			break
		}
	}
	// #nosec G703 -- check existence of the explicit output under the verified parent.
	if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("output must be a new directory: %s", target)
	}
	return nil
}

// LockStoppedBoard takes the existing daemon writer lock without writing to
// the stopped profile. A direct directory copy must include its lock file.
func LockStoppedBoard(source string) (func(), error) {
	root, err := os.OpenRoot(source)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	// A serving dibd creates this inode and holds it for its lifetime. Open
	// read-only without O_CREATE so the stopped source is never modified.
	file, _, err := openRegular(root, "lock")
	if err != nil {
		return nil, fmt.Errorf("cannot open the source daemon lock; use the stopped clean server's board directory: %w",
			err)
	}
	if err := paths.LockExclusive(file, false); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("cannot lock the source; stop dibd and its supervisor, then retry: %w", err)
	}
	return func() { _ = paths.UnlockAndClose(file) }, nil
}

func rekeyFiles(
	ctx context.Context, source, stage string, limits core.Limits, checkpoint func(string),
) (RekeyReceipt, error) {
	node, err := localtransport.ReadPrivateFile(filepath.Join(source, "node_id"))
	if err != nil {
		return RekeyReceipt{}, fmt.Errorf("read source board identity: %w", err)
	}
	if len(node) == 0 {
		return RekeyReceipt{}, errors.New("source board has an empty node_id")
	}
	if err := writeNewFile(filepath.Join(stage, "node_id"), node); err != nil {
		return RekeyReceipt{}, err
	}
	oldKeyPath := filepath.Join(source, "key")
	if err := localtransport.PrivateFile(oldKeyPath, false); err != nil {
		return RekeyReceipt{}, err
	}
	oldKey, err := ledger.LoadKey(oldKeyPath)
	if err != nil {
		return RekeyReceipt{}, err
	}
	newKey, err := createRekeyKey(stage)
	if err != nil {
		return RekeyReceipt{}, err
	}
	state, sourceHead, head, err := ledger.RewriteKey(ctx, filepath.Join(source, ledgerName),
		filepath.Join(stage, ledgerName), string(node), limits, oldKey, newKey)
	if err != nil {
		return RekeyReceipt{}, err
	}
	checkpoint("ledger")
	if err := rekeyBlobs(ctx, source, stage, oldKey, newKey, state); err != nil {
		return RekeyReceipt{}, err
	}
	checkpoint("blobs")
	return RekeyReceipt{
		Cut:        ReceiptCut{Node: state.NodeID, Serial: state.Serial, Head: head, At: time.Now().UTC()},
		SourceHead: sourceHead, Limits: limits, Blobs: len(state.Blobs),
	}, nil
}

func createRekeyKey(stage string) (*ledger.Box, error) {
	var bytes [32]byte
	defer clear(bytes[:])
	if _, err := rand.Read(bytes[:]); err != nil {
		return nil, err
	}
	path := filepath.Join(stage, "key")
	if err := writeNewFile(path, bytes[:]); err != nil {
		return nil, err
	}
	return ledger.LoadKey(path)
}

func rekeyBlobs(ctx context.Context, source, stage string, oldKey, newKey *ledger.Box, state *core.State) error {
	if len(state.Blobs) == 0 {
		return nil
	}
	dest, err := blobstore.New(stage, newKey)
	if err != nil {
		return err
	}
	for id, blob := range state.Blobs {
		if err := rekeyBlob(ctx, source, oldKey, dest, id, blob.Size); err != nil {
			return fmt.Errorf("re-encrypt attachment %s: %w", id, err)
		}
	}
	return CheckBlobs(ctx, stage, newKey, state)
}

func rekeyBlob(
	ctx context.Context, source string, oldKey *ledger.Box, dest *blobstore.Store, id string, size int64,
) error {
	r, err := blobstore.OpenArchiveBlob(source, oldKey, id)
	if err != nil {
		return err
	}
	defer func() { _ = r.Close() }()
	upload, err := dest.BeginUpload(size)
	if err != nil {
		return err
	}
	defer upload.Abort()
	n, err := io.Copy(upload, contextReader{ctx, r})
	if err != nil {
		return err
	}
	if n != size {
		return errors.New("attachment length does not match the ledger")
	}
	uploaded, _, err := upload.Commit(strings.TrimPrefix(id, "sha256:"))
	if err == nil {
		dest.Release(uploaded)
	}
	return err
}

func finishRekeyStage(stage string, receipt RekeyReceipt) error {
	data, err := json.Marshal(struct {
		State string `json:"state"`
		RekeyReceipt
	}{rekeyDataState, receipt})
	if err != nil {
		return err
	}
	marker := filepath.Join(stage, RestoreMarker)
	if err := writeNewFile(marker+".ready", data); err != nil {
		return err
	}
	// #nosec G703 -- both names are fixed files inside the private staging directory.
	if err := os.Rename(marker+".ready", marker); err != nil {
		return err
	}
	return syncRestoreDirectories(stage)
}
