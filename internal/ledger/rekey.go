// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package ledger

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"

	"github.com/agenxy/dibs/internal/core"
)

// RewriteKey re-encrypts a stopped ledger and its snapshot into a new private
// staging directory. The caller holds the source writer lock and publishes only
// after the other encrypted stores have also been independently verified.
func RewriteKey(
	ctx context.Context, source, target, node string, limits core.Limits, oldKey, newKey *Box,
) (*core.State, string, string, error) {
	src, err := OpenReadOnly(source, node, oldKey)
	if err != nil {
		return nil, "", "", err
	}
	defer func() { _ = src.Close() }()
	head, err := rekeySnapshot(source, target, oldKey, newKey)
	if err != nil {
		return nil, "", "", err
	}
	state := core.NewState(node, limits)
	head, count, err := rekeyRecords(ctx, src, target, state, head, newKey)
	if err != nil {
		return nil, "", "", err
	}
	if err := verifyRekeyedLedger(ctx, target, state, head, count, newKey); err != nil {
		return nil, "", "", err
	}
	return state, src.HeadHash(), head, nil
}

func rekeySnapshot(source, target string, oldKey, newKey *Box) (string, error) {
	path := snapshotPath(source)
	anchor, present, err := readSnapshotHeader(path)
	if err != nil || !present {
		return "", err
	}
	raw, err := os.ReadFile(path) // #nosec G304 -- fixed path in the locked source
	if err != nil {
		return "", err
	}
	header, ciphertext, ok := bytes.Cut(raw, []byte{'\n'})
	if !ok {
		return "", errors.New("snapshot has no header line")
	}
	state, err := oldKey.OpenBytes(ciphertext)
	if err != nil {
		return "", fmt.Errorf("open source snapshot: %w", err)
	}
	defer clear(state)
	sealed, err := newKey.SealBytes(state)
	if err != nil {
		return "", fmt.Errorf("seal destination snapshot: %w", err)
	}
	file, err := openRekeyOutput(snapshotPath(target))
	if err != nil {
		return "", err
	}
	// Keep the original envelope header and gob bytes. The anchored prefix
	// may already be gone, so its existing hash remains the chain's anchor.
	_, err = file.Write(bytes.Join([][]byte{header, sealed}, []byte{'\n'}))
	return anchor.Head, finishRekeyOutput(file, err)
}

func rekeyRecords(
	ctx context.Context, src *Ledger, path string, state *core.State, head string, key *Box,
) (string, int, error) {
	file, err := openRekeyOutput(path)
	if err != nil {
		return "", 0, err
	}
	writer := bufio.NewWriterSize(file, 128<<10)
	var tailErr error
	src.OnTornTail = func(_ int, offset int64) {
		tailErr = fmt.Errorf("partial final ledger record at byte %d; repair a separate cold copy before retrying", offset)
	}
	count, err := src.replay(state, func(rec Line) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		rec.Prev = head
		op := *rec.Op
		rec.Op = &op
		if err := key.EncryptOp(rec.Op); err != nil {
			return fmt.Errorf("seal ledger serial %d: %w", rec.S, err)
		}
		line, err := json.Marshal(rec)
		if err != nil {
			return err
		}
		// This is historical input, so do not impose the current max record
		// size on a record the ordinary reader can already replay.
		if _, err := writer.Write(append(line, '\n')); err != nil {
			return err
		}
		digest := sha256.Sum256(line)
		head = hex.EncodeToString(digest[:])
		return nil
	})
	if err = errors.Join(err, tailErr); err == nil {
		err = writer.Flush()
	}
	return head, count, finishRekeyOutput(file, err)
}

func verifyRekeyedLedger(
	ctx context.Context, path string, expected *core.State, head string, count int, key *Box,
) error {
	reader, err := OpenReadOnly(path, expected.NodeID, key)
	if err != nil {
		return err
	}
	defer func() { _ = reader.Close() }()
	var torn bool
	reader.OnTornTail = func(int, int64) { torn = true }
	got := core.NewState(expected.NodeID, expected.Limits)
	records, err := reader.replay(got, func(Line) error { return ctx.Err() })
	if err != nil {
		return fmt.Errorf("replay re-encrypted ledger: %w", err)
	}
	if torn || records != count || reader.HeadHash() != head ||
		!sameState(reflect.ValueOf(expected).Elem(), reflect.ValueOf(got).Elem()) {
		return errors.New("re-encrypted ledger does not match the source replay")
	}
	return nil
}

func openRekeyOutput(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600) // #nosec G304 -- private staging directory
}

func finishRekeyOutput(file *os.File, err error) error {
	if err == nil {
		err = file.Sync()
	}
	return errors.Join(err, file.Close())
}
