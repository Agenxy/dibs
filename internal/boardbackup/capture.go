// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

// Package boardbackup captures and verifies cold copies of a Dibs board.
package boardbackup

import (
	"archive/tar"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/agenxy/dibs/internal/blobstore"
	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/ledger"
)

// Local protocol path, completion trailer and archive manifest name.
const (
	CapturePath     = "/local/backup/capture"
	CompleteHeader  = "Dibs-Backup-Complete"
	ManifestName    = "backup-manifest.json"
	StagePrefix     = ".backup-stage-"
	ledgerName      = "ledger.jsonl"
	maxControlBytes = 16 << 20
)

// Manifest identifies the exact committed board prefix and its replay limits.
type Manifest struct {
	Version      int         `json:"version"`
	Node         string      `json:"node"`
	Serial       uint64      `json:"serial"`
	Head         string      `json:"head"`
	At           time.Time   `json:"at"`
	Limits       core.Limits `json:"limits"`
	UnknownCount int         `json:"unknown_top_level_count,omitempty"`
	Unknown      []string    `json:"unknown_top_level,omitempty"`
}

type archiveFile struct {
	name string
	f    *os.File
	info fs.FileInfo
	size int64
}

// Capture pins one board generation. Close may race Open when the local
// request is cancelled before the writer returns the captured handles.
type Capture struct {
	mu       sync.Mutex
	root     *os.Root
	files    []archiveFile
	declared []string
	closed   bool
	Manifest Manifest
	Pause    time.Duration
}

// Open is the small synchronous part of capture. Call at the writer boundary;
// the returned file handles are read and verified off the writer.
func (c *Capture) Open(
	root *os.Root, led *ledger.Ledger, node string, serial uint64, limits core.Limits, extra []string,
) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return context.Canceled
	}
	start := time.Now()
	defer func() { c.Pause = time.Since(start) }()
	c.root = root
	c.declared = extra
	if err := c.openFile(ledgerName, true, false); err != nil {
		return err
	}
	end, err := led.BackupEnd(c.files[0].f)
	if err != nil {
		return err
	}
	c.files[0].size = end
	_, anchored := led.Anchor()
	if err := c.openFile(ledger.SnapshotName, anchored, false); err != nil {
		return err
	}
	if err := c.openControls(extra); err != nil {
		return err
	}
	c.Manifest = Manifest{Version: 1, Node: node, Serial: serial, Head: led.HeadHash(), At: start.UTC(), Limits: limits}
	return nil
}

func (c *Capture) openControls(extra []string) error {
	for name, class := range dataFiles {
		if class.kind != control && class.kind != filteredNonces {
			continue
		}
		required := name == "node_id" || name == "key" || name == "local.secret" || slices.Contains(extra, name)
		if err := c.openFile(name, required, true); err != nil {
			return err
		}
	}
	for _, name := range extra {
		if _, known := dataFiles[name]; known {
			continue
		}
		if err := c.openFile(name, true, true); err != nil {
			return err
		}
	}
	return nil
}

func (c *Capture) openFile(name string, required, small bool) error {
	f, info, err := openRegular(c.root, name)
	if err != nil {
		if !required && errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("capture %s: %w", name, err)
	}
	limit := int64(maxControlBytes)
	if dataFiles[name].kind == filteredNonces {
		limit = nonceLimit
	}
	if small && info.Size() > limit {
		_ = f.Close()
		return fmt.Errorf("backup control file %s exceeds the size limit", name)
	}
	c.files = append(c.files, archiveFile{name, f, info, info.Size()})
	return nil
}

func openRegular(root *os.Root, name string) (*os.File, fs.FileInfo, error) {
	before, err := root.Lstat(name)
	if err != nil {
		return nil, nil, err
	}
	if !before.Mode().IsRegular() {
		return nil, nil, errors.New("expected a regular file")
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, nil, err
	}
	info, err := f.Stat()
	if err != nil || !os.SameFile(before, info) {
		_ = f.Close()
		return nil, nil, errors.New("file changed while opening")
	}
	return f, info, nil
}

// Close releases the captured handles and the data-directory root.
func (c *Capture) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	for _, f := range c.files {
		_ = f.f.Close()
	}
	c.files = nil
	if c.root != nil {
		_ = c.root.Close()
		c.root = nil
	}
}

