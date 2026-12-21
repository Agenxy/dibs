// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"

	"github.com/agenxy/dibs/internal/blobstore"
	"github.com/agenxy/dibs/internal/boardbackup"
	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/engine"
	"github.com/agenxy/dibs/internal/ledger"
	"github.com/agenxy/dibs/internal/localtransport"
)

func localBackupHandler(
	ctx context.Context, dir string, cfg Config, eng *engine.Engine,
	led *ledger.Ledger, bs *blobstore.Store, next http.Handler,
) http.Handler {
	cleanupBackupStages(dir)
	h := backupCaptureHandler{ctx: ctx, dir: dir, eng: eng, led: led, blobs: bs}
	h.extra, h.configErr = backupTLSFiles(dir, cfg)
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+boardbackup.CapturePath, h.serve)
	mux.Handle("/", next)
	return mux
}

type backupCaptureHandler struct {
	ctx       context.Context
	dir       string
	eng       *engine.Engine
	led       *ledger.Ledger
	blobs     *blobstore.Store
	extra     []string
	configErr error
	busy      atomic.Bool
}

func backupTLSFiles(dir string, cfg Config) ([]string, error) {
	board, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, name := range []string{cfg.TLSCert, cfg.TLSKey} {
		if name == "" {
			continue
		}
		actual, err := filepath.Abs(name)
		if err != nil || actual != filepath.Join(board, name) || !filepath.IsLocal(name) ||
			filepath.Clean(name) != name || name == boardbackup.ManifestName {
			return nil, fmt.Errorf("backup requires a board-relative TLS file: %s", name)
		}
		if !slices.Contains(paths, name) {
			paths = append(paths, name)
		}
	}
	return paths, nil
}

func (h *backupCaptureHandler) serve(w http.ResponseWriter, r *http.Request) {
	// Only this Unix listener can reach the route. Insist on the verified
	// peer and a purpose header as well, even if a caller can reach HTTP.
	if !localtransport.IsLocal(r.Context()) || r.Header.Get("X-Dibs-Backup") != "capture" {
		http.Error(w, "backup capture requires owner-local IPC", http.StatusForbidden)
		return
	}
	if h.configErr != nil {
		http.Error(w, h.configErr.Error(), http.StatusConflict)
		return
	}
	if !h.busy.CompareAndSwap(false, true) {
		http.Error(w, "another board backup is in progress", http.StatusConflict)
		return
	}
	defer h.busy.Store(false)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	stop := context.AfterFunc(h.ctx, cancel)
	defer stop()
	if err := h.capture(ctx, w); err != nil {
		slog.Warn("board backup capture failed", "error", err)
	}
}

func (h *backupCaptureHandler) capture(ctx context.Context, w http.ResponseWriter) error {
	// Keep temporary files owned by the board account. The handler returns
	// header/trailer success only if this generation survives the whole copy.
	stage, err := os.MkdirTemp(h.dir, boardbackup.StagePrefix)
	if err != nil {
		http.Error(w, "could not create private backup staging", http.StatusInternalServerError)
		return err
	}
	defer func() { _ = os.RemoveAll(stage) }()
	cut, err := h.stage(ctx, stage)
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return err
	}
	defer cut.Close()
	w.Header().Set("Content-Type", "application/x-tar")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Trailer", boardbackup.CompleteHeader)
	if err := boardbackup.Pack(ctx, stage, w); err != nil {
		return err
	}
	if err := errors.Join(ctx.Err(), h.ctx.Err(), cut.CheckGeneration()); err != nil {
		return err
	}
	w.Header().Set(boardbackup.CompleteHeader, "yes")
	slog.Info("board backup cut verified", "serial", cut.Manifest.Serial, "writer_pause", cut.Pause)
	return nil
}

func (h *backupCaptureHandler) stage(ctx context.Context, dir string) (*boardbackup.Capture, error) {
	root, err := os.OpenRoot(h.dir)
	if err != nil {
		return nil, err
	}
	// The capture's file handles stay open through the local stream. The
	// root handle is owned by that same capture after the writer boundary.
	cut := new(boardbackup.Capture)
	release := h.blobs.HoldBackup()
	defer release()
	err = h.eng.BackupBoundary(ctx, func(node string, serial uint64, limits core.Limits) error {
		return cut.Open(root, h.led, node, serial, limits, h.extra)
	})
	if err == nil {
		err = h.stageWithSpace(ctx, cut, dir)
	}
	if err != nil {
		cut.Close()
		_ = root.Close()
		return nil, err
	}
	return cut, nil
}

func (h *backupCaptureHandler) stageWithSpace(ctx context.Context, cut *boardbackup.Capture, dir string) error {
	need, err := cut.RequiredSpace()
	if err != nil {
		return err
	}
	free, err := h.blobs.FreeBytes()
	if err != nil {
		return fmt.Errorf("check disk space for backup staging: %w", err)
	}
	if free < need {
		return fmt.Errorf("insufficient free disk for backup staging: need %d bytes, have %d", need, free)
	}
	return cut.Stage(ctx, dir)
}

// Called at startup with the board directory lock held, before the local
// route can accept a capture. An in-progress stage can only be from this run.
func cleanupBackupStages(dir string) {
	if !localtransport.Supported() {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if !entry.IsDir() || !boardbackup.NumericTemp(entry.Name(), boardbackup.StagePrefix) {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		info, err := entry.Info()
		if err != nil || info.Mode().Perm() != 0o700 || localtransport.CheckDir(path, false) != nil {
			continue
		}
		if err := os.RemoveAll(path); err != nil {
			slog.Warn("could not remove abandoned private backup staging", "name", entry.Name(), "error", err)
		}
	}
}