// RequiredSpace estimates staging bytes outside the writer. Blob ciphertext
// may include orphans, and the input nonce sizes bound the filtered output.
func (c *Capture) RequiredSpace() (uint64, error) {
	var total uint64 = 1 << 20 // manifest and filesystem metadata
	for _, file := range c.files {
		if file.size > 0 {
			total += uint64(file.size)
		}
	}
	err := fs.WalkDir(c.root.FS(), "blobs", func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		info, err := d.Info()
		if err == nil && info.Mode().IsRegular() {
			if size := info.Size(); size > 0 {
				total += uint64(size)
			}
		}
		return err
	})
	return total, err
}

// Stage copies the captured prefix to a private directory, replays it, copies
// only the replayed blob set and verifies it before any archive is sent.
func (c *Capture) Stage(ctx context.Context, stage string) error {
	inventory, err := InspectInventory(c.root.Name(), c.declared...)
	if err != nil {
		return err
	}
	c.Manifest.UnknownCount = inventory.Unknown
	c.Manifest.Unknown = inventory.Sample
	for _, file := range c.files {
		if dataFiles[file.name].kind == filteredNonces {
			continue
		}
		if err := copyCaptured(ctx, stage, file); err != nil {
			return fmt.Errorf("stage %s: %w", file.name, err)
		}
	}
	state, box, err := Replay(stage, c.Manifest)
	if err != nil {
		return err
	}
	for _, file := range c.files {
		if dataFiles[file.name].kind == filteredNonces {
			if err := stageNonces(ctx, stage, file, state); err != nil {
				return fmt.Errorf("stage live recovery cache %s: %w", file.name, err)
			}
		}
	}
	for _, id := range slices.Sorted(maps.Keys(state.Blobs)) {
		if err := c.stageBlob(ctx, stage, id); err != nil {
			return fmt.Errorf("backup blob %s: %w", id, err)
		}
	}
	if err := CheckBlobs(ctx, stage, box, state); err != nil {
		return err
	}
	if err := c.CheckGeneration(); err != nil {
		return err
	}
	data, err := json.Marshal(c.Manifest)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(stage, ManifestName), data, 0o600)
}

func (c *Capture) stageBlob(ctx context.Context, stage, id string) error {
	rel, err := blobstore.BlobFileName(id)
	if err != nil {
		return err
	}
	name := filepath.Join("blobs", rel)
	f, info, err := openRegular(c.root, name)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	return copyCaptured(ctx, stage, archiveFile{name, f, info, info.Size()})
}

// CheckGeneration refuses a replaced ledger/snapshot or an in-place rewrite
// of a captured control file. Atomic replacement of a control file leaves its
// open handle representing the original cut.
func (c *Capture) CheckGeneration() error {
	for _, f := range c.files {
		now, err := f.f.Stat()
		if f.name == ledgerName || f.name == ledger.SnapshotName {
			now, err = c.root.Lstat(f.name)
		}
		if err != nil || !os.SameFile(f.info, now) || now.Size() < f.size {
			return fmt.Errorf("board changed during capture at %s", f.name)
		}
		if f.name != ledgerName && (now.Size() != f.size || !now.ModTime().Equal(f.info.ModTime())) {
			return fmt.Errorf("board file %s changed during capture", f.name)
		}
	}
	return nil
}

func copyCaptured(ctx context.Context, stage string, f archiveFile) error {
	path := filepath.Join(stage, f.name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	// #nosec G304 -- private staging and fixed captured names.
	out, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = io.CopyN(out, contextReader{ctx, io.NewSectionReader(f.f, 0, f.size)}, f.size)
	return errors.Join(err, out.Close())
}

type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}

// Pack writes only the files already staged by Capture or validated by Restore.
func Pack(ctx context.Context, stage string, dst io.Writer) error {
	tw := tar.NewWriter(dst)
	if err := filepath.WalkDir(stage, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(stage, p)
		if err != nil {
			return err
		}
		return addTarFile(ctx, tw, p, filepath.ToSlash(rel), d)
	}); err != nil {
		return err
	}
	return tw.Close()
}

func addTarFile(ctx context.Context, tw *tar.Writer, path, name string, d fs.DirEntry) error {
	info, err := d.Info()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("archive member is not a regular file")
	}
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: info.Size(), Typeflag: tar.TypeReg}); err != nil {
		return err
	}
	f, err := os.Open(path) // #nosec G304 -- file in a private staging directory
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	_, err = io.CopyN(tw, contextReader{ctx, f}, info.Size())
	return err
}
